package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	queuedstartsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/queuedstart"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// spawnCapture records the starts the controller makes. Methods it does not
// override are not used by these tests.
type spawnCapture struct {
	SessionService
	spawnErr  error
	spawns    []ports.SpawnConfig
	delegated []sessionsvc.DelegateTaskInput
	callers   []access.Caller
	sessions  map[domain.SessionID]domain.Session
}

func (f *spawnCapture) Spawn(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
	f.spawns = append(f.spawns, cfg)
	f.callers = append(f.callers, access.CallerFrom(ctx))
	if f.spawnErr != nil {
		return domain.Session{}, 0, 0, f.spawnErr
	}
	return domain.Session{SessionRecord: domain.SessionRecord{ID: "w-new", ProjectID: cfg.ProjectID, Kind: cfg.Kind}}, 0, 0, nil
}

func (f *spawnCapture) DelegateTask(ctx context.Context, in sessionsvc.DelegateTaskInput) (sessionsvc.DelegateTaskOutcome, error) {
	f.delegated = append(f.delegated, in)
	f.callers = append(f.callers, access.CallerFrom(ctx))
	return sessionsvc.DelegateTaskOutcome{WorkerID: "w-task"}, nil
}

// RemoteSpawnPermission refuses bypass under a parent, as an orchestrator's
// approval ceiling does.
func (f *spawnCapture) RemoteSpawnPermission(_ context.Context, cfg ports.SpawnConfig) (domain.PermissionMode, error) {
	if cfg.AgentConfig.Permissions == domain.PermissionModeBypassPermissions {
		return "", apierr.Forbidden("APPROVAL_MODE_ABOVE_CEILING", "The parent session's approval ceiling does not allow bypass")
	}
	return cfg.AgentConfig.Permissions, nil
}

func (f *spawnCapture) Get(_ context.Context, id domain.SessionID) (domain.Session, error) {
	s, ok := f.sessions[id]
	if !ok {
		return domain.Session{}, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	return s, nil
}

// queueCapture keeps queued starts by request id, refusing another request
// under one, as the service does.
type queueCapture struct {
	byRequest map[string]domain.QueuedStart
	queued    []queuedstartsvc.QueueInput
}

func (f *queueCapture) Queue(_ context.Context, in queuedstartsvc.QueueInput) (domain.QueuedStart, error) {
	f.queued = append(f.queued, in)
	q := in.Start
	q.ID, q.State = "qs-1", domain.QueuedStartQueued
	f.byRequest[q.ClientRequestID] = q
	return q, nil
}

func (f *queueCapture) List(context.Context, domain.ProjectID) ([]domain.QueuedStart, error) {
	return nil, nil
}

func (f *queueCapture) Cancel(context.Context, string) (domain.QueuedStart, error) {
	return domain.QueuedStart{}, nil
}

func (f *queueCapture) Dismiss(context.Context, string) error { return nil }

func (f *queueCapture) ForClientRequest(_ context.Context, id, hash string) (domain.QueuedStart, bool, error) {
	q, ok := f.byRequest[id]
	if !ok {
		return domain.QueuedStart{}, false, nil
	}
	if q.ClientRequestHash != hash {
		return domain.QueuedStart{}, false, apierr.Conflict("CLIENT_REQUEST_CONFLICT", "clientRequestId belongs to a different task", nil)
	}
	return q, true, nil
}

func usedUpRefusal() error {
	decision := domain.RoutePreviewResult{Reason: "no_eligible_choice", Candidates: []domain.RouteCandidateUsage{{Weight: 0}}}
	return apierr.Conflict("ROUTING_MANUAL_CHOICE_REQUIRED", "Every eligible account is used up", map[string]any{"routingDecision": decision})
}

func postSpawn(t *testing.T, c *SessionsController, body string, caller *access.Caller) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(body))
	if caller != nil {
		r = r.WithContext(access.WithCaller(r.Context(), *caller))
	}
	w := httptest.NewRecorder()
	c.spawn(w, r)
	return w
}

