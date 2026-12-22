package usagelimit

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

var start = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

type fakeStore struct {
	mu          sync.Mutex
	waits       map[domain.SessionID]domain.LimitWait
	sessions    map[domain.SessionID]domain.SessionRecord
	parkings    map[domain.SessionID]domain.SessionParking
	reports     map[domain.SessionID][]domain.ReportRecord
	transitions map[string]domain.SessionInterfaceTransition
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		waits: map[domain.SessionID]domain.LimitWait{}, sessions: map[domain.SessionID]domain.SessionRecord{},
		parkings: map[domain.SessionID]domain.SessionParking{}, reports: map[domain.SessionID][]domain.ReportRecord{},
		transitions: map[string]domain.SessionInterfaceTransition{},
	}
}

func (f *fakeStore) PutLimitWait(_ context.Context, w domain.LimitWait) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waits[w.SessionID] = w
	return nil
}

func (f *fakeStore) GetLimitWait(_ context.Context, id domain.SessionID) (domain.LimitWait, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w, ok := f.waits[id]
	return w, ok, nil
}

func (f *fakeStore) ListActiveLimitWaits(context.Context) ([]domain.LimitWait, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.LimitWait
	for _, w := range f.waits {
		if w.Phase.Active() {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeStore) GetSession(_ context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.sessions[id]
	return rec, ok, nil
}

func (f *fakeStore) GetSessionParking(_ context.Context, id domain.SessionID) (domain.SessionParking, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.parkings[id]
	return p, ok, nil
}

func (f *fakeStore) ListReportsBySession(_ context.Context, id domain.SessionID) ([]domain.ReportRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reports[id], nil
}

func (f *fakeStore) GetActiveSessionInterfaceTransition(_ context.Context, id domain.SessionID) (domain.SessionInterfaceTransition, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.transitions {
		if t.SessionID == id && !t.Phase.Terminal() {
			return t, true, nil
		}
	}
	return domain.SessionInterfaceTransition{}, false, nil
}

func (f *fakeStore) GetSessionInterfaceTransition(_ context.Context, id string) (domain.SessionInterfaceTransition, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.transitions[id]
	return t, ok, nil
}

func (f *fakeStore) wait(id domain.SessionID) domain.LimitWait {
	w, _, _ := f.GetLimitWait(context.Background(), id)
	return w
}

func (f *fakeStore) update(id domain.SessionID, change func(*domain.SessionRecord)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := f.sessions[id]
	change(&rec)
	f.sessions[id] = rec
}

// fakeAccounts reports each account's used percent of one window that resets
// at reset, and picks a target with room the way the scorer would.
type fakeAccounts struct {
	mu      sync.Mutex
	clock   func() time.Time
	reset   time.Time
	bound   map[domain.SessionID]string
	used    map[string]float64
	fail    bool
	avoided [][]string
	extra   []map[string]int
}

func (f *fakeAccounts) SessionAccountID(_ context.Context, id domain.SessionID, _ domain.AgentHarness) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bound[id], nil
}

func (f *fakeAccounts) SessionLimits(_ context.Context, id domain.SessionID, _ domain.AgentHarness, _ bool) (string, domain.AgentAccountLimits, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return "", domain.AgentAccountLimits{}, errors.New("read failed")
	}
	account := f.bound[id]
	reset := f.reset
	return account, domain.AgentAccountLimits{FetchedAt: f.clock(), Windows: []domain.AgentAccountLimitWindow{
		{UsedPercent: f.used[account], ResetsAt: &reset, DurationMinutes: 300},
	}}, nil
}

func (f *fakeAccounts) HandoffTargetAvoiding(_ context.Context, id domain.SessionID, _ domain.AgentHarness, _ string, avoid []string, extra map[string]int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.avoided = append(f.avoided, avoid)
	copied := map[string]int{}
	for k, v := range extra {
		copied[k] = v
	}
	f.extra = append(f.extra, copied)
	best, room := "", 10.0 // the reserve: under 10% left is no target
	for account, used := range f.used {
		if account == f.bound[id] || strings.Contains(strings.Join(avoid, ","), account) {
			continue
		}
		if left := 100 - used - float64(extra[account])*10; left > room || left == room && account < best {
			best, room = account, left
		}
	}
	return best, nil
}

