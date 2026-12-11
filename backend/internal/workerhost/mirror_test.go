package workerhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

func mirroredStatus(t *testing.T, svc *Service, id string) string {
	t.Helper()
	store, err := svc.mirrorStore()
	if err != nil {
		t.Fatal(err)
	}
	worker, ok, err := store.GetMirroredRemoteWorker(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("mirror of %s: %v %v", id, ok, err)
	}
	var view struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(worker.Mirror.Snapshot, &view)
	return view.Status
}

// One worker the server fails to read must not stop the others from being
// mirrored, nor the host's events from being followed.
func TestSyncHostSkipsAWorkerThatFailsToRead(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword, WorkerLimit: roomy()}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for range 2 {
		rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, rs.ID)
	}
	host.set(func(h *fakeHost) {
		h.failing = map[string]bool{ids[0]: true}
		for _, id := range ids {
			h.session(id)["status"] = "needs_input"
		}
	})

	if err := svc.SyncHost(ctx, "vm", true); err != nil {
		t.Fatalf("a worker the server fails to read must not fail the pass: %v", err)
	}
	if got := mirroredStatus(t, svc, ids[1]); got != "needs_input" {
		t.Fatalf("the worker after the failing one must still be read: %s", got)
	}
	if got := mirroredStatus(t, svc, ids[0]); got != "working" {
		t.Fatalf("the failing worker keeps its last status: %s", got)
	}
	svc.requestSync("vm", ids[1])
	m := svc.mirrorState()
	m.mu.Lock()
	pending := m.pending["vm"][ids[1]]
	m.mu.Unlock()
	if !pending {
		t.Fatal("events for the host must still be followed")
	}
}

// A link from before host projects carried the host's name is replaced on the
// next spawn, and the workers left in the old project still get their reports
// relayed.
func TestSpawnReplacesALinkWithoutTheHostName(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	legacy := domain.WorkerHostProject{Host: "vm", LocalProjectID: "app", RemoteProjectID: "app"}
	if err := svc.registry.AddWorkerHostProject(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	old := domain.RemoteWorker{Host: "vm", SessionID: "app-7", RemoteProjectID: "app", LocalProjectID: "app"}
	if err := svc.registry.AddRemoteWorker(ctx, old); err != nil {
		t.Fatal(err)
	}

	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rs.ID, "vm-app-") {
		t.Fatalf("a new worker must get an id carrying the host's name: %s", rs.ID)
	}
	if len(host.projects) != 1 || host.projects[0]["id"] != "vm-app" {
		t.Fatalf("the host must get the named project: %+v", host.projects)
	}
	links, err := svc.registry.ListWorkerHostProjects(ctx)
	if err != nil || len(links) != 1 || links[0].RemoteProjectID != "vm-app" {
		t.Fatalf("the link must point at the named project: %+v %v", links, err)
	}

	workers, err := svc.registry.ListRemoteWorkers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sources := relaySources(links, workers)
	if len(sources) != 2 || sources[0] != links[0] || sources[1] != legacy {
		t.Fatalf("reports must still be read from the old project: %+v", sources)
	}
}

type ambiguousStore struct{ MirrorStore }

func (ambiguousStore) GetMirroredRemoteWorker(context.Context, string) (domain.MirroredRemoteWorker, bool, error) {
	return domain.MirroredRemoteWorker{}, false, domain.ErrRemoteWorkerAmbiguous
}

func TestAnIDTwoHostsShareIsRefused(t *testing.T) {
	_, ok, err := lookupRemoteWorker(context.Background(), ambiguousStore{}, "app-1")
	var apiErr *apierr.Error
	if ok || !errors.As(err, &apiErr) || apiErr.Code != "WORKER_HOST_SESSION_AMBIGUOUS" || apiErr.Kind != apierr.KindConflict {
		t.Fatalf("an ambiguous id must be refused with 409: %v", err)
	}
}