func code(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return body.Code
}

// S3: a repeated request under the id of a queued start is answered with it
// while it waits, and with its session once it started; it never spawns.
// Asking with or without queueUntilReset is the same request; another task
// under the id is refused.
func TestRepeatedRequestIsAnsweredByItsQueuedStart(t *testing.T) {
	svc := &spawnCapture{spawnErr: usedUpRefusal(), sessions: map[domain.SessionID]domain.Session{
		"w-done": {SessionRecord: domain.SessionRecord{ID: "w-done", ProjectID: "proj", Kind: domain.KindWorker}},
	}}
	queues := &queueCapture{byRequest: map[string]domain.QueuedStart{}}
	c := &SessionsController{Svc: svc, QueuedStarts: queues}
	const request = `{"projectId":"proj","prompt":"fix it","clientRequestId":"req-1"`
	if w := postSpawn(t, c, request+`,"queueUntilReset":true}`, nil); w.Code != http.StatusAccepted {
		t.Fatalf("queueing: %d %s", w.Code, w.Body)
	}
	if len(svc.spawns) != 1 {
		t.Fatalf("spawns = %d", len(svc.spawns))
	}
	for _, body := range []string{request + `,"queueUntilReset":true}`, request + `}`} {
		w := postSpawn(t, c, body, nil)
		if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"id":"qs-1"`) {
			t.Fatalf("repeat while waiting: %d %s", w.Code, w.Body)
		}
	}
	started := queues.byRequest["req-1"]
	started.State, started.SessionID = domain.QueuedStartStarted, "w-done"
	queues.byRequest["req-1"] = started
	if w := postSpawn(t, c, request+`}`, nil); w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"id":"w-done"`) {
		t.Fatalf("repeat after it started: %d %s", w.Code, w.Body)
	}
	if w := postSpawn(t, c, `{"projectId":"proj","prompt":"another task","clientRequestId":"req-1"}`, nil); w.Code != http.StatusConflict || code(t, w) != "CLIENT_REQUEST_CONFLICT" {
		t.Fatalf("another task under the id: %d %s", w.Code, w.Body)
	}
	if len(svc.spawns) != 1 {
		t.Fatalf("a repeat spawned: %d spawns", len(svc.spawns))
	}
}

