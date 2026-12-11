package workerhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

const (
	testPassword = "pairpass"
	testToken    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testHostID   = "h_remote"
)

// fakeHost is a worker host's API: just the routes this package calls.
type fakeHost struct {
	mu       sync.Mutex
	projects []map[string]string
	spawned  []map[string]any
	sent     []string
	actions  []string
	reports  []remoteReport
	// delay holds back the answers to the Setup calls (clone, spawn, restore)
	// and to the session listing, to exercise the per-call timeouts.
	delay time.Duration
	// The host's health, all good by default.
	githubSignedOut bool
	agentSignedOut  bool
	revoked         bool
	identity        string
	// protocol, when set, is the worker-host protocol the identity probe
	// announces in place of ProtocolVersion; legacy omits it, as a release
	// from before protocol versions does.
	protocol *int
	legacy   bool
	// githubFails and readinessFails make those checks answer 500.
	githubFails    bool
	readinessFails bool
	// agentAuth, when set, replaces the installed agent's authentication state.
	agentAuth string
	// reportsStall, when set, holds every report listing until it is closed;
	// reportsAsked receives a value as each listing starts waiting.
	reportsStall chan struct{}
	reportsAsked chan struct{}
}

// set changes the fake host's state under its lock.
func (f *fakeHost) set(change func(*fakeHost)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

// wait holds a response back by the configured delay.
func (f *fakeHost) wait() {
	f.mu.Lock()
	delay := f.delay
	f.mu.Unlock()
	time.Sleep(delay)
}

func (f *fakeHost) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	authed := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			revoked := f.revoked
			f.mu.Unlock()
			if revoked || r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}
	write := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	mux.HandleFunc("GET /api/v1/identity", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		id, protocol, legacy := f.identity, f.protocol, f.legacy
		f.mu.Unlock()
		if id == "" {
			id = testHostID
		}
		identity := map[string]any{"hostId": id, "apiVersion": 1}
		switch {
		case legacy:
		case protocol != nil:
			identity["workerHostProtocol"] = *protocol
		default:
			identity["workerHostProtocol"] = ProtocolVersion
		}
		write(w, http.StatusOK, identity)
	})
	mux.HandleFunc("GET /api/v1/github/status", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.githubFails {
			write(w, http.StatusInternalServerError, map[string]any{"code": "INTERNAL", "message": "boom"})
			return
		}
		// Signed in through the gh CLI: no stored token, but a login.
		if f.githubSignedOut {
			write(w, http.StatusOK, map[string]any{"connected": false})
			return
		}
		write(w, http.StatusOK, map[string]any{"connected": false, "login": "octo"})
	}))
	mux.HandleFunc("POST /api/v1/agents/readiness/ensure", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.readinessFails {
			write(w, http.StatusInternalServerError, map[string]any{"code": "INTERNAL", "message": "boom"})
			return
		}
		claude := "authorized"
		if f.agentSignedOut {
			claude = "unauthorized"
		}
		if f.agentAuth != "" {
			claude = f.agentAuth
		}
		write(w, http.StatusOK, map[string]any{"agents": []map[string]any{
			{"id": "claude-code", "installation": map[string]any{"state": "installed"}, "authentication": map[string]any{"state": claude}},
			{"id": "codex", "installation": map[string]any{"state": "not_installed"}, "authentication": map[string]any{"state": "unknown"}},
		}})
	}))
	mux.HandleFunc("POST /api/v1/remote-host/account-token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testPassword || r.Header.Get("X-AO-Account-ID") != "controller:h_local" {
			write(w, http.StatusForbidden, map[string]any{"code": "REMOTE_HOST_ACCOUNT_TOKEN", "message": "connection password required"})
			return
		}
		write(w, http.StatusOK, map[string]any{"hostId": testHostID, "token": testToken})
	})
	// The real list returns project summaries, which carry no origin; only the
	// project details do.
	mux.HandleFunc("GET /api/v1/projects", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		summaries := make([]map[string]any, 0, len(f.projects))
		for _, p := range f.projects {
			summaries = append(summaries, map[string]any{"id": p["id"], "name": p["id"], "path": "/home/ao/ao-projects/" + p["id"], "kind": "single_repo"})
		}
		write(w, http.StatusOK, map[string]any{"projects": summaries})
	}))
	mux.HandleFunc("GET /api/v1/projects/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, p := range f.projects {
			if p["id"] == r.PathValue("id") {
				write(w, http.StatusOK, map[string]any{"status": "ok", "project": map[string]any{"id": p["id"], "repo": p["repo"], "kind": "single_repo"}})
				return
			}
		}
		write(w, http.StatusNotFound, map[string]any{"code": "PROJECT_NOT_FOUND", "message": "not found"})
	}))
	mux.HandleFunc("POST /api/v1/projects/clone", authed(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.wait()
		f.mu.Lock()
		defer f.mu.Unlock()
		// Like the real host: a second clone into the same folder is refused.
		for _, p := range f.projects {
			if p["id"] == "remote-proj" {
				write(w, http.StatusConflict, map[string]any{"code": "CLONE_DESTINATION_EXISTS", "message": "destination exists"})
				return
			}
		}
		project := map[string]string{"id": "remote-proj", "repo": body["remoteUrl"], "parent": body["destinationParent"]}
		f.projects = append(f.projects, project)
		write(w, http.StatusCreated, map[string]any{"project": project})
	}))
	mux.HandleFunc("POST /api/v1/sessions", authed(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.wait()
		f.mu.Lock()
		defer f.mu.Unlock()
		f.spawned = append(f.spawned, body)
		id := fmt.Sprintf("remote-proj-%d", len(f.spawned))
		write(w, http.StatusCreated, map[string]any{"session": map[string]any{"id": id, "projectId": body["projectId"], "displayName": body["displayName"], "status": "working"}})
	}))
	mux.HandleFunc("GET /api/v1/sessions", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.wait()
		write(w, http.StatusOK, map[string]any{"sessions": []map[string]any{
			{"id": "remote-proj-1", "projectId": "remote-proj", "status": "working"},
			{"id": "someone-elses", "projectId": "remote-proj", "status": "working"},
		}})
	}))
	mux.HandleFunc("POST /api/v1/sessions/{id}/{action}", authed(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("action") == "restore" {
			f.wait()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.PathValue("action") == "send" {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.sent = append(f.sent, body["message"])
		}
		f.actions = append(f.actions, r.PathValue("id")+":"+r.PathValue("action"))
		write(w, http.StatusOK, map[string]any{"ok": true})
	}))
	mux.HandleFunc("GET /api/v1/reports", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		stall, asked := f.reportsStall, f.reportsAsked
		f.mu.Unlock()
		if stall != nil {
			select {
			case asked <- struct{}{}:
			default:
			}
			<-stall
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Query().Get("projectId") != "remote-proj" {
			write(w, http.StatusOK, map[string]any{"reports": []remoteReport{}})
			return
		}
		write(w, http.StatusOK, map[string]any{"reports": f.reports})
	}))
	return mux
}

