package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	rules "github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// serverRefusing answers every server start with err.
type serverRefusing struct {
	remoteCapture
	err error
}

func (f *serverRefusing) SpawnRemoteSession(_ context.Context, in workerhost.SpawnInput) (workerhost.RemoteSession, error) {
	f.spawned = append(f.spawned, in)
	return workerhost.RemoteSession{}, f.err
}

// serverUsedUpRefusal is a server's refusal because its accounts are used up,
// as it reaches this computer: the reset is text once it crossed the wire.
func serverUsedUpRefusal(all bool, resetsAt string) error {
	details := map[string]any{"allExhausted": all}
	if resetsAt != "" {
		details["earliestResetAt"] = resetsAt
	}
	return apierr.Conflict(accountusage.Code, "Every codex account on server host-a is used up", details)
}

// A start refused on a server because every account there is used up waits
// for that server's earliest reset, when asked to; a start a controller
// placed, one not asked to wait, or a refusal with an account still left is
// refused as before.
func TestAServerUsedUpRefusalQueuesTheStart(t *testing.T) {
	reset := "2026-12-24T03:00:00Z"
	placedByController := func(r *http.Request) *http.Request {
		r.Header.Set(domain.WorkerPlacementHeader, "1")
		return r.WithContext(requestscope.WithCredential(requestscope.WithLAN(r.Context()), requestscope.Credential{Kind: requestscope.CredentialAccount}))
	}
	for _, tc := range []struct {
		name   string
		body   string
		err    error
		mutate func(*http.Request) *http.Request
		queued bool
		// offered is a refusal that says it may wait.
		offered bool
	}{
		{name: "a named server", body: `{"projectId":"proj","prompt":"x","workerHost":"host-a","clientRequestId":"r1","queueUntilReset":true}`, err: serverUsedUpRefusal(true, reset), queued: true},
		{name: "not asked to wait", body: `{"projectId":"proj","prompt":"x","workerHost":"host-a","clientRequestId":"r1"}`, err: serverUsedUpRefusal(true, reset), offered: true},
		{name: "an account still has room", body: `{"projectId":"proj","prompt":"x","workerHost":"host-a","clientRequestId":"r1","queueUntilReset":true}`, err: serverUsedUpRefusal(false, "")},
		{name: "a server that is down", body: `{"projectId":"proj","prompt":"x","workerHost":"host-a","clientRequestId":"r1","queueUntilReset":true}`, err: apierr.Unavailable("WORKER_HOST_UNREACHABLE", "down")},
		{name: "an account chosen by hand", body: `{"projectId":"proj","prompt":"x","workerHost":"host-a","accountId":"a1","clientRequestId":"r1","queueUntilReset":true}`, err: serverUsedUpRefusal(true, reset)},
		{name: "placed by a controller", body: `{"projectId":"proj","prompt":"x","workerHost":"host-a","clientRequestId":"r1","queueUntilReset":true}`, err: serverUsedUpRefusal(true, reset), mutate: placedByController},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queues := &queueCapture{byRequest: map[string]domain.QueuedStart{}}
			remote := &serverRefusing{err: tc.err}
			c := &SessionsController{Svc: &spawnCapture{}, Remote: remote, QueuedStarts: queues}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(tc.body))
			if tc.mutate != nil {
				r = tc.mutate(r)
			}
			w := httptest.NewRecorder()
			c.spawn(w, r)
			if !tc.queued {
				if w.Code == http.StatusAccepted || len(queues.queued) != 0 {
					t.Fatalf("queued: %d %s", w.Code, w.Body)
				}
				var refusal struct {
					Details map[string]any `json:"details"`
				}
				_ = json.Unmarshal(w.Body.Bytes(), &refusal)
				if offered := refusal.Details["queueable"] == true; offered != tc.offered {
					t.Fatalf("offered to wait = %v: %s", offered, w.Body)
				}
				if tc.offered && refusal.Details["resetsAt"] != reset {
					t.Fatalf("the offer names no reset: %s", w.Body)
				}
				return
			}
			if w.Code != http.StatusAccepted || len(queues.queued) != 1 {
				t.Fatalf("%d %s, queued %d", w.Code, w.Body, len(queues.queued))
			}
			in := queues.queued[0]
			if in.Start.Server != "host-a" || !in.Start.ServerNamed || !in.ServerUsedUp || in.ResetsAt == nil || in.ResetsAt.Format(time.RFC3339) != reset {
				t.Fatalf("queued %+v", in)
			}
			var stored SpawnSessionRequest
			if err := json.Unmarshal(in.Request, &stored); err != nil || stored.QueueUntilReset || stored.ClientRequestID != "" || stored.WorkerHost != "host-a" {
				t.Fatalf("stored request %s", in.Request)
			}
		})
	}
}