type fakeSessions struct {
	mu        sync.Mutex
	store     *fakeStore
	accounts  *fakeAccounts
	clock     func() time.Time
	sends     []string
	wakes     []string
	sendErr   error
	moveFails bool
}

func (f *fakeSessions) StartAccountTransition(_ context.Context, id domain.SessionID, target string, _ domain.SessionInterfaceTransitionPolicy) (domain.SessionInterfaceTransition, error) {
	t := domain.SessionInterfaceTransition{ID: "move-" + string(id), SessionID: id, TargetAccountID: target, Phase: domain.SessionInterfaceTransitionRequested}
	f.store.mu.Lock()
	f.store.transitions[t.ID] = t
	f.store.mu.Unlock()
	return t, nil
}

// finishMove settles the move: the session restarts on a new launch, bound
// to the target when it commits.
func (f *fakeSessions) finishMove(id domain.SessionID) {
	f.store.mu.Lock()
	t := f.store.transitions["move-"+string(id)]
	t.Phase = domain.SessionInterfaceTransitionCompleted
	if f.moveFails {
		t.Phase = domain.SessionInterfaceTransitionFailed
	}
	t.CompletedAt = f.clock()
	f.store.transitions[t.ID] = t
	f.store.mu.Unlock()
	f.store.update(id, func(rec *domain.SessionRecord) { rec.Metadata.RuntimeLaunchID += "+moved" })
	if !f.moveFails {
		f.accounts.mu.Lock()
		f.accounts.bound[id] = t.TargetAccountID
		f.accounts.mu.Unlock()
	}
}

func (f *fakeSessions) Send(_ context.Context, id domain.SessionID, message string, _ *ports.SpawnAttachment) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sends = append(f.sends, string(id)+": "+message)
	return nil
}

func (f *fakeSessions) WakeParkedForNudge(_ context.Context, id domain.SessionID, msg string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wakes = append(f.wakes, string(id)+": "+msg)
	return true, nil
}

type harness struct {
	t        *testing.T
	now      time.Time
	store    *fakeStore
	accounts *fakeAccounts
	sessions *fakeSessions
	enabled  bool
	pressure bool
	svc      *Service
}

func newHarness(t *testing.T) *harness {
	h := &harness{t: t, now: start, store: newFakeStore(), enabled: true}
	clock := func() time.Time { return h.now }
	h.accounts = &fakeAccounts{clock: clock, reset: start.Add(2 * time.Hour), bound: map[domain.SessionID]string{}, used: map[string]float64{}}
	h.sessions = &fakeSessions{store: h.store, accounts: h.accounts, clock: clock}
	h.svc = h.newService()
	return h
}

// newService builds the recovery on h's store, as a daemon start does.
func (h *harness) newService() *Service {
	return New(Config{
		Store: h.store, Accounts: h.accounts, Sessions: h.sessions,
		Enabled:   func(context.Context) bool { return h.enabled },
		Pressured: func(context.Context) (bool, error) { return h.pressure, nil },
		Clock:     func() time.Time { return h.now },
	})
}

// worker adds an idle terminal worker on account that just hit its limit.
func (h *harness) worker(id domain.SessionID, account string) domain.SessionRecord {
	rec := domain.SessionRecord{
		ID: id, Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeTUI,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: h.now},
		Metadata: domain.SessionMetadata{RuntimeLaunchID: "launch-" + string(id), LatestUserPromptAt: h.now.Add(-time.Hour)},
	}
	h.store.sessions[id] = rec
	h.accounts.bound[id] = account
	return rec
}

func (h *harness) limit(id domain.SessionID) {
	h.svc.RecordUsageLimit(context.Background(), h.store.sessions[id], "You've hit your usage limit. Try again later.", h.now)
}