type fakeProjects struct{ repo string }

func (p fakeProjects) WorkerHostProject(_ context.Context, id string) (LocalProject, error) {
	return LocalProject{ID: id, Name: id, Repo: p.repo}, nil
}

type fakeOrchestrators struct {
	mu        sync.Mutex
	available bool
	delivered []string
}

func (o *fakeOrchestrators) DeliverToOrchestrator(_ context.Context, projectID, message string) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.available {
		return false, nil
	}
	o.delivered = append(o.delivered, projectID+"|"+message)
	return true, nil
}

// newTestService returns a service on a fresh database, paired with nothing,
// and a fake worker host. The last value is the data directory.
func newTestService(t *testing.T, repo string) (*Service, *fakeHost, *fakeOrchestrators, string, string) {
	t.Helper()
	host := &fakeHost{}
	server := httptest.NewServer(host.handler(t))
	t.Cleanup(server.Close)
	orchestrators := &fakeOrchestrators{available: true}
	dataDir := t.TempDir()
	registry, err := sqlite.Open(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	svc := New(Deps{
		Registry: registry, CredentialsPath: filepath.Join(dataDir, "worker-host-credentials.json"), LocalHostID: "h_local",
		Projects: fakeProjects{repo: repo}, Orchestrators: orchestrators, HTTP: server.Client(),
	})
	return svc, host, orchestrators, server.URL, dataDir
}

func apiCode(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

func TestPairStoresScopedTokenNotPassword(t *testing.T) {
	svc, _, _, url, dataDir := newTestService(t, "https://github.com/acme/app.git")
	view, err := svc.Pair(context.Background(), PairInput{Name: "vm", URL: url + "/", Password: testPassword})
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if view.Name != "vm" || view.HostID != testHostID || view.URL != url {
		t.Fatalf("unexpected view: %+v", view)
	}
	credentialsPath := filepath.Join(dataDir, "worker-host-credentials.json")
	raw, err := os.ReadFile(credentialsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), testToken) || strings.Contains(string(raw), testPassword) {
		t.Fatalf("credentials must hold the scoped token and never the password: %s", raw)
	}
	info, err := os.Stat(credentialsPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file mode = %v, want 0600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "worker-host-credentials.json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dataDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), testToken) || strings.Contains(string(data), testPassword) {
			t.Fatalf("%s holds the credential or password", entry.Name())
		}
	}
	hosts, err := svc.List(context.Background())
	if err != nil || len(hosts) != 1 {
		t.Fatalf("List = %+v, %v", hosts, err)
	}
}

