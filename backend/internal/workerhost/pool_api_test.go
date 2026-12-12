package workerhost_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

type poolChoiceJSON struct {
	Pool    []string `json:"pool"`
	Rule    string   `json:"rule"`
	Skipped []struct {
		Host string `json:"host"`
		Code string `json:"code"`
	} `json:"skipped"`
}

type poolReply struct {
	Status    int
	Code      string `json:"code"`
	Placement *struct {
		RunsOn     string          `json:"runsOn"`
		WorkerHost string          `json:"workerHost"`
		Pool       []string        `json:"pool"`
		Reason     string          `json:"reason"`
		PoolChoice *poolChoiceJSON `json:"poolChoice"`
	} `json:"placement"`
	Session struct {
		ID         string `json:"id"`
		WorkerHost *struct {
			Name       string          `json:"name"`
			PoolChoice *poolChoiceJSON `json:"poolChoice"`
		} `json:"workerHost"`
	} `json:"session"`
	// The placement routes.
	RunsOn   string   `json:"runsOn"`
	Pool     []string `json:"pool"`
	Projects []struct {
		ProjectID string   `json:"projectId"`
		RunsOn    string   `json:"runsOn"`
		Pool      []string `json:"pool"`
	} `json:"projects"`
}

func poolCall(t *testing.T, base, method, path string, body any) poolReply {
	t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, base+"/api/v1"+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	reply := poolReply{Status: resp.StatusCode}
	if len(raw) == 0 {
		return reply
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("%s %s: decode %s: %v", method, path, raw, err)
	}
	return reply
}

// A project placed in a pool sends each new worker to the least-loaded
// server, and the spawn and the session both say which and why.
func TestAPIPoolPlacementPicksAServerAndSaysWhy(t *testing.T) {
	workerhost.ShortenMirrorTimings(t)
	a, b := workerhost.StartFakeHost(t), workerhost.StartFakeHost(t)
	a.SetIdentity("h_a")
	b.SetIdentity("h_b")
	a.ClearSessions()
	b.ClearSessions()
	dataDir := t.TempDir()
	registry, err := sqlite.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := workerhost.New(workerhost.Deps{
		Registry: registry, CredentialsPath: filepath.Join(dataDir, "worker-host-credentials.json"),
		LocalHostID: "h_local", Projects: appProject{}, Orchestrators: noOrchestrators{}, HTTP: a.Client, Log: log,
	})
	router := httpd.NewRouterWithControl(config.Config{}, log, nil, httpd.APIDeps{
		WorkerHosts: svc, RemoteSessions: svc, Sessions: &localSessions{}, WorkerPlacement: workerhost.NewPlacer(registry, appPlacement{}),
	}, httpd.ControlDeps{})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	call := func(method, path string, body any) poolReply { return poolCall(t, server.URL, method, path, body) }

	for name, fake := range map[string]*workerhost.FakeHost{"a": a, "b": b} {
		if got := call(http.MethodPost, "/worker-hosts", map[string]any{"name": name, "url": fake.URL, "password": workerhost.TestPassword}); got.Status != http.StatusCreated {
			t.Fatalf("pair %s: %+v", name, got)
		}
	}
	if got := call(http.MethodPut, "/worker-placement/projects/app", map[string]any{"runsOn": "pool"}); got.Status != http.StatusBadRequest || got.Code != "WORKER_PLACEMENT_POOL_EMPTY" {
		t.Fatalf("a pool with no servers: %+v", got)
	}
	got := call(http.MethodPut, "/worker-placement/projects/app", map[string]any{"runsOn": "pool", "pool": []string{"b", "a", "b"}})
	if got.Status != http.StatusOK || len(got.Projects) != 1 || got.Projects[0].RunsOn != "pool" || !slices.Equal(got.Projects[0].Pool, []string{"a", "b"}) {
		t.Fatalf("set pool: %+v", got)
	}
	if got := call(http.MethodGet, "/worker-placement/resolve?projectId=app", nil); got.RunsOn != "pool" || !slices.Equal(got.Pool, []string{"a", "b"}) {
		t.Fatalf("resolve: %+v", got)
	}

	first := call(http.MethodPost, "/sessions", map[string]any{"projectId": "app", "prompt": "one"})
	if first.Status != http.StatusCreated || first.Placement == nil || first.Placement.RunsOn != "a" || first.Placement.WorkerHost != "a" ||
		first.Placement.Reason != "project" || first.Placement.PoolChoice == nil || first.Placement.PoolChoice.Rule != "round_robin" {
		t.Fatalf("first spawn: %+v %+v", first, first.Placement)
	}
	if w := first.Session.WorkerHost; w == nil || w.Name != "a" || w.PoolChoice == nil {
		t.Fatalf("the session names its server and why: %+v", first.Session)
	}
	second := call(http.MethodPost, "/sessions", map[string]any{"projectId": "app", "prompt": "two", "workerHost": "pool"})
	if second.Status != http.StatusCreated || second.Placement.WorkerHost != "b" || second.Placement.Reason != "override" || second.Placement.PoolChoice.Rule != "least_loaded" {
		t.Fatalf("second spawn: %+v", second.Placement)
	}
	detail := call(http.MethodGet, "/sessions/"+second.Session.ID, nil)
	if w := detail.Session.WorkerHost; w == nil || w.Name != "b" || w.PoolChoice == nil || w.PoolChoice.Rule != "least_loaded" {
		t.Fatalf("session details: %+v", detail.Session)
	}

	// Removing a server takes it out of the pool.
	b.Stop()
	if got := call(http.MethodDelete, "/worker-hosts/b?forget=true", nil); got.Status != http.StatusNoContent {
		t.Fatalf("forget b: %+v", got)
	}
	if got := call(http.MethodGet, "/worker-placement", nil); len(got.Projects) != 1 || got.Projects[0].RunsOn != "pool" || !slices.Equal(got.Projects[0].Pool, []string{"a"}) {
		t.Fatalf("pool after removing b: %+v", got.Projects)
	}
}