// S7: a caller with a grant may spawn, but not leave a start waiting that it
// could not see or cancel; a calling session is kept as the one that asked.
func TestQueueingRespectsTheCaller(t *testing.T) {
	t.Run("grant", func(t *testing.T) {
		queues := &queueCapture{byRequest: map[string]domain.QueuedStart{}}
		c := &SessionsController{Svc: &spawnCapture{spawnErr: usedUpRefusal()}, QueuedStarts: queues}
		grant := access.Caller{Kind: access.CallerToken, ID: "tok-1", Grant: &access.Grant{Level: access.LevelOperate}}
		w := postSpawn(t, c, `{"projectId":"proj","prompt":"x","queueUntilReset":true}`, &grant)
		if w.Code != http.StatusConflict || code(t, w) != "QUEUED_START_NOT_ALLOWED" || len(queues.queued) != 0 {
			t.Fatalf("%d %s, queued %d", w.Code, w.Body, len(queues.queued))
		}
	})
	t.Run("session", func(t *testing.T) {
		queues := &queueCapture{byRequest: map[string]domain.QueuedStart{}}
		c := &SessionsController{Svc: &spawnCapture{spawnErr: usedUpRefusal()}, QueuedStarts: queues}
		session := access.Caller{Kind: access.CallerSession, ID: "orch-9"}
		if w := postSpawn(t, c, `{"projectId":"proj","prompt":"x","queueUntilReset":true}`, &session); w.Code != http.StatusAccepted {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if q := queues.queued[0].Start; q.CallerSessionID != "orch-9" || q.ParentSessionID != "orch-9" {
			t.Fatalf("queued = %+v", q)
		}
	})
	t.Run("an approval mode above the parent's ceiling", func(t *testing.T) {
		queues := &queueCapture{byRequest: map[string]domain.QueuedStart{}}
		c := &SessionsController{Svc: &spawnCapture{spawnErr: usedUpRefusal()}, QueuedStarts: queues}
		w := postSpawn(t, c, `{"projectId":"proj","prompt":"x","parentSessionId":"orch-1","approvalMode":"bypass-permissions","queueUntilReset":true}`, nil)
		if w.Code != http.StatusForbidden || code(t, w) != "APPROVAL_MODE_ABOVE_CEILING" || len(queues.queued) != 0 {
			t.Fatalf("%d %s, queued %d", w.Code, w.Body, len(queues.queued))
		}
	})
}

// S6, S7: a replay routes as the live request did (the CLI's default harness
// is not a pin; the dialog's task is "ui"), under the calling session, and
// hands the stored approval mode to the spawn, which checks it against the
// project's settings as they are now.
func TestQueuedReplayRoutesAsTheLiveRequest(t *testing.T) {
	svc := &spawnCapture{}
	starter := QueuedStarter{C: &SessionsController{Svc: svc}}
	spawn := `{"projectId":"proj","kind":"worker","prompt":"x","harness":"codex","defaultHarness":"codex","category":"fast","approvalMode":"accept-edits"}`
	q := domain.QueuedStart{ID: "qs-1", ProjectID: "proj", Kind: domain.QueuedStartSpawn, CallerSessionID: "orch-1", StartTries: 1}
	if _, err := starter.Start(context.Background(), q, []byte(spawn)); err != nil {
		t.Fatal(err)
	}
	cfg := svc.spawns[0]
	if cfg.WorkerRouting == nil || cfg.WorkerRouting.Source != "cli" || cfg.WorkerRouting.DefaultHarness != "codex" || cfg.WorkerRouting.Category != "fast" {
		t.Fatalf("routing = %+v", cfg.WorkerRouting)
	}
	if cfg.ClientRequestID != "queued:qs-1:2" || cfg.AgentConfig.Permissions != domain.PermissionModeAcceptEdits || cfg.Async {
		t.Fatalf("cfg = %+v", cfg)
	}
	if svc.callers[0].Kind != access.CallerSession || svc.callers[0].ID != "orch-1" {
		t.Fatalf("caller = %+v", svc.callers[0])
	}

	task := domain.QueuedStart{ID: "qs-2", ProjectID: "proj", Kind: domain.QueuedStartDelegate}
	if _, err := starter.Start(context.Background(), task, []byte(`{"projectId":"proj","brief":"x","category":"docs"}`)); err != nil {
		t.Fatal(err)
	}
	if r := svc.delegated[0].WorkerRouting; r == nil || r.Source != "ui" || r.Category != "docs" || r.DefaultHarness != "" {
		t.Fatalf("task routing = %+v", r)
	}
	if svc.callers[1].Kind == access.CallerSession {
		t.Fatalf("a start nobody's session asked for ran as %+v", svc.callers[1])
	}
}

// poolPlacement sends every start to a server pool, counting how often it
// was asked.
type poolPlacement struct {
	WorkerPlacementService
	asked int
}

func (p *poolPlacement) Place(context.Context, workerhost.PlacementInput) (workerhost.Placement, error) {
	p.asked++
	return workerhost.Placement{Pool: []string{"pool-a"}}, nil
}

// A repeat of a request a queued start holds is answered before placement,
// so automatic placement cannot send it to a server pool as a second worker;
// for a spawn and for a new task.
func TestRepeatedRequestIsAnsweredBeforePlacement(t *testing.T) {
	queues := &queueCapture{byRequest: map[string]domain.QueuedStart{}}
	placement := &poolPlacement{}
	c := &SessionsController{Svc: &spawnCapture{}, QueuedStarts: queues, Placement: placement}

	spawn := SpawnSessionRequest{ProjectID: "proj", Prompt: "fix it", ClientRequestID: "req-1", Kind: domain.KindWorker}
	queues.byRequest["req-1"] = domain.QueuedStart{ID: "qs-1", State: domain.QueuedStartQueued, Kind: domain.QueuedStartSpawn,
		ClientRequestID: "req-1", ClientRequestHash: queuedRequestFingerprint("session", spawn)}
	if w := postSpawn(t, c, `{"projectId":"proj","prompt":"fix it","clientRequestId":"req-1"}`, nil); w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"id":"qs-1"`) {
		t.Fatalf("spawn repeat: %d %s", w.Code, w.Body)
	}

	task := DelegateTaskRequest{ProjectID: "proj", Brief: "fix it", ClientRequestID: "req-2"}
	queues.byRequest["req-2"] = domain.QueuedStart{ID: "qs-2", State: domain.QueuedStartStarted, SessionID: "w-2", Kind: domain.QueuedStartDelegate,
		ClientRequestID: "req-2", ClientRequestHash: queuedRequestFingerprint("delegate", task)}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/orchestrators/delegate", strings.NewReader(`{"projectId":"proj","brief":"fix it","clientRequestId":"req-2","queueUntilReset":true}`))
	w := httptest.NewRecorder()
	c.delegateTask(w, r)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"workerId":"w-2"`) {
		t.Fatalf("delegate repeat: %d %s", w.Code, w.Body)
	}
	if placement.asked != 0 {
		t.Fatalf("placement was asked %d times", placement.asked)
	}
}