func (h *harness) sweep() {
	h.t.Helper()
	if err := h.svc.Sweep(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) advance(d time.Duration) { h.now = h.now.Add(d) }

func TestALimitedWorkerMovesToAnAccountWithRoomAndContinues(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100, "b": 40, "nearly-empty": 95}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitMoving || w.TargetAccountID != "b" || w.AccountID != "a" {
		t.Fatalf("after the limit: %+v, want a move from a to b", w)
	}
	if got := h.accounts.avoided[0]; len(got) != 1 || got[0] != "a" {
		t.Fatalf("target avoided %v, want the account it left", got)
	}
	// Nothing is typed while the move runs.
	h.sweep()
	if len(h.sessions.sends) != 0 {
		t.Fatalf("sent during the move: %v", h.sessions.sends)
	}
	h.advance(30 * time.Second)
	h.sessions.finishMove("w1")
	h.sweep()
	w = h.store.wait("w1")
	if w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != 1 || !strings.Contains(h.sessions.sends[0], "moved this session") {
		t.Fatalf("after the move: %+v, sends %v", w, h.sessions.sends)
	}
}

func TestALimitedWorkerWithNoAccountWithRoomWaitsForTheResetThenContinues(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100, "b": 95}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	w := h.store.wait("w1")
	want := h.accounts.reset.Add(limitrecovery.ResetSlack)
	if w.Phase != domain.LimitWaitWaiting || w.ResumeAt == nil || !w.ResumeAt.Equal(want) || w.ResetsAt == nil {
		t.Fatalf("no target: %+v, want waiting until %v", w, want)
	}
	h.advance(time.Hour)
	h.sweep()
	if len(h.sessions.sends) != 0 {
		t.Fatal("continued before the reset")
	}
	h.advance(time.Hour + 2*time.Minute)
	h.accounts.used["a"] = 0
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != 1 || !strings.Contains(h.sessions.sends[0], "has reset") {
		t.Fatalf("after the reset: %+v, sends %v", w, h.sessions.sends)
	}
}

func TestAnAccountStillUsedUpAfterItsResetIsReadAgainLater(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.advance(2*time.Hour + 2*time.Minute)
	h.accounts.reset = h.now.Add(3 * time.Hour) // the provider moved the reset on
	h.sweep()
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitWaiting || w.Checks != 1 || !w.ResumeAt.Equal(h.accounts.reset.Add(limitrecovery.ResetSlack)) || len(h.sessions.sends) != 0 {
		t.Fatalf("still used up: %+v, sends %v", w, h.sessions.sends)
	}
}

func TestHandoffOffRecordsTheResetButMovesAndContinuesNothing(t *testing.T) {
	h := newHarness(t)
	h.enabled = false
	h.accounts.used = map[string]float64{"a": 100, "b": 10}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitWaiting || w.ResetsAt == nil {
		t.Fatalf("handoff off: %+v, want the reset shown", w)
	}
	h.advance(3 * time.Hour)
	h.accounts.used["a"] = 0
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitStopped || !strings.Contains(w.StopReason, "handoff is off") || len(h.sessions.sends)+len(h.sessions.wakes) != 0 {
		t.Fatalf("handoff off at the reset: %+v, sends %v", w, h.sessions.sends)
	}
}

func TestAWorkerIsNeverContinuedAfterAPersonActs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(h *harness)
		reason string
	}{
		{name: "typed a prompt", change: func(h *harness) {
			h.store.update("w1", func(r *domain.SessionRecord) { r.Metadata.LatestUserPromptAt = h.now })
		}, reason: "got input"},
		{name: "an AO message was sent", change: func(h *harness) {
			h.store.update("w1", func(r *domain.SessionRecord) { r.Metadata.LatestInteractionAt = h.now })
		}, reason: "got input"},
		{name: "killed", change: func(h *harness) {
			h.store.update("w1", func(r *domain.SessionRecord) { r.IsTerminated = true })
		}, reason: "ended"},
		{name: "stopped", change: func(h *harness) {
			h.store.update("w1", func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityExited })
		}, reason: "no longer idle"},
		{name: "waiting for a decision", change: func(h *harness) {
			h.store.update("w1", func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityWaitingInput })
		}, reason: "decision"},
		{name: "restarted", change: func(h *harness) {
			h.store.update("w1", func(r *domain.SessionRecord) { r.Metadata.RuntimeLaunchID = "launch-2" })
		}, reason: "restarted"},
		{name: "reported done", change: func(h *harness) {
			h.store.reports["w1"] = []domain.ReportRecord{{State: domain.ReportDone, CreatedAt: h.now.Add(-time.Minute)}}
		}, reason: "reported done"},
		{name: "parked by a person", change: func(h *harness) {
			h.store.update("w1", func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityExited })
			h.store.parkings["w1"] = domain.SessionParking{Reason: domain.ParkReasonManual, Launch: "launch-w1"}
		}, reason: "parked by a person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.accounts.used = map[string]float64{"a": 100}
			h.worker("w1", "a")
			h.limit("w1")
			h.sweep()
			h.advance(time.Minute)
			tc.change(h)
			h.advance(3 * time.Hour)
			h.accounts.used["a"] = 0
			h.sweep()
			w := h.store.wait("w1")
			if w.Phase != domain.LimitWaitStopped || !strings.Contains(w.StopReason, tc.reason) || len(h.sessions.sends)+len(h.sessions.wakes) != 0 {
				t.Fatalf("%+v, sends %v, wakes %v; want stopped for %q", w, h.sessions.sends, h.sessions.wakes, tc.reason)
			}
		})
	}
}

