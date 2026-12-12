package workerhost_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

type appPlacement struct{}

func (appPlacement) ProjectPlacementInfo(_ context.Context, id domain.ProjectID) (workerhost.ProjectPlacementInfo, bool, error) {
	return workerhost.ProjectPlacementInfo{HasOrigin: true}, id == "app", nil
}

func (a *sessionsAPI) credentials() string {
	a.t.Helper()
	raw, err := os.ReadFile(filepath.Join(a.dataDir, "worker-host-credentials.json"))
	if err != nil && !os.IsNotExist(err) {
		a.t.Fatal(err)
	}
	return string(raw)
}

func TestAPIRefusesToRemoveAServerWithLiveWorkers(t *testing.T) {
	ctx := context.Background()
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	placer := workerhost.NewPlacer(api.registry, appPlacement{})
	if err := placer.SetDefault(ctx, "vm", nil); err != nil {
		t.Fatal(err)
	}
	if err := placer.SetProject(ctx, "app", "vm", nil); err != nil {
		t.Fatal(err)
	}
	worker := api.spawn()

	got := api.call(http.MethodDelete, "/worker-hosts/vm", nil)
	if got.Status != http.StatusConflict || got.Code != "WORKER_HOST_HAS_LIVE_WORKERS" {
		t.Fatalf("removing a server with a live worker = %d %s %q", got.Status, got.Code, got.Message)
	}
	if !strings.Contains(got.Message, "Server vm still has a live worker: "+worker.ID+` "task"`) || !strings.Contains(got.Message, "ao session kill") {
		t.Fatalf("the refusal must name the worker and how to stop it: %q", got.Message)
	}
	workers, _ := got.Details["workers"].([]any)
	if got.Details["host"] != "vm" || got.Details["liveWorkers"] != float64(1) || len(workers) != 1 {
		t.Fatalf("details = %+v", got.Details)
	}
	if listed, _ := workers[0].(map[string]any); listed["id"] != worker.ID || listed["name"] != "task" || listed["projectId"] != "app" {
		t.Fatalf("listed worker = %+v", listed)
	}
	if got := api.call(http.MethodGet, "/worker-hosts/vm", nil); got.Status != http.StatusOK {
		t.Fatalf("a refused removal keeps the server: %+v", got)
	}
	if !strings.Contains(api.credentials(), `"vm"`) {
		t.Fatal("a refused removal keeps the credential")
	}
	if settings, _ := placer.Settings(ctx); settings.Default != "vm" || settings.Projects["app"] != "vm" {
		t.Fatalf("a refused removal keeps placement: %+v", settings)
	}

	// A destroyed worker, still within the host's retention, does not block.
	if got := api.call(http.MethodPost, "/sessions/"+worker.ID+"/kill", map[string]any{}); got.Status != http.StatusOK {
		t.Fatalf("kill: %+v", got)
	}
	if got := api.call(http.MethodDelete, "/worker-hosts/vm", nil); got.Status != http.StatusNoContent {
		t.Fatalf("removing a server with no live workers = %d %s %q", got.Status, got.Code, got.Message)
	}
	if got := api.call(http.MethodGet, "/worker-hosts/vm", nil); got.Status != http.StatusNotFound {
		t.Fatalf("the registry entry must be gone: %+v", got)
	}
	if strings.Contains(api.credentials(), `"vm"`) {
		t.Fatal("the stored credential must be deleted")
	}
	settings, err := placer.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Default != workerhost.RunsOnLocal || settings.Projects["app"] != workerhost.RunsOnLocal {
		t.Fatalf("the project and the global default must fall back to this computer: %+v", settings)
	}
	if got := api.call(http.MethodPost, "/sessions/"+worker.ID+"/restore", map[string]any{}); got.Status != http.StatusNotFound || got.Code != "WORKER_HOST_REMOVED" {
		t.Fatalf("a removed server's destroyed worker is no longer tracked, and restoring it says so: %+v", got)
	}
	if got := api.call(http.MethodDelete, "/worker-hosts/vm", nil); got.Status != http.StatusNotFound || got.Code != "WORKER_HOST_NOT_FOUND" {
		t.Fatalf("removing again = %+v", got)
	}
}

// A worker that finished on the server since the mirror last read it does
// not block: removal reads the server again first.
func TestAPIRemovalReadsTheServerBeforeRefusing(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	worker := api.spawn()
	fake.TerminateSession(worker.ID)

	if got := api.call(http.MethodDelete, "/worker-hosts/vm", nil); got.Status != http.StatusNoContent {
		t.Fatalf("a worker the server already finished must not block removal: %d %s %q", got.Status, got.Code, got.Message)
	}
}

// While the server cannot be reached, the workers it last reported still
// block removal, and the refusal says so.
func TestAPIRefusesRemovalOfAnUnreachableServerWithLiveWorkers(t *testing.T) {
	workerhost.ShortenMirrorTimings(t)
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	worker := api.spawn()
	fake.Stop()

	got := api.call(http.MethodDelete, "/worker-hosts/vm", nil)
	if got.Status != http.StatusConflict || got.Code != "WORKER_HOST_HAS_LIVE_WORKERS" || got.Details["unreachable"] != true {
		t.Fatalf("removing an unreachable server with a live worker = %d %s %+v", got.Status, got.Code, got.Details)
	}
	if !strings.Contains(got.Message, worker.ID) || !strings.Contains(got.Message, "cannot be reached") ||
		!strings.Contains(got.Message, "ao worker-host rm vm --forget") || strings.Contains(got.Message, "ao session kill") {
		t.Fatalf("the refusal must point at forgetting, not at a kill that cannot reach the server: %q", got.Message)
	}
}