// The same holds for a new task from the composer, placed on a pool.
func TestAPoolTaskRefusedAsUsedUpWaitsForThePool(t *testing.T) {
	queues := &queueCapture{byRequest: map[string]domain.QueuedStart{}}
	c := &SessionsController{Svc: &spawnCapture{}, Remote: &serverRefusing{err: serverUsedUpRefusal(true, "")}, QueuedStarts: queues, Placement: &poolPlacement{}}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/orchestrators/delegate", strings.NewReader(`{"projectId":"proj","brief":"fix it","clientRequestId":"r2","queueUntilReset":true}`))
	w := httptest.NewRecorder()
	c.delegateTask(w, r)
	if w.Code != http.StatusAccepted || len(queues.queued) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if in := queues.queued[0]; in.Start.Server != workerhost.RunsOnPool || in.Start.ServerNamed || in.ResetsAt != nil || in.Start.Kind != domain.QueuedStartDelegate {
		t.Fatalf("queued %+v", in)
	}
}

// The replay keeps a named server and re-runs placement otherwise; it
// sends under the start's own request id with the approval its caller may
// give now, and never starts on this computer instead.
func TestAQueuedServerStartIsReplayedOnItsServer(t *testing.T) {
	remote := &remoteCapture{}
	starter := QueuedStarter{C: &SessionsController{Svc: &spawnCapture{}, Remote: remote, Placement: &poolPlacement{}}}
	record := func(string, string, []byte) error { return nil }
	unsent := func() error { return nil }
	named := domain.QueuedStart{ID: "qs-1", ProjectID: "proj", Kind: domain.QueuedStartSpawn, Server: "host-a", ServerNamed: true}
	if _, err := starter.StartOnServer(context.Background(), named, []byte(`{"projectId":"proj","prompt":"x","workerHost":"host-a","approvalMode":"auto"}`), record, unsent); err != nil {
		t.Fatal(err)
	}
	if in := remote.spawned[0]; in.Host != "host-a" || len(in.Pool) != 0 || in.ClientRequestID != named.StartRequestID() || in.ApprovalMode != "auto" || in.Sending == nil || in.Unsent == nil {
		t.Fatalf("named replay = %+v", in)
	}
	pool := domain.QueuedStart{ID: "qs-2", ProjectID: "proj", Kind: domain.QueuedStartDelegate, Server: workerhost.RunsOnPool}
	if _, err := starter.StartOnServer(context.Background(), pool, []byte(`{"projectId":"proj","brief":"x"}`), record, unsent); err != nil {
		t.Fatal(err)
	}
	if in := remote.spawned[1]; in.Host != "" || len(in.Pool) != 1 || in.Pool[0] != "pool-a" {
		t.Fatalf("pool replay = %+v", in)
	}

	starter.C.Placement = localPlacement{}
	_, err := starter.StartOnServer(context.Background(), pool, []byte(`{"projectId":"proj","brief":"x"}`), record, unsent)
	var attempt *rules.ServerAttemptError
	if !errors.As(err, &attempt) || attempt.Outcome != rules.ServerRefused || len(remote.spawned) != 2 {
		t.Fatalf("a project now placed here = %v", err)
	}
	if _, err := starter.StartOnServer(context.Background(), named, []byte(`{"projectId":"proj","prompt":"x","workerHost":"host-a","approvalMode":"bypass-permissions"}`), record, unsent); !errors.As(err, &attempt) || attempt.Outcome != rules.ServerRefused {
		t.Fatalf("a mode above what its caller may give now = %v", err)
	}
}

type localPlacement struct{ WorkerPlacementService }

func (localPlacement) Place(context.Context, workerhost.PlacementInput) (workerhost.Placement, error) {
	return workerhost.Placement{Host: LocalWorkerHost}, nil
}

// sender re-sends and looks up as told.
type sender struct {
	remoteCapture
	resent  [][]byte
	lookup  workerhost.RequestLookup
	sendErr error
}

