package controllers_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

type fakeRemoteSpawner struct {
	controllers.RemoteSessionRouter
	spawned []workerhost.SpawnInput
	// refusal, when set, is the error every remote spawn answers.
	refusal error
}

func (f *fakeRemoteSpawner) SpawnRemoteSession(_ context.Context, in workerhost.SpawnInput) (workerhost.RemoteSession, error) {
	if f.refusal != nil {
		return workerhost.RemoteSession{}, f.refusal
	}
	f.spawned = append(f.spawned, in)
	id := in.Host + "-" + in.LocalProjectID + "-1"
	var account *workerhost.SpawnAccount
	if in.Account != "" {
		account = &workerhost.SpawnAccount{ID: in.Account, Server: in.Host, Source: workerhost.SpawnAccountRequested}
	}
	return workerhost.RemoteSession{
		ID: id, Host: in.Host, HostState: domain.WorkerHostStateConnected, LocalProjectID: in.LocalProjectID, Account: account,
		Session: json.RawMessage(`{"id":"` + id + `","projectId":"` + in.Host + `-` + in.LocalProjectID + `","kind":"worker","status":"working"}`),
	}, nil
}

type knownProjects struct{}

func (knownProjects) ProjectPlacementInfo(_ context.Context, id domain.ProjectID) (workerhost.ProjectPlacementInfo, bool, error) {
	return workerhost.ProjectPlacementInfo{HasOrigin: true}, id == "ao", nil
}

func newPlacementServer(t *testing.T, hosts ...string) (*httptest.Server, *fakeSessionService, *fakeRemoteSpawner) {
	t.Helper()
	st := sqlitetest.MustOpen(t)
	for _, name := range hosts {
		host := domain.WorkerHost{Name: name, URL: "http://" + name + ":3011", HostID: "h_" + name, Settings: domain.DefaultWorkerHostSettings(), AddedAt: time.Now().UTC()}
		if err := st.InsertWorkerHost(context.Background(), host); err != nil {
			t.Fatal(err)
		}
	}
	svc := newFakeSessionService()
	remote := &fakeRemoteSpawner{}
	deps := httpd.APIDeps{Sessions: svc, RemoteSessions: remote, WorkerPlacement: workerhost.NewPlacer(st, knownProjects{})}
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, deps, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)
	return srv, svc, remote
}

func spawnPlacementOf(t *testing.T, body []byte) controllers.SpawnPlacement {
	t.Helper()
	var resp controllers.SpawnSessionResponse
	if err := json.Unmarshal(body, &resp); err != nil || resp.Placement == nil {
		t.Fatalf("no placement in %s (%v)", body, err)
	}
	return *resp.Placement
}

func TestSpawnRouteWithNoServerSpawnsHere(t *testing.T) {
	srv, svc, _ := newPlacementServer(t)
	body, status, _ := doRequest(t, srv, "POST", "/api/v1/sessions", `{"projectId":"ao","harness":"codex","displayName":"Fix"}`)
	if status != http.StatusCreated || svc.lastSpawn.ProjectID != "ao" {
		t.Fatalf("status %d, spawned %+v; body=%s", status, svc.lastSpawn, body)
	}
	if got := spawnPlacementOf(t, body); got.RunsOn != "local" || got.Reason != "no_hosts" || got.WorkerHost != "" {
		t.Fatalf("placement %+v", got)
	}
}

func TestSpawnRouteSendsCodeWorkToTheServerAndKeepsDocumentsHere(t *testing.T) {
	srv, svc, remote := newPlacementServer(t, "vm")
	if body, status, _ := doRequest(t, srv, "PUT", "/api/v1/worker-placement/default", `{"runsOn":"vm"}`); status != http.StatusOK {
		t.Fatalf("set default: %d %s", status, body)
	}

	body, status, _ := doRequest(t, srv, "POST", "/api/v1/sessions", `{"projectId":"ao","harness":"codex","requestedOutput":"artifact","displayName":"Doc"}`)
	if status != http.StatusCreated || svc.lastSpawn.ProjectID != "ao" {
		t.Fatalf("artifact spawn: %d %s", status, body)
	}
	if got := spawnPlacementOf(t, body); got.RunsOn != "local" || got.Reason != "requested_output" {
		t.Fatalf("artifact placement %+v", got)
	}

	svc.lastSpawn.ProjectID = ""
	body, status, _ = doRequest(t, srv, "POST", "/api/v1/sessions", `{"projectId":"ao","harness":"codex","displayName":"Fix"}`)
	if status != http.StatusCreated || svc.lastSpawn.ProjectID != "" || len(remote.spawned) != 1 || remote.spawned[0].Host != "vm" || remote.spawned[0].LocalProjectID != "ao" {
		t.Fatalf("a worker placed on vm must start there and not here: %d %s %+v", status, body, remote.spawned)
	}
	if got := spawnPlacementOf(t, body); got.RunsOn != "vm" || got.WorkerHost != "vm" || got.Reason != "global" {
		t.Fatalf("server placement %+v", got)
	}

	body, status, _ = doRequest(t, srv, "POST", "/api/v1/sessions", `{"projectId":"ao","harness":"codex","displayName":"Fix","workerHost":"local"}`)
	if status != http.StatusCreated || svc.lastSpawn.ProjectID != "ao" {
		t.Fatalf("forced local: %d %s", status, body)
	}
	if got := spawnPlacementOf(t, body); got.RunsOn != "local" || got.Reason != "override" {
		t.Fatalf("forced local placement %+v", got)
	}
	if len(remote.spawned) != 1 {
		t.Fatalf("forced local reached the server: %+v", remote.spawned)
	}
}