// A server that is gone for good can be forgotten with its workers.
func TestAPIForgetsAnUnreachableServerWithItsWorkers(t *testing.T) {
	ctx := context.Background()
	workerhost.ShortenMirrorTimings(t)
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	placer := workerhost.NewPlacer(api.registry, appPlacement{})
	if err := placer.SetDefault(ctx, "vm", nil); err != nil {
		t.Fatal(err)
	}
	if err := placer.SetProject(ctx, "app", "vm", nil); err != nil {
		t.Fatal(err)
	}
	worker := api.spawn()
	fake.Stop()

	if got := api.call(http.MethodDelete, "/worker-hosts/vm?forget=true", nil); got.Status != http.StatusNoContent {
		t.Fatalf("forgetting an unreachable server = %d %s %q", got.Status, got.Code, got.Message)
	}
	if got := api.call(http.MethodGet, "/worker-hosts/vm", nil); got.Status != http.StatusNotFound {
		t.Fatalf("the registry entry must be gone: %+v", got)
	}
	if strings.Contains(api.credentials(), `"vm"`) {
		t.Fatal("the stored credential must be deleted")
	}
	if got := api.call(http.MethodGet, "/sessions/"+worker.ID, nil); got.Status != http.StatusNotFound || got.Code != "WORKER_HOST_REMOVED" {
		t.Fatalf("the forgotten server's workers must be dropped from this computer, and a get says why: %+v", got)
	}
	if _, listed := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)[worker.ID]; listed {
		t.Fatal("a forgotten worker must leave the session list")
	}
	if settings, _ := placer.Settings(ctx); settings.Default != workerhost.RunsOnLocal || settings.Projects["app"] != workerhost.RunsOnLocal {
		t.Fatalf("placement must fall back to this computer: %+v", settings)
	}

	// The name is free again, with empty slots: a new server paired under it
	// takes a worker.
	again := workerhost.StartFakeHost(t)
	api.pair(again)
	api.spawn()
}

// A server that answers is never forgotten: its workers would run unseen.
func TestAPIRefusesToForgetAReachableServer(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	worker := api.spawn()

	got := api.call(http.MethodDelete, "/worker-hosts/vm?forget=true", nil)
	if got.Status != http.StatusConflict || got.Code != "WORKER_HOST_REACHABLE" || !strings.Contains(got.Message, "Server vm can be reached") {
		t.Fatalf("forgetting a reachable server = %d %s %q", got.Status, got.Code, got.Message)
	}
	if got := api.call(http.MethodGet, "/worker-hosts/vm", nil); got.Status != http.StatusOK {
		t.Fatalf("a refused forget keeps the server: %+v", got)
	}
	if owned, _ := api.svc.OwnsSession(context.Background(), worker.ID); !owned {
		t.Fatal("a refused forget keeps the worker")
	}
}

// A spawn still in flight proves the server answered moments ago: forgetting
// then would leave the worker it starts untracked.
func TestAPIRefusesToForgetWhileAWorkerIsStarting(t *testing.T) {
	workerhost.ShortenMirrorTimings(t)
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	release := api.svc.HoldSlotClaim("vm")
	fake.Stop()

	got := api.call(http.MethodDelete, "/worker-hosts/vm?forget=true", nil)
	if got.Status != http.StatusConflict || got.Code != "WORKER_HOST_STARTING_WORKER" || got.Details["starting"] != float64(1) {
		t.Fatalf("forgetting a server with a worker starting = %d %s %+v", got.Status, got.Code, got.Details)
	}
	if got := api.call(http.MethodGet, "/worker-hosts/vm", nil); got.Status != http.StatusOK {
		t.Fatalf("a refused forget keeps the server: %+v", got)
	}

	release()
	if got := api.call(http.MethodDelete, "/worker-hosts/vm?forget=true", nil); got.Status != http.StatusNoContent {
		t.Fatalf("once the start returns the server can be forgotten: %d %s %q", got.Status, got.Code, got.Message)
	}
}

// A server that answers as itself but rejects this computer's credential is a
// credential problem, not a gone server: it is paired again, not forgotten.
func TestAPIRefusesToForgetAServerThatRejectsTheCredential(t *testing.T) {
	workerhost.ShortenMirrorTimings(t)
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	worker := api.spawn()
	fake.SetRevoked(true)

	got := api.call(http.MethodDelete, "/worker-hosts/vm?forget=true", nil)
	if got.Status != http.StatusConflict || got.Code != "WORKER_HOST_CREDENTIAL_REJECTED" ||
		!strings.Contains(got.Message, "no longer accepts this computer's credential") || !strings.Contains(got.Message, "Pair it again") {
		t.Fatalf("forgetting a server that rejects the credential = %d %s %q", got.Status, got.Code, got.Message)
	}
	if owned, _ := api.svc.OwnsSession(context.Background(), worker.ID); !owned {
		t.Fatal("a refused forget keeps the worker")
	}
}