func (f *sender) ResendRemoteSession(_ context.Context, _ workerhost.SentTarget, body []byte) (workerhost.RemoteSession, error) {
	f.resent = append(f.resent, body)
	return workerhost.RemoteSession{ID: "host-a-1"}, f.sendErr
}

func (f *sender) LookupRemoteRequest(context.Context, workerhost.SentTarget, string) (workerhost.RequestLookup, error) {
	return f.lookup, f.sendErr
}

// Q2: a start sent with a mode its caller may no longer give is held, not
// sent again; one within it is sent exactly as before.
func TestAResendWithATightenedModeIsHeld(t *testing.T) {
	sent := func(mode string) domain.QueuedStart {
		return domain.QueuedStart{ID: "qs-1", ProjectID: "proj", Kind: domain.QueuedStartSpawn, Server: "host-a", ServerNamed: true,
			SentTo: &domain.SentStart{Host: "host-a", HostID: "hid", Body: json.RawMessage(`{"projectId":"p","harness":"claude-code","approvalMode":"` + mode + `"}`)}}
	}
	remote := &sender{}
	starter := QueuedStarter{C: &SessionsController{Svc: &spawnCapture{}, Remote: remote}}
	request := []byte(`{"projectId":"proj","prompt":"x","workerHost":"host-a","harness":"claude-code","approvalMode":"accept-edits"}`)
	_, err := starter.ResendOnServer(context.Background(), sent("bypass-permissions"), request)
	var attempt *rules.ServerAttemptError
	if !errors.As(err, &attempt) || attempt.Outcome != rules.ServerUncertain || !strings.Contains(attempt.Reason, "tightened") || len(remote.resent) != 0 {
		t.Fatalf("a wider sent mode = %v, resent %d", err, len(remote.resent))
	}
	if id, err := starter.ResendOnServer(context.Background(), sent("default"), request); err != nil || id != "host-a-1" || len(remote.resent) != 1 {
		t.Fatalf("a stricter sent mode = %q, %v", id, err)
	}
}

// What a failed server start comes to: waiting does not count a try, an
// unknown outcome stays on its server, and only a real refusal ends it.
func TestServerFailuresAreSortedByWhatTheyMean(t *testing.T) {
	q := domain.QueuedStart{ID: "qs-1", Server: "host-a", ServerNamed: true}
	reset := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		err  error
		sent bool
		want rules.ServerOutcome
	}{
		{err: &workerhost.SpawnUnknownError{Host: "host-a", Err: errors.New("reset")}, want: rules.ServerUnknown},
		{err: &workerhost.SpawnUnknownError{Host: "host-a", Uncertain: true, Err: errors.New("conflict")}, want: rules.ServerUncertain},
		{err: workerhost.ErrSentHostChanged, want: rules.ServerGone},
		{err: apierr.NotFound("WORKER_HOST_NOT_FOUND", "gone"), want: rules.ServerGone},
		{err: serverUsedUpRefusal(true, reset.Format(time.RFC3339)), want: rules.ServerUsedUp},
		{err: apierr.Unavailable("WORKER_HOST_UNREACHABLE", "down"), want: rules.ServerWait},
		{err: apierr.Conflict("WORKER_HOST_FULL", "full", nil), want: rules.ServerWait},
		{err: apierr.Conflict("WORKER_HOST_NEEDS_SIGN_IN", "sign in", nil), want: rules.ServerWait},
		{err: apierr.Conflict("WORKER_HOST_NEEDS_UPDATE", "update", nil), want: rules.ServerWait},
		{err: apierr.Conflict("WORKER_HOST_POOL_UNAVAILABLE", "none free", nil), want: rules.ServerWait},
		{err: apierr.Conflict("WORKER_HOST_BRANCH_NOT_PUSHED", "push it", nil), want: rules.ServerRefused},
		{err: apierr.Invalid("UNKNOWN_HARNESS", "no", nil), want: rules.ServerRefused},
		{err: apierr.Invalid("UNKNOWN_HARNESS", "no", nil), sent: true, want: rules.ServerUnknown},
	} {
		var attempt *rules.ServerAttemptError
		if err := serverAttemptOf(q, tc.err, tc.sent); !errors.As(err, &attempt) || attempt.Outcome != tc.want {
			t.Errorf("%v (sent %v) = %v, want %v", tc.err, tc.sent, err, tc.want)
		} else if tc.want == rules.ServerUsedUp && (attempt.ResetsAt == nil || !attempt.ResetsAt.Equal(reset)) {
			t.Errorf("used up without its reset: %+v", attempt)
		}
	}
}