func TestPairRejectsBadInput(t *testing.T) {
	svc, _, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	cases := []struct {
		name string
		in   PairInput
		code string
	}{
		{"bad name", PairInput{Name: "Bad Name", URL: url, Password: testPassword}, "WORKER_HOST_NAME_INVALID"},
		{"reserved name", PairInput{Name: "local", URL: url, Password: testPassword}, "WORKER_HOST_NAME_INVALID"},
		{"bad url", PairInput{Name: "vm", URL: "ftp://x", Password: testPassword}, "WORKER_HOST_URL_INVALID"},
		{"no password", PairInput{Name: "vm", URL: url}, "WORKER_HOST_PASSWORD_REQUIRED"},
		{"wrong password", PairInput{Name: "vm", URL: url, Password: "nope"}, "WORKER_HOST_PASSWORD_REJECTED"},
		{"unreachable", PairInput{Name: "vm", URL: "http://127.0.0.1:1", Password: testPassword}, "WORKER_HOST_UNREACHABLE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Pair(context.Background(), tc.in)
			if apiCode(err) != tc.code {
				t.Fatalf("Pair error = %v, want code %s", err, tc.code)
			}
		})
	}
}

func TestSpawnClonesOnceThenForwardsSessionCalls(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		view, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", DisplayName: "task", Prompt: "do it", Harness: "claude-code"})
		if err != nil {
			t.Fatalf("Spawn %d: %v", i, err)
		}
		if view.ID != fmt.Sprintf("remote-proj-%d", i+1) || view.Host != "vm" || view.ProjectID != "remote-proj" {
			t.Fatalf("unexpected session: %+v", view)
		}
	}
	if len(host.projects) != 1 || host.projects[0]["parent"] != RemoteProjectsDir {
		t.Fatalf("project must be cloned once under %s: %+v", RemoteProjectsDir, host.projects)
	}
	first := host.spawned[0]
	if first["projectId"] != "remote-proj" || first["kind"] != "worker" || first["prompt"] != "do it" || first["harness"] != "claude-code" {
		t.Fatalf("unexpected spawn request: %+v", first)
	}
	if _, set := first["model"]; set {
		t.Fatalf("empty fields must be omitted: %+v", first)
	}

	sessions, err := svc.Sessions(ctx, "vm")
	if err != nil || len(sessions) != 1 || sessions[0].ID != "remote-proj-1" {
		t.Fatalf("Sessions must list only sessions this daemon started: %+v, %v", sessions, err)
	}
	if err := svc.Send(ctx, "vm", "remote-proj-1", "hello"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Kill(ctx, "vm", "remote-proj-1"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Restore(ctx, "vm", "remote-proj-1"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(host.actions, ","); got != "remote-proj-1:send,remote-proj-1:kill,remote-proj-1:restore" || host.sent[0] != "hello" {
		t.Fatalf("forwarded actions = %s, sent = %v", got, host.sent)
	}
	if err := svc.Kill(ctx, "vm", "someone-elses"); apiCode(err) != "WORKER_HOST_SESSION_NOT_FOUND" {
		t.Fatalf("a session this daemon did not start must be refused, got %v", err)
	}
	if _, err := svc.Spawn(ctx, SpawnInput{Host: "nope", LocalProjectID: "app"}); apiCode(err) != "WORKER_HOST_NOT_FOUND" {
		t.Fatalf("unknown host must be refused, got %v", err)
	}
}

func TestSpawnNeedsOriginRepository(t *testing.T) {
	ctx := context.Background()
	svc, _, _, url, _ := newTestService(t, "")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); apiCode(err) != "WORKER_HOST_PROJECT_HAS_NO_REMOTE" {
		t.Fatalf("got %v", err)
	}
}

func TestRelayDeliversEachOwnedReportOnce(t *testing.T) {
	ctx := context.Background()
	svc, host, orchestrators, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", DisplayName: "task"}); err != nil {
		t.Fatal(err)
	}
	host.reports = []remoteReport{
		{ID: "rpt_1", SessionID: "remote-proj-1", State: "needs_input", Note: "which database?"},
		{ID: "rpt_x", SessionID: "someone-elses", State: "done", Note: "not ours"},
	}

	// No orchestrator yet: the report waits.
	orchestrators.available = false
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 0 {
		t.Fatalf("nothing may be delivered without an orchestrator: %v", orchestrators.delivered)
	}

	orchestrators.available = true
	svc.RelayOnce(ctx)
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 1 {
		t.Fatalf("report must be delivered exactly once: %v", orchestrators.delivered)
	}
	got := orchestrators.delivered[0]
	for _, want := range []string{"app|", "remote-proj-1 (task)", "worker host vm", "needs_input", "which database?", "ao worker-host send vm remote-proj-1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("delivered report %q is missing %q", got, want)
		}
	}
}