func TestAMoveThatContinuesLaterStillSaysItMoved(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100, "b": 10}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.sessions.sendErr = errors.New("the composer holds a draft") // the move commits with a draft on screen
	h.advance(30 * time.Second)
	h.sessions.finishMove("w1")
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitWaiting || len(h.sessions.sends) != 0 {
		t.Fatalf("with a draft: %+v, sends %v; want a retry", w, h.sessions.sends)
	}
	h.sessions.sendErr = nil
	h.advance(2 * time.Minute)
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != 1 || !strings.Contains(h.sessions.sends[0], "moved this session") {
		t.Fatalf("%+v, sends %v; want the moved text", w, h.sessions.sends)
	}
}

func TestAnOlderDoneReportDoesNotStopANewTask(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	// Done on an earlier task, two hours ago; the prompt an hour ago gave new work.
	h.store.reports["w1"] = []domain.ReportRecord{{State: domain.ReportDone, CreatedAt: h.now.Add(-2 * time.Hour)}}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.advance(3 * time.Hour)
	h.accounts.used["a"] = 0
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != 1 {
		t.Fatalf("%+v, sends %v; want the new task continued", w, h.sessions.sends)
	}
}

func TestAWorkerAOParkedWhileItWaitedIsWokenAtTheReset(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	// Auto-park stops the idle worker to save memory.
	h.advance(15 * time.Minute)
	h.store.update("w1", func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityExited })
	h.store.parkings["w1"] = domain.SessionParking{Reason: domain.ParkReasonIdle, Launch: "launch-w1"}
	h.advance(2 * time.Hour)
	h.accounts.used["a"] = 0
	h.pressure = true
	h.sweep()
	if len(h.sessions.wakes) != 0 || h.store.wait("w1").Phase != domain.LimitWaitWaiting {
		t.Fatal("woken under memory pressure")
	}
	h.pressure = false
	h.advance(time.Minute)
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.wakes) != 1 || len(h.sessions.sends) != 0 {
		t.Fatalf("parked by AO: %+v, wakes %v, sends %v", w, h.sessions.wakes, h.sessions.sends)
	}
}

func TestADraftOnScreenDelaysTheContinue(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.advance(3 * time.Hour)
	h.accounts.used["a"] = 0
	h.sessions.sendErr = errors.New("the composer holds a draft")
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitWaiting || !w.ResumeAt.Equal(h.now.Add(retryAfter)) {
		t.Fatalf("draft on screen: %+v", w)
	}
	h.sessions.sendErr = nil
	h.advance(retryAfter)
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != 1 {
		t.Fatalf("after the draft: %+v", w)
	}
}

func TestALimitThatComesBackRightAfterAContinueStops(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.advance(3 * time.Hour)
	h.accounts.used["a"] = 0
	h.sweep()
	h.advance(5 * time.Minute)
	h.store.update("w1", func(r *domain.SessionRecord) { r.Metadata.LatestInteractionAt = h.now.Add(-5 * time.Minute) })
	h.limit("w1")
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitStopped || !strings.Contains(w.StopReason, "10 minutes") {
		t.Fatalf("limit 5 minutes after a continue: %+v", w)
	}
}