// The person sees the server a start waits for, never the request sent there.
func TestAShownQueuedStartHidesTheRequestSentToItsServer(t *testing.T) {
	q := shownQueuedStart(domain.QueuedStart{ID: "qs-1", Server: "host-a", SentTo: &domain.SentStart{Host: "host-a", HostID: "hid", Body: json.RawMessage(`{"prompt":"secret"}`)}})
	if q.SentTo == nil || q.SentTo.Host != "host-a" || q.SentTo.Body != nil || q.SentTo.HostID != "" {
		t.Fatalf("shown %+v", q.SentTo)
	}
}

// poolBusy answers every placement with a pool that has no free server.
type poolBusy struct{ WorkerPlacementService }

func (poolBusy) Place(context.Context, workerhost.PlacementInput) (workerhost.Placement, error) {
	return workerhost.Placement{}, apierr.Conflict("WORKER_HOST_POOL_UNAVAILABLE", "no server is free", nil)
}

// A1: the re-send's check compares approval modes only and never places: a
// pool that is full does not let a wider mode through, and a project placed
// here now does not hold a start whose mode is unchanged.
func TestAResendComparesTheModeWithoutPlacingIt(t *testing.T) {
	sentPool := func(mode string) domain.QueuedStart {
		return domain.QueuedStart{ID: "qs-1", ProjectID: "proj", Kind: domain.QueuedStartDelegate, Server: workerhost.RunsOnPool,
			SentTo: &domain.SentStart{Host: "host-a", HostID: "hid", Body: json.RawMessage(`{"projectId":"p","harness":"claude-code","approvalMode":"` + mode + `"}`)}}
	}
	request := []byte(`{"projectId":"proj","brief":"x","agent":"claude-code","approvalMode":"accept-edits"}`)
	for _, tc := range []struct {
		name      string
		placement WorkerPlacementService
		sent      string
		held      bool
	}{
		{name: "pool full, mode tightened", placement: poolBusy{}, sent: "bypass-permissions", held: true},
		{name: "placed here now, mode unchanged", placement: localPlacement{}, sent: "accept-edits"},
		{name: "no placement, mode unchanged", sent: "accept-edits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := &sender{}
			starter := QueuedStarter{C: &SessionsController{Svc: &spawnCapture{}, Remote: remote, Placement: tc.placement}}
			_, err := starter.ResendOnServer(context.Background(), sentPool(tc.sent), request)
			var attempt *rules.ServerAttemptError
			if held := errors.As(err, &attempt) && attempt.Outcome == rules.ServerUncertain; held != tc.held || (len(remote.resent) == 0) != tc.held {
				t.Fatalf("held %v (%v), resent %d", held, err, len(remote.resent))
			}
		})
	}
	// An approval that cannot be given now holds it too, never re-sends.
	remote := &sender{}
	starter := QueuedStarter{C: &SessionsController{Svc: &spawnCapture{}, Remote: remote}}
	refused := []byte(`{"projectId":"proj","brief":"x","agent":"claude-code","approvalMode":"bypass-permissions"}`)
	var attempt *rules.ServerAttemptError
	if _, err := starter.ResendOnServer(context.Background(), sentPool("bypass-permissions"), refused); !errors.As(err, &attempt) || attempt.Outcome != rules.ServerUncertain || len(remote.resent) != 0 {
		t.Fatalf("a mode its caller can no longer give = %v, resent %d", err, len(remote.resent))
	}
}

// K2: a refusal of a request sent again that proves no worker is a real
// answer: it forgets the send, and a definitive 4xx counts as a refusal.
func TestAProvenResendRefusalIsARealAnswer(t *testing.T) {
	q := domain.QueuedStart{ID: "qs-1", Server: "host-a", ServerNamed: true, SentTo: &domain.SentStart{Host: "host-a"}}
	for _, tc := range []struct {
		err      error
		want     rules.ServerOutcome
		noWorker bool
	}{
		{err: &workerhost.NoWorkerError{Err: apierr.Invalid("UNKNOWN_HARNESS", "no", nil)}, want: rules.ServerRefused, noWorker: true},
		{err: &workerhost.NoWorkerError{Err: apierr.Conflict("WORKER_HOST_FULL", "full", nil)}, want: rules.ServerWait, noWorker: true},
		{err: &workerhost.NoWorkerError{Err: serverUsedUpRefusal(true, "")}, want: rules.ServerUsedUp, noWorker: true},
		{err: apierr.Invalid("UNKNOWN_HARNESS", "no", nil), want: rules.ServerUnknown},
		{err: &workerhost.SpawnUnknownError{Host: "host-a", Err: errors.New("timeout")}, want: rules.ServerUnknown},
	} {
		var attempt *rules.ServerAttemptError
		if err := serverAttemptOf(q, tc.err, true); !errors.As(err, &attempt) || attempt.Outcome != tc.want || attempt.NoWorker != tc.noWorker {
			t.Errorf("%v = %+v, want %v (no worker %v)", tc.err, attempt, tc.want, tc.noWorker)
		}
	}
}