func TestSpawnRouteRefusesAnUnknownServerWithoutSpawningHere(t *testing.T) {
	srv, svc, _ := newPlacementServer(t, "vm")
	body, status, _ := doRequest(t, srv, "POST", "/api/v1/sessions", `{"projectId":"ao","harness":"codex","displayName":"Fix","workerHost":"gone"}`)
	assertErrorCode(t, body, status, http.StatusNotFound, "WORKER_HOST_NOT_FOUND")
	if svc.lastSpawn.ProjectID != "" {
		t.Fatalf("spawned here after a refusal: %+v", svc.lastSpawn)
	}
}

// TestRemoteSpawnRefusalsNeverSpawnHere: each refusal keeps its code and neither route spawns here.
func TestRemoteSpawnRefusalsNeverSpawnHere(t *testing.T) {
	refusals := []struct {
		err    error
		status int
	}{
		{apierr.Conflict("WORKER_HOST_BRANCH_NOT_PUSHED", "Branch main has a commit that is not on origin", nil), http.StatusConflict},
		{apierr.Invalid("WORKER_HOST_PROJECT_HAS_NO_REMOTE", "Project ao has no origin repository", nil), http.StatusBadRequest},
		{apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Server vm cannot be reached right now"), http.StatusServiceUnavailable},
		{apierr.Conflict("WORKER_HOST_NEEDS_SIGN_IN", "Server vm cannot take new workers until it is signed in. Sign in to GitHub on the server", nil), http.StatusConflict},
	}
	for _, refusal := range refusals {
		var api *apierr.Error
		_ = errors.As(refusal.err, &api)
		t.Run(api.Code, func(t *testing.T) {
			srv, svc, remote := newPlacementServer(t, "vm")
			remote.refusal = refusal.err
			if body, status, _ := doRequest(t, srv, "PUT", "/api/v1/worker-placement/default", `{"runsOn":"vm"}`); status != http.StatusOK {
				t.Fatalf("set default: %d %s", status, body)
			}
			body, status, _ := doRequest(t, srv, "POST", "/api/v1/sessions", `{"projectId":"ao","harness":"codex","displayName":"Fix"}`)
			assertErrorCode(t, body, status, refusal.status, api.Code)
			body, status, _ = doRequest(t, srv, "POST", "/api/v1/orchestrators/delegate", `{"projectId":"ao","brief":"Fix"}`)
			assertErrorCode(t, body, status, refusal.status, api.Code)
			if svc.lastSpawn.ProjectID != "" || svc.delegationInput.ProjectID != "" {
				t.Fatalf("a refused server spawn ran here: %+v, %+v", svc.lastSpawn, svc.delegationInput)
			}
		})
	}
}

func TestWorkerPlacementRoutes(t *testing.T) {
	srv, _, _ := newPlacementServer(t, "vm")
	body, status, _ := doRequest(t, srv, "PUT", "/api/v1/worker-placement/projects/ao", `{"runsOn":"vm"}`)
	if status != http.StatusOK {
		t.Fatalf("set project: %d %s", status, body)
	}
	var view controllers.WorkerPlacementView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if view.Default != "local" || len(view.Projects) != 1 || view.Projects[0].ProjectID != "ao" || view.Projects[0].RunsOn != "vm" {
		t.Fatalf("view %+v", view)
	}

	body, status, _ = doRequest(t, srv, "GET", "/api/v1/worker-placement/resolve?projectId=ao", "")
	var placed controllers.SpawnPlacement
	if status != http.StatusOK || json.Unmarshal(body, &placed) != nil || placed.WorkerHost != "vm" || placed.Reason != "project" {
		t.Fatalf("resolve: %d %s", status, body)
	}
	body, status, _ = doRequest(t, srv, "GET", "/api/v1/worker-placement/resolve?projectId=ao&kind=orchestrator", "")
	if status != http.StatusOK || json.Unmarshal(body, &placed) != nil || placed.RunsOn != "local" || placed.Reason != "session_kind" {
		t.Fatalf("resolve orchestrator: %d %s", status, body)
	}

	body, status, _ = doRequest(t, srv, "PUT", "/api/v1/worker-placement/projects/missing", `{"runsOn":"vm"}`)
	assertErrorCode(t, body, status, http.StatusNotFound, "PROJECT_NOT_FOUND")
	body, status, _ = doRequest(t, srv, "PUT", "/api/v1/worker-placement/default", `{"runsOn":"default"}`)
	assertErrorCode(t, body, status, http.StatusBadRequest, "WORKER_PLACEMENT_INVALID")
}

func delegatePlacementOf(t *testing.T, body []byte) (controllers.DelegateTaskResponse, controllers.SpawnPlacement) {
	t.Helper()
	var resp controllers.DelegateTaskResponse
	if err := json.Unmarshal(body, &resp); err != nil || resp.Placement == nil {
		t.Fatalf("no placement in %s (%v)", body, err)
	}
	return resp, *resp.Placement
}

func TestDelegateRoutePlacesTheTask(t *testing.T) {
	srv, svc, remote := newPlacementServer(t, "vm")
	if body, status, _ := doRequest(t, srv, "PUT", "/api/v1/worker-placement/projects/ao", `{"runsOn":"vm"}`); status != http.StatusOK {
		t.Fatalf("set project: %d %s", status, body)
	}

	body, status, _ := doRequest(t, srv, "POST", "/api/v1/orchestrators/delegate", `{"projectId":"ao","brief":"Fix the bug","agent":"codex","model":"m1"}`)
	if status != http.StatusAccepted || svc.delegationInput.ProjectID != "" || len(remote.spawned) != 1 {
		t.Fatalf("a task placed on vm must start there and not here: %d %s %+v", status, body, remote.spawned)
	}
	if got := remote.spawned[0]; got.Host != "vm" || got.LocalProjectID != "ao" || got.Prompt != "Fix the bug" || got.Harness != "codex" || got.Model != "m1" {
		t.Fatalf("remote spawn %+v", got)
	}
	resp, placed := delegatePlacementOf(t, body)
	if resp.WorkerID != "vm-ao-1" || placed.RunsOn != "vm" || placed.Reason != "project" {
		t.Fatalf("response %+v placement %+v", resp, placed)
	}

	body, status, _ = doRequest(t, srv, "POST", "/api/v1/orchestrators/delegate", `{"projectId":"ao","brief":"Fix","workerHost":"local"}`)
	if status != http.StatusAccepted || svc.delegationInput.ProjectID != "ao" || len(remote.spawned) != 1 {
		t.Fatalf("forced local: %d %s", status, body)
	}
	if _, placed := delegatePlacementOf(t, body); placed.RunsOn != "local" || placed.Reason != "override" {
		t.Fatalf("forced local placement %+v", placed)
	}

	svc.delegationInput.ProjectID = ""
	body, status, _ = doRequest(t, srv, "POST", "/api/v1/orchestrators/delegate", `{"projectId":"ao","brief":"Fix","accountId":"work"}`)
	if status != http.StatusAccepted || svc.delegationInput.ProjectID != "ao" || len(remote.spawned) != 1 {
		t.Fatalf("an account task stays here: %d %s", status, body)
	}
	if _, placed := delegatePlacementOf(t, body); placed.Reason != "account" {
		t.Fatalf("account placement %+v", placed)
	}

	// An account with a server names one of the server's accounts; a person's
	// start is checked for usage unless started anyway.
	body, status, _ = doRequest(t, srv, "POST", "/api/v1/orchestrators/delegate", `{"projectId":"ao","brief":"Fix","accountId":"work","workerHost":"vm"}`)
	if status != http.StatusAccepted || len(remote.spawned) != 2 {
		t.Fatalf("a server account task: %d %s", status, body)
	}
	if got := remote.spawned[1]; got.Host != "vm" || got.Account != "work" || got.AccountUsage != domain.AccountUsageGuard {
		t.Fatalf("remote spawn %+v", got)
	}
	body, status, _ = doRequest(t, srv, "POST", "/api/v1/sessions", `{"projectId":"ao","harness":"codex","displayName":"Fix","workerHost":"vm","accountId":"work","allowExhaustedAccount":true}`)
	if status != http.StatusCreated || len(remote.spawned) != 3 || remote.spawned[2].AccountUsage != domain.AccountUsageAllow {
		t.Fatalf("started anyway: %d %s %+v", status, body, remote.spawned)
	}
	if !strings.Contains(string(body), `"account":{"accountId":"work"`) {
		t.Fatalf("the response does not say which account: %s", body)
	}
}

func TestResolveRouteKeepsAttachmentsAccountsAndPipelinesHere(t *testing.T) {
	srv, _, _ := newPlacementServer(t, "vm")
	if body, status, _ := doRequest(t, srv, "PUT", "/api/v1/worker-placement/default", `{"runsOn":"vm"}`); status != http.StatusOK {
		t.Fatalf("set default: %d %s", status, body)
	}
	for flag, reason := range map[string]string{"attachments": "attachments", "account": "account", "pipeline": "pipeline"} {
		body, status, _ := doRequest(t, srv, "GET", "/api/v1/worker-placement/resolve?projectId=ao&"+flag+"=true", "")
		var placed controllers.SpawnPlacement
		if status != http.StatusOK || json.Unmarshal(body, &placed) != nil || placed.RunsOn != "local" || placed.Reason != reason {
			t.Fatalf("%s: %d %s", flag, status, body)
		}
	}
}

func TestDelegateRouteKeepsABriefWithStagedFilesHere(t *testing.T) {
	srv, svc, remote := newPlacementServer(t, "vm")
	if body, status, _ := doRequest(t, srv, "PUT", "/api/v1/worker-placement/default", `{"runsOn":"vm"}`); status != http.StatusOK {
		t.Fatalf("set default: %d %s", status, body)
	}
	brief := `Fix this\n\nAttached files (read these files in the workspace for context):\n- .ao/attachments/image-ab12.png`
	body, status, _ := doRequest(t, srv, "POST", "/api/v1/orchestrators/delegate", `{"projectId":"ao","brief":"`+brief+`","taskPreparation":"prep-1"}`)
	if status != http.StatusAccepted || svc.delegationInput.ProjectID != "ao" || len(remote.spawned) != 0 {
		t.Fatalf("staged files must keep the task here: %d %s %+v", status, body, remote.spawned)
	}
	if _, placed := delegatePlacementOf(t, body); placed.RunsOn != "local" || placed.Reason != "attachments" {
		t.Fatalf("placement %+v", placed)
	}
	body, status, _ = doRequest(t, srv, "POST", "/api/v1/orchestrators/delegate", `{"projectId":"ao","brief":"`+brief+`","workerHost":"vm"}`)
	assertErrorCode(t, body, status, http.StatusBadRequest, "WORKER_HOST_SPAWN_UNSUPPORTED")
	if len(remote.spawned) != 0 {
		t.Fatalf("staged files reached the server: %+v", remote.spawned)
	}
	// Prose that mentions the folder is not a staged file.
	body, status, _ = doRequest(t, srv, "POST", "/api/v1/orchestrators/delegate", `{"projectId":"ao","brief":"Clean up the .ao/attachments folder handling"}`)
	if status != http.StatusAccepted || len(remote.spawned) != 1 {
		t.Fatalf("plain brief: %d %s", status, body)
	}
}

type routingModeProjects struct {
	projectsvc.Manager
	mode domain.SmartRoutingMode
}

func (p routingModeProjects) Get(_ context.Context, id domain.ProjectID) (projectsvc.GetResult, error) {
	return projectsvc.GetResult{Project: &projectsvc.Project{ID: id, Config: &domain.ProjectConfig{SmartRouting: &domain.SmartRoutingConfig{Mode: p.mode}}}}, nil
}

func TestRemotePlacementRecordsHostAndPromptOnController(t *testing.T) {
	for _, tc := range []struct {
		mode               domain.SmartRoutingMode
		path, body, reason string
		decision           bool
	}{
		{mode: domain.SmartRoutingOff, path: "/api/v1/sessions", body: `{"kind":"worker","projectId":"ao","harness":"codex","workerHost":"vm-ci-1","prompt":"Raw task\n","displayName":"Test host","category":"general"}`, reason: "remote_placement"},
		{mode: domain.SmartRoutingOn, path: "/api/v1/sessions", body: `{"kind":"worker","projectId":"ao","defaultHarness":"claude-code","workerHost":"vm-ci-1","prompt":"Raw task\n","displayName":"Test host","category":"general"}`, reason: "server_placement", decision: true},
		{mode: domain.SmartRoutingPreview, path: "/api/v1/sessions", body: `{"kind":"worker","projectId":"ao","defaultHarness":"claude-code","workerHost":"vm-ci-1","prompt":"Raw task\n","displayName":"Test host","category":"general"}`, reason: "server_placement", decision: true},
		{mode: domain.SmartRoutingOn, path: "/api/v1/orchestrators/delegate", body: `{"projectId":"ao","brief":"Raw task\n","workerHost":"vm-ci-1","category":"general"}`, reason: "server_placement", decision: true},
		{mode: domain.SmartRoutingOn, path: "/api/v1/orchestrators/delegate", body: `{"projectId":"ao","brief":"Raw task\n","workerHost":"vm-ci-1","agent":"codex"}`, reason: "manual_override", decision: true},
	} {
		t.Run(string(tc.mode)+" "+tc.reason+" "+tc.path, func(t *testing.T) {
			records := make(chan domain.RoutingLogRecord, 1)
			deps := httpd.APIDeps{
				Sessions: newFakeSessionService(), RemoteSessions: &fakeRemoteSpawner{}, Projects: routingModeProjects{mode: tc.mode},
				RoutingLogSink: func(row domain.RoutingLogRecord) { records <- row },
			}
			srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, deps, httpd.ControlDeps{}))
			defer srv.Close()
			body, status, _ := doRequest(t, srv, "POST", tc.path, tc.body)
			if status != http.StatusCreated && status != http.StatusAccepted {
				t.Fatalf("remote spawn: %d %s", status, body)
			}
			var resp struct {
				Session         struct{ RoutingDecision *domain.RoutePreviewResult } `json:"session"`
				RoutingDecision *domain.RoutePreviewResult
			}
			if err := json.Unmarshal(body, &resp); err != nil {
				t.Fatal(err)
			}
			decision := cmp.Or(resp.Session.RoutingDecision, resp.RoutingDecision)
			if (decision != nil) != tc.decision || decision != nil && decision.Reason != tc.reason {
				t.Fatalf("routing decision %+v in %s", decision, body)
			}
			if tc.reason == "server_placement" && (!strings.Contains(decision.Detail, "skipped: server placement") || !strings.Contains(decision.Detail, "general category was not applied")) {
				t.Fatalf("the spawn does not say routing was skipped: %q", decision.Detail)
			}
			select {
			case row := <-records:
				if row.WorkerHost != "vm-ci-1" || row.ProjectID != "ao" || row.SessionID != "vm-ci-1-ao-1" ||
					row.Prompt == nil || *row.Prompt != "Raw task\n" || row.Mode != tc.mode || row.Reason != tc.reason {
					t.Fatalf("remote placement record = %+v", row)
				}
				if tc.path == "/api/v1/sessions" && row.TaskName != "Test host" {
					t.Fatalf("task name = %q", row.TaskName)
				}
			default:
				t.Fatal("the controller did not record remote placement")
			}
		})
	}
}