func TestSixContinuesADayAtMost(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	for i := range limitrecovery.MaxContinuesPerDay + 1 {
		h.accounts.used["a"] = 100
		h.accounts.reset = h.now.Add(2 * time.Hour)
		h.limit("w1")
		h.sweep()
		h.advance(2*time.Hour + 2*time.Minute)
		h.accounts.used["a"] = 0
		h.sweep()
		w := h.store.wait("w1")
		if i < limitrecovery.MaxContinuesPerDay && w.Phase != domain.LimitWaitContinued {
			t.Fatalf("continue %d: %+v", i+1, w)
		}
		if i == limitrecovery.MaxContinuesPerDay && (w.Phase != domain.LimitWaitStopped || !strings.Contains(w.StopReason, "6 times")) {
			t.Fatalf("seventh limit in a day: %+v", w)
		}
		// The agent worked on after the continue, then hit the limit again.
		h.advance(20 * time.Minute)
		h.store.update("w1", func(r *domain.SessionRecord) { r.Activity.LastActivityAt = h.now })
	}
	_ = h.store.wait("w1")
}

func TestWorkersWaitingForOneResetAreStaggeredAndMovesAreCounted(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	for _, id := range []domain.SessionID{"w1", "w2", "w3"} {
		h.worker(id, "a")
		h.limit(id)
		h.advance(time.Second)
	}
	h.sweep()
	reset := h.accounts.reset.Add(limitrecovery.ResetSlack)
	for i, id := range []domain.SessionID{"w1", "w2", "w3"} {
		if w := h.store.wait(id); !w.ResumeAt.Equal(reset.Add(time.Duration(i) * limitrecovery.Stagger)) {
			t.Fatalf("%s resumes at %v, want %v", id, w.ResumeAt, reset.Add(time.Duration(i)*limitrecovery.Stagger))
		}
	}

	// Three sessions at a limit with two accounts with room: two moves per
	// pass, each counted when the next target is scored.
	h2 := newHarness(t)
	h2.accounts.used = map[string]float64{"a": 100, "b": 30, "c": 35}
	for _, id := range []domain.SessionID{"w1", "w2", "w3"} {
		h2.worker(id, "a")
		h2.limit(id)
		h2.advance(time.Second)
	}
	h2.sweep()
	if a, b := h2.store.wait("w1").TargetAccountID, h2.store.wait("w2").TargetAccountID; a != "b" || b != "c" {
		t.Fatalf("targets = %s, %s; want b then c once b counts the first move", a, b)
	}
	if w := h2.store.wait("w3"); w.Phase != domain.LimitWaitWaiting {
		t.Fatalf("third session: %+v, want it to wait for the next pass", w)
	}
}

func TestAWaitSurvivesARestart(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.svc = h.newService() // the daemon restarted
	h.advance(3 * time.Hour)
	h.accounts.used["a"] = 0
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != 1 {
		t.Fatalf("after a restart: %+v", w)
	}
}

func TestAFailedMoveWaitsForTheReset(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100, "b": 20}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.sessions.moveFails = true
	h.sessions.finishMove("w1")
	h.sweep()
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitWaiting || w.TransitionID != "" || w.LaunchID != "launch-w1+moved" || len(h.sessions.sends) != 0 {
		t.Fatalf("failed move: %+v", w)
	}
}

func TestAReadThatFailsWaitsForTheResetTheMessageNamed(t *testing.T) {
	h := newHarness(t)
	h.accounts.fail = true
	h.accounts.used = map[string]float64{"a": 100, "b": 0}
	h.worker("w1", "a")
	reset := start.Add(90 * time.Minute)
	h.svc.RecordUsageLimit(context.Background(), h.store.sessions["w1"], "Usage limit reached. Resets at "+reset.Format(time.RFC3339), h.now)
	h.sweep()
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitWaiting || w.ResetsAt == nil || !w.ResetsAt.Equal(reset) || w.TransitionID != "" {
		t.Fatalf("read failed: %+v, want waiting for the named reset and no move without a reading", w)
	}
}

func TestOnlyTerminalSessionsAreRecorded(t *testing.T) {
	h := newHarness(t)
	rec := h.worker("chat", "a")
	rec.Mode = domain.SessionModeChat
	h.svc.RecordUsageLimit(context.Background(), rec, "You've hit your usage limit", h.now)
	if _, found, _ := h.store.GetLimitWait(context.Background(), "chat"); found {
		t.Fatal("a chat session was recorded; chat has its own handoff")
	}
}