// K5: a caller with a grant cannot queue a start, so its refusal offers none.
func TestAGrantCallerIsNotOfferedToQueue(t *testing.T) {
	queues := &queueCapture{byRequest: map[string]domain.QueuedStart{}}
	c := &SessionsController{Svc: &spawnCapture{}, Remote: &serverRefusing{err: serverUsedUpRefusal(true, "")}, QueuedStarts: queues}
	grant := access.Caller{Kind: access.CallerToken, ID: "tok-1", Grant: &access.Grant{Level: access.LevelOperate}}
	w := postSpawn(t, c, `{"projectId":"proj","prompt":"x","workerHost":"host-a","clientRequestId":"r1"}`, &grant)
	if strings.Contains(w.Body.String(), `"queueable"`) || len(queues.queued) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// heldDuringSpawn records whether the request was held while it was handled.
type heldDuringSpawn struct {
	spawnCapture
	inFlight *ClientRequestsInFlight
	held     []bool
}

func (f *heldDuringSpawn) Spawn(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
	f.held = append(f.held, f.inFlight.Has(cfg.ClientRequestID))
	return f.spawnCapture.Spawn(ctx, cfg)
}

// K1: the server holds a request a controller placed while it handles it,
// before its row exists, and lets go when it answers; others are not held.
func TestAPlacedRequestIsHeldWhileItIsHandled(t *testing.T) {
	inFlight := NewClientRequestsInFlight()
	for _, placed := range []bool{true, false} {
		svc := &heldDuringSpawn{inFlight: inFlight}
		c := &SessionsController{Svc: svc, InFlight: inFlight}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(`{"projectId":"proj","prompt":"x","clientRequestId":"req-9"}`))
		if placed {
			r.Header.Set(domain.WorkerPlacementHeader, "1")
			r = r.WithContext(requestscope.WithCredential(requestscope.WithLAN(r.Context()), requestscope.Credential{Kind: requestscope.CredentialAccount}))
		}
		c.spawn(httptest.NewRecorder(), r)
		if len(svc.held) != 1 || svc.held[0] != placed || inFlight.Has("req-9") {
			t.Fatalf("placed %v: held during the spawn %v, held after %v", placed, svc.held, inFlight.Has("req-9"))
		}
	}
}

type routeRecorder struct {
	SessionService
	routed *ports.SpawnConfig
}

func (r routeRecorder) RouteOnServer(_ context.Context, cfg ports.SpawnConfig) (sessionsvc.ServerRoute, error) {
	*r.routed = cfg
	return sessionsvc.ServerRoute{}, nil
}

// A queued server start that names only the project's default agent, as the
// CLI sends it, is routed like the same start sent straight away.
func TestAQueuedServerStartWithTheDefaultAgentIsRouted(t *testing.T) {
	var routed ports.SpawnConfig
	s := QueuedStarter{C: &SessionsController{Svc: routeRecorder{routed: &routed}}}
	request := []byte(`{"kind":"worker","projectId":"ao","harness":"claude-code","defaultHarness":"claude-code","workerHost":"vm","prompt":"Raw task","category":"general"}`)
	if _, logged := s.queuedRoute(context.Background(), domain.QueuedStart{Kind: domain.QueuedStartSpawn}, request); logged == nil || len(logged.Pins) != 0 {
		t.Fatalf("logged = %+v, want a record with no pins", logged)
	}
	if routed.Harness != "" || routed.WorkerRouting == nil || routed.WorkerRouting.Category != "general" {
		t.Fatalf("routed harness=%q routing=%+v, want no harness pin and the category", routed.Harness, routed.WorkerRouting)
	}
}