type serverRouteSessions struct {
	*fakeSessionService
	routed chan ports.SpawnConfig
}

func (s serverRouteSessions) RouteOnServer(_ context.Context, cfg ports.SpawnConfig) (sessionsvc.ServerRoute, error) {
	s.routed <- cfg
	return sessionsvc.ServerRoute{}, nil
}

// The CLI sends the project's default agent with a server start; that is no
// pin, so the start is still routed with the server's sources.
func TestServerStartWithTheDefaultAgentIsRouted(t *testing.T) {
	routed := make(chan ports.SpawnConfig, 1)
	deps := httpd.APIDeps{
		Sessions: serverRouteSessions{newFakeSessionService(), routed}, RemoteSessions: &fakeRemoteSpawner{}, Projects: routingModeProjects{mode: domain.SmartRoutingOn},
	}
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, deps, httpd.ControlDeps{}))
	defer srv.Close()
	body, status, _ := doRequest(t, srv, "POST", "/api/v1/sessions", `{"kind":"worker","projectId":"ao","harness":"claude-code","defaultHarness":"claude-code","workerHost":"vm-ci-1","prompt":"Raw task","category":"general"}`)
	if status != http.StatusCreated {
		t.Fatalf("remote spawn: %d %s", status, body)
	}
	select {
	case cfg := <-routed:
		if cfg.Harness != "" || cfg.WorkerRouting == nil || cfg.WorkerRouting.Category != "general" {
			t.Fatalf("routed config harness=%q routing=%+v, want no harness pin and the category", cfg.Harness, cfg.WorkerRouting)
		}
	default:
		t.Fatal("the server start was not routed")
	}
}