// remoteCapture records the sessions it is asked to start on a server.
type remoteCapture struct {
	RemoteSessionRouter
	spawned []workerhost.SpawnInput
}

func (f *remoteCapture) SpawnRemoteSession(_ context.Context, in workerhost.SpawnInput) (workerhost.RemoteSession, error) {
	f.spawned = append(f.spawned, in)
	return workerhost.RemoteSession{ID: "remote-1"}, nil
}

// A new task sent to a server gets the same approval check as a spawn there:
// a mode above the limit is refused before the server is asked.
func TestDelegateToAServerChecksTheApprovalMode(t *testing.T) {
	for _, tc := range []struct {
		mode    domain.PermissionMode
		refused bool
	}{
		{mode: domain.PermissionModeBypassPermissions, refused: true},
		{mode: domain.PermissionModeAuto},
	} {
		remote := &remoteCapture{}
		c := &SessionsController{Svc: &spawnCapture{}, Remote: remote}
		w := httptest.NewRecorder()
		c.delegateRemote(w, httptest.NewRequest(http.MethodPost, "/api/v1/orchestrators/delegate", nil),
			DelegateTaskRequest{ProjectID: "proj", Brief: "x", ApprovalMode: tc.mode}, "host-a", nil, nil, nil)
		if tc.refused {
			if w.Code != http.StatusForbidden || len(remote.spawned) != 0 {
				t.Fatalf("%s: %d %s, spawned %d", tc.mode, w.Code, w.Body, len(remote.spawned))
			}
			continue
		}
		if w.Code != http.StatusAccepted || len(remote.spawned) != 1 || remote.spawned[0].ApprovalMode != string(tc.mode) {
			t.Fatalf("%s: %d %s, spawned %+v", tc.mode, w.Code, w.Body, remote.spawned)
		}
	}
}

// The spawn and delegate starts, live and replayed, pass their pipeline
// choice to the spawn, where the caller limit reads it.
func TestStartsPassTheirPipelineChoiceToTheSpawn(t *testing.T) {
	sel := &domain.PipelineSelection{Mode: domain.PipelineModeWorkflow, WorkflowID: "plan-build"}
	if cfg := spawnConfigFor(SpawnSessionRequest{Pipeline: sel}, "", nil, "", false, nil); cfg.Pipeline != sel || !cfg.RecordsPipeline {
		t.Fatalf("spawn pipeline = %+v", cfg.Pipeline)
	}
	if in := delegateInputFor(DelegateTaskRequest{Pipeline: sel}, nil, nil, ""); in.Pipeline != sel {
		t.Fatalf("delegate pipeline = %+v", in.Pipeline)
	}
}