// Regression: the host lists every report a project ever had, so the relay's
// memory must never forget one the host still returns, however many there are.
func TestRelayNeverRedeliversPastManyReports(t *testing.T) {
	ctx := context.Background()
	svc, host, orchestrators, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	const total = 2500 // above the old 2000-id cap
	reports := make([]remoteReport, 0, total)
	for i := 0; i < total; i++ {
		reports = append(reports, remoteReport{ID: fmt.Sprintf("rpt_%04d", i), SessionID: "remote-proj-1", State: "checkpoint"})
	}
	host.mu.Lock()
	host.reports = reports
	host.mu.Unlock()
	orchestrators.available = true

	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != total {
		t.Fatalf("first pass delivered %d reports, want %d", len(orchestrators.delivered), total)
	}
	svc.RelayOnce(ctx)
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != total {
		t.Fatalf("later passes re-delivered %d old reports", len(orchestrators.delivered)-total)
	}

	// Memory follows the host's listing: reports the host no longer lists are
	// forgotten, so it stays bounded.
	host.mu.Lock()
	host.reports = reports[total-3:]
	host.mu.Unlock()
	svc.RelayOnce(ctx)
	ids, err := svc.registry.ListRelayedWorkerHostReports(ctx, "vm")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(ids); got != 3 {
		t.Fatalf("relayed memory holds %d ids, want the 3 the host still lists", got)
	}
	if len(orchestrators.delivered) != total {
		t.Fatalf("pruning re-delivered %d reports", len(orchestrators.delivered)-total)
	}
}

// Regression: two local projects can be clones of the same origin and so
// share one host project, whose report listing then holds both projects'
// workers. Each report must reach the project its worker was spawned for.
func TestRelayRoutesReportsByWorkersLocalProject(t *testing.T) {
	ctx := context.Background()
	svc, host, orchestrators, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	a, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app-a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app-b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(host.projects) != 1 {
		t.Fatalf("both local projects must share one host project: %+v", host.projects)
	}
	host.mu.Lock()
	host.reports = []remoteReport{
		{ID: "rpt_b", SessionID: b.ID, State: "done", Note: "from b"},
		{ID: "rpt_a", SessionID: a.ID, State: "done", Note: "from a"},
	}
	host.mu.Unlock()

	svc.RelayOnce(ctx)
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 2 {
		t.Fatalf("each report must be delivered exactly once: %v", orchestrators.delivered)
	}
	for _, got := range orchestrators.delivered {
		project, message, _ := strings.Cut(got, "|")
		if want := "from " + strings.TrimPrefix(project, "app-"); !strings.Contains(message, want) {
			t.Fatalf("project %s got %q, want the report %q", project, message, want)
		}
	}
}

func TestRemoveForgetsHost(t *testing.T) {
	ctx := context.Background()
	svc, _, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, "vm"); err != nil {
		t.Fatal(err)
	}
	if hosts, _ := svc.List(ctx); len(hosts) != 0 {
		t.Fatalf("host must be gone: %+v", hosts)
	}
	if err := svc.Remove(ctx, "vm"); apiCode(err) != "WORKER_HOST_NOT_FOUND" {
		t.Fatalf("got %v", err)
	}
}

// Regression: the host's project list has no origin, so matching must read the
// project details. A host project for the same repository (here over SSH while
// the local origin is HTTPS) is reused, and so is the one a previous pairing
// cloned, instead of a second clone that the host refuses.
func TestSpawnReusesHostProjectForSameRepository(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/Acme/app")
	host.projects = []map[string]string{
		{"id": "other", "repo": "https://github.com/acme/other"},
		{"id": "remote-proj", "repo": "git@github.com:acme/app.git"},
	}
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("spawn must reuse the host's project: %v", err)
	}
	// Forget the host and pair again: the local project link is gone, the
	// host's clone is not.
	if err := svc.Remove(ctx, "vm"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("spawn after re-pairing must reuse the host's project: %v", err)
	}
	if len(host.projects) != 2 {
		t.Fatalf("nothing may be cloned: %+v", host.projects)
	}
	for _, spawned := range host.spawned {
		if spawned["projectId"] != "remote-proj" {
			t.Fatalf("worker spawned in %v, want remote-proj", spawned["projectId"])
		}
	}
}

// Regression: clone, spawn and restore run the host project's Setup and must
// not be cut off by the short per-call timeout that bounds other calls.
func TestSetupCallsAreNotBoundByRequestTimeout(t *testing.T) {
	saved := requestTimeout
	requestTimeout = 100 * time.Millisecond
	t.Cleanup(func() { requestTimeout = saved })

	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	host.delay = 400 * time.Millisecond
	host.mu.Unlock()

	if _, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("a slow clone and spawn must finish: %v", err)
	}
	if err := svc.Restore(ctx, "vm", "remote-proj-1"); err != nil {
		t.Fatalf("a slow restore must finish: %v", err)
	}
	// A short call stays bounded.
	if _, err := svc.Sessions(ctx, "vm"); err == nil {
		t.Fatal("a session listing slower than requestTimeout must fail")
	}
}

// Regression: the host returns a project's whole report history in one
// response. Past the response cap it must still be read in full, so a new
// report at the end is relayed.
func TestRelayReadsReportHistoryPastResponseCap(t *testing.T) {
	ctx := context.Background()
	svc, host, orchestrators, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Spawn(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	note := strings.Repeat("x", 512)
	var history []remoteReport
	for i := 0; len(history)*(len(note)+100) < 2*maxResponseBytes; i++ {
		history = append(history, remoteReport{ID: fmt.Sprintf("old_%06d", i), SessionID: "someone-elses", State: "checkpoint", Note: note})
	}
	history = append(history, remoteReport{ID: "rpt_new", SessionID: "remote-proj-1", State: "done", Note: "finished"})
	if raw, _ := json.Marshal(map[string]any{"reports": history}); len(raw) <= maxResponseBytes {
		t.Fatalf("history is %d bytes, want more than the %d-byte cap", len(raw), maxResponseBytes)
	}
	host.mu.Lock()
	host.reports = history
	host.mu.Unlock()

	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 1 || !strings.Contains(orchestrators.delivered[0], "finished") {
		t.Fatalf("the new report must be relayed once past the cap: %d delivered", len(orchestrators.delivered))
	}
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 1 {
		t.Fatalf("a later pass re-delivered: %d delivered", len(orchestrators.delivered))
	}
}

func TestSameRepo(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://github.com/acme/app", "https://github.com/acme/app.git", true},
		{"https://github.com/Acme/App/", "https://github.com/acme/app", true},
		{"git@github.com:acme/app.git", "https://github.com/acme/app", true},
		{"ssh://git@github.com/acme/app.git", "https://github.com/acme/app", true},
		{"ssh://git@github.com:22/acme/app", "git@github.com:acme/app", true},
		{"https://user:token@github.com/acme/app", "https://github.com/acme/app", true},
		{"https://github.com/acme/app", "https://github.com/acme/other", false},
		{"https://github.com/acme/app", "https://gitlab.com/acme/app", false},
		{"git@github.com:acme/app.git", "git@github.com:other/app.git", false},
		{"https://github.com:443/acme/app", "git@github.com:acme/app", true},
		// Two services on one host name, told apart only by their ports.
		{"https://git.internal:3000/team/app.git", "https://git.internal:4000/team/app.git", false},
		{"https://git.internal:3000/team/app", "https://git.internal/team/app", false},
		{"ssh://git@git.internal:2222/team/app", "git@git.internal:team/app", false},
		{"https://git.internal:3000/team/app", "https://git.internal:3000/team/app.git", true},
		{"", "", false},
	} {
		if got := sameRepo(tc.a, tc.b); got != tc.want {
			t.Errorf("sameRepo(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
