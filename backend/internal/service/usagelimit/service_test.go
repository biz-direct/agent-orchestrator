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
	mu sync.Mutex
	// failPut fails every write, as a daemon that stops before it writes.
	failPut     bool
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
	if f.failPut {
		return errors.New("daemon stopped")
	}
	w.Revision = f.waits[w.SessionID].Revision + 1
	f.waits[w.SessionID] = w
	return nil
}

// UpdateLimitWait writes w only at the revision it was read, as the store does.
func (f *fakeStore) UpdateLimitWait(_ context.Context, w domain.LimitWait, revision int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPut {
		return false, errors.New("daemon stopped")
	}
	if stored, ok := f.waits[w.SessionID]; !ok || stored.Revision != revision {
		return false, nil
	}
	w.Revision = revision + 1
	f.waits[w.SessionID] = w
	return true, nil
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
	mu    sync.Mutex
	clock func() time.Time
	reset time.Time
	// resets overrides reset for one account.
	resets map[string]time.Time
	bound  map[domain.SessionID]string
	used   map[string]float64
	fail   bool
	looks  int
	// onRead runs during a read of the session's own account.
	onRead  func()
	avoided [][]string
	extra   []map[string]int
}

func (f *fakeAccounts) resetOf(account string) time.Time {
	if at, ok := f.resets[account]; ok {
		return at
	}
	return f.reset
}

func (f *fakeAccounts) SessionAccountID(_ context.Context, id domain.SessionID, _ domain.AgentHarness) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bound[id], nil
}

func (f *fakeAccounts) SessionLimits(_ context.Context, id domain.SessionID, _ domain.AgentHarness, _ bool) (string, domain.AgentAccountLimits, error) {
	f.mu.Lock()
	hook := f.onRead
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return "", domain.AgentAccountLimits{}, errors.New("read failed")
	}
	account := f.bound[id]
	reset := f.resetOf(account)
	return account, domain.AgentAccountLimits{FetchedAt: f.clock(), Windows: []domain.AgentAccountLimitWindow{
		{UsedPercent: f.used[account], ResetsAt: &reset, DurationMinutes: 300},
	}}, nil
}

func (f *fakeAccounts) HandoffOutlook(_ context.Context, id domain.SessionID, _ domain.AgentHarness, _ string, avoid []string, extra map[string]int, _ time.Duration) (domain.HandoffOutlook, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.looks++
	f.avoided = append(f.avoided, avoid)
	copied := map[string]int{}
	for k, v := range extra {
		copied[k] = v
	}
	f.extra = append(f.extra, copied)
	var out domain.HandoffOutlook
	best, room := "", 10.0 // the reserve: under 10% left is no target
	for account, used := range f.used {
		if account == f.bound[id] || strings.Contains(strings.Join(avoid, ","), account) {
			continue
		}
		if 100-used <= 10 {
			if at := f.resetOf(account); at.After(f.clock()) && (out.NextRoom == nil || at.Before(*out.NextRoom)) {
				out.NextRoom = &at
			}
			continue
		}
		if left := 100 - used - float64(extra[account])*10; left > room || left == room && account < best {
			best, room = account, left
		}
	}
	out.Target = best
	return out, nil
}

type fakeSessions struct {
	mu         sync.Mutex
	store      *fakeStore
	accounts   *fakeAccounts
	clock      func() time.Time
	sends      []string
	wakes      []string
	plainWakes []string
	moves      []string
	sendErr    error
	startErr   error
	moveFails  bool
	// menu is true while the session's screen shows a menu, not a composer.
	menu bool
	// onSend runs before a send returns, as a daemon that stops mid-send.
	onSend func()
	// onStart runs before a started move returns.
	onStart func()
}

func (f *fakeSessions) StartAccountTransition(_ context.Context, id domain.SessionID, target string, _ domain.SessionInterfaceTransitionPolicy) (domain.SessionInterfaceTransition, error) {
	f.mu.Lock()
	err := f.startErr
	if err == nil {
		f.moves = append(f.moves, string(id)+"->"+target)
	}
	f.mu.Unlock()
	if err != nil {
		return domain.SessionInterfaceTransition{}, err
	}
	t := domain.SessionInterfaceTransition{ID: "move-" + string(id), SessionID: id, TargetAccountID: target, Phase: domain.SessionInterfaceTransitionRequested}
	f.store.mu.Lock()
	f.store.transitions[t.ID] = t
	f.store.mu.Unlock()
	f.mu.Lock()
	hook := f.onStart
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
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
	if f.sendErr != nil {
		defer f.mu.Unlock()
		return f.sendErr
	}
	f.sends = append(f.sends, string(id)+": "+message)
	hook := f.onSend
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (f *fakeSessions) ComposerReadyForAutomaticInput(context.Context, domain.SessionID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.menu, nil
}

// Wake resumes a parked session on a new launch with no message.
func (f *fakeSessions) Wake(_ context.Context, id domain.SessionID) (domain.SessionRecord, error) {
	f.mu.Lock()
	f.plainWakes = append(f.plainWakes, string(id))
	f.mu.Unlock()
	f.store.mu.Lock()
	delete(f.store.parkings, id)
	f.store.mu.Unlock()
	f.store.update(id, func(rec *domain.SessionRecord) {
		rec.Metadata.RuntimeLaunchID += "+woken"
		rec.Activity.State = domain.ActivityIdle
	})
	rec, _, _ := f.store.GetSession(context.Background(), id)
	return rec, nil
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
	// placed is the handoff setting a placing controller sent for a session,
	// which wins over enabled for it.
	placed   map[domain.SessionID]bool
	pressure bool
	notices  []StopNotice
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
		Enabled: func(_ context.Context, id domain.SessionID) bool {
			if on, ok := h.placed[id]; ok {
				return on
			}
			return h.enabled
		},
		Pressured: func(context.Context) (bool, error) { return h.pressure, nil },
		Notify:    func(_ context.Context, n StopNotice) { h.notices = append(h.notices, n) },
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
			if len(h.notices) != 0 {
				t.Fatalf("notices = %+v; a person acted, so nothing to tell", h.notices)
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
	if len(h.notices) != 1 || !strings.Contains(h.notices[0].Reason, "10 minutes") || h.notices[0].Session.ID != "w1" {
		t.Fatalf("notices = %+v, want one for the quick return", h.notices)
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
		if i == limitrecovery.MaxContinuesPerDay && (w.Phase != domain.LimitWaitStopped || !strings.Contains(w.StopReason, "6 times") ||
			len(h.notices) != 1 || !strings.Contains(h.notices[0].Reason, "6 times")) {
			t.Fatalf("seventh limit in a day: %+v, notices %+v", w, h.notices)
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

// The real case: Codex Pro is used up for its week, both Team accounts for
// their 5 hours, which reset in 20 minutes. The worker moves then, not in
// five days, and the looks do not use up its checks.
func TestAWaitingWorkerMovesWhenAnotherAccountResetsFirst(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"pro": 100, "team-a": 100, "team-b": 100}
	h.accounts.resets = map[string]time.Time{"pro": h.now.Add(5 * 24 * time.Hour), "team-a": h.now.Add(20 * time.Minute), "team-b": h.now.Add(20 * time.Minute)}
	h.worker("w1", "pro")
	h.limit("w1")
	h.sweep()
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitWaiting || w.LookAt == nil || !w.LookAt.Equal(h.now.Add(21*time.Minute)) || !w.ResumeAt.After(h.now.Add(4*24*time.Hour)) {
		t.Fatalf("no room anywhere yet: %+v, want a look just after the Team reset", w)
	}
	h.advance(10 * time.Minute)
	h.sweep()
	if len(h.sessions.moves) != 0 {
		t.Fatalf("moved before the reset: %v", h.sessions.moves)
	}
	h.advance(11 * time.Minute)
	h.accounts.used["team-a"], h.accounts.used["team-b"] = 0, 0
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitMoving || w.Checks != 0 || len(h.sessions.moves) != 1 {
		t.Fatalf("after the Team reset: %+v, moves %v", w, h.sessions.moves)
	}
}

// Unknown usage elsewhere is looked at again at a bounded interval.
func TestAWaitingWorkerLooksAgainWhileUsageIsUnknown(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"pro": 100}
	h.accounts.resets = map[string]time.Time{"pro": h.now.Add(5 * 24 * time.Hour)}
	h.worker("w1", "pro")
	h.limit("w1")
	h.sweep()
	// No other account reported: nothing to look for before the own reset.
	if w := h.store.wait("w1"); w.LookAt != nil {
		t.Fatalf("lookAt = %v, want none", w.LookAt)
	}
}

// Five workers hit one limit and one account has room: a pass moves two,
// and the rest stay due for the next passes instead of waiting for the reset.
func TestManyWorkersAtOneLimitAllMoveWithinAFewPasses(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100, "b": 10}
	ids := []domain.SessionID{"w1", "w2", "w3", "w4", "w5"}
	for _, id := range ids {
		h.worker(id, "a")
		h.limit(id)
		h.advance(time.Second)
	}
	for range 3 {
		h.sweep()
		h.advance(5 * time.Second)
	}
	for _, id := range ids {
		if w := h.store.wait(id); w.Phase != domain.LimitWaitMoving || w.TargetAccountID != "b" {
			t.Fatalf("%s after three passes: %+v", id, w)
		}
	}
	// Moves still running count on b when the next target is scored.
	if got := h.accounts.extra[len(h.accounts.extra)-1]["b"]; got < 4 {
		t.Fatalf("last look counted %d moves on b, want the ones still running", got)
	}
}

// A move that does not start, or does not commit, is tried again soon, a few
// times, and then the worker waits for its own reset.
func TestAMoveThatDoesNotStartIsTriedAgain(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100, "b": 10}
	h.worker("w1", "a")
	h.sessions.startErr = errors.New("busy")
	h.limit("w1")
	h.sweep()
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitWaiting || w.MoveTries != 1 || w.LookAt == nil || !w.LookAt.Equal(h.now.Add(limitrecovery.MoveRetry)) {
		t.Fatalf("failed start: %+v", w)
	}
	h.sessions.startErr = nil
	h.advance(limitrecovery.MoveRetry)
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitMoving {
		t.Fatalf("retried move: %+v", w)
	}
	h.sessions.moveFails = true
	h.advance(30 * time.Second)
	h.sessions.finishMove("w1")
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitWaiting || w.MoveTries != 2 || w.LookAt == nil {
		t.Fatalf("move that did not commit: %+v, want another try soon", w)
	}
	h.sessions.startErr = errors.New("busy")
	h.advance(limitrecovery.MoveRetry)
	h.sweep()
	if w := h.store.wait("w1"); w.MoveTries != limitrecovery.MaxMoveTries || w.LookAt != nil {
		t.Fatalf("after %d tries: %+v, want to wait for the own reset", limitrecovery.MaxMoveTries, w)
	}
}

// A menu on screen is never typed into: the continue waits, and stops with a
// notice when the screen never shows a plain prompt.
func TestAContinueIsNeverTypedIntoAMenu(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.advance(3 * time.Hour)
	h.accounts.used["a"] = 0
	h.sessions.menu = true
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitWaiting || len(h.sessions.sends) != 0 {
		t.Fatalf("menu on screen: %+v, sends %v", w, h.sessions.sends)
	}
	h.sessions.menu = false
	h.advance(retryAfter)
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != 1 {
		t.Fatalf("after the menu closed: %+v", w)
	}

	h = newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.advance(3 * time.Hour)
	h.accounts.used["a"] = 0
	h.sessions.menu = true
	for range limitrecovery.MaxChecks {
		h.sweep()
		h.advance(retryAfter)
	}
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitStopped || len(h.sessions.sends) != 0 || len(h.notices) != 1 || !strings.Contains(h.notices[0].Reason, "could not be delivered") {
		t.Fatalf("menu that stays: %+v, sends %v, notices %+v", w, h.sessions.sends, h.notices)
	}
}

// A worker AO parked while it waited is woken first, with no message, and
// moved once it runs.
func TestAParkedWorkerIsWokenAndThenMoved(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.advance(15 * time.Minute)
	h.store.update("w1", func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityExited })
	h.store.parkings["w1"] = domain.SessionParking{Reason: domain.ParkReasonIdle, Launch: "launch-w1"}
	// Another account gets room; the look before the own reset finds it.
	h.accounts.used["b"] = 10
	w := h.store.wait("w1")
	w.LookAt = new(h.now)
	_ = h.store.PutLimitWait(context.Background(), w)
	h.pressure = true
	h.sweep()
	if len(h.sessions.plainWakes) != 0 {
		t.Fatal("woken under memory pressure")
	}
	h.pressure = false
	h.advance(limitrecovery.MoveRetry)
	h.sweep()
	if len(h.sessions.plainWakes) != 1 || len(h.sessions.wakes)+len(h.sessions.sends) != 0 {
		t.Fatalf("plain wakes %v, nudges %v, sends %v; want one wake with no message", h.sessions.plainWakes, h.sessions.wakes, h.sessions.sends)
	}
	h.advance(5 * time.Second)
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitMoving || w.TargetAccountID != "b" {
		t.Fatalf("after the wake: %+v, want the move", w)
	}
}

// A daemon that stops after typing a continue but before recording it never
// types it twice: the session's own activity shows it arrived.
func TestARestartDuringAContinueNeverSendsItTwice(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delivered bool
		sends     int
	}{
		{name: "the turn started", delivered: true, sends: 1},
		{name: "nothing reached the session", sends: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.accounts.used = map[string]float64{"a": 100}
			h.worker("w1", "a")
			h.limit("w1")
			h.sweep()
			h.advance(3 * time.Hour)
			h.accounts.used["a"] = 0
			h.sessions.onSend = func() { h.store.mu.Lock(); h.store.failPut = true; h.store.mu.Unlock() }
			_ = h.svc.Sweep(context.Background()) // the record of the continue is lost
			h.sessions.onSend = nil
			h.store.failPut = false
			if w := h.store.wait("w1"); w.ContinuingAt == nil {
				t.Fatalf("attempt not recorded first: %+v", w)
			}
			h.advance(30 * time.Second)
			if tc.delivered {
				h.store.update("w1", func(r *domain.SessionRecord) { r.Activity.LastActivityAt = h.now })
			}
			h.svc = h.newService()
			h.sweep()
			h.advance(retryAfter)
			h.sweep()
			if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != tc.sends {
				t.Fatalf("%+v, sends %d; want %d", w, len(h.sessions.sends), tc.sends)
			}
		})
	}
}

// A limit that comes while the continue is being typed is the latest state:
// the sweep's write of its older copy is refused, the in-flight continue
// counts as the one the limit came straight back after, and one notice says so.
func TestALimitDuringTheContinueStopsWithOneNotice(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.advance(3 * time.Hour)
	h.accounts.used["a"] = 0
	h.sessions.onSend = func() { h.advance(time.Second); h.limit("w1") }
	h.sweep()
	h.sessions.onSend = nil
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitStopped || !strings.Contains(w.StopReason, "10 minutes") || len(w.Continues) != 1 {
		t.Fatalf("after a limit during the continue: %+v; want stopped by the quick return, the continue counted", w)
	}
	if len(h.notices) != 1 || !strings.Contains(h.notices[0].Reason, "10 minutes") {
		t.Fatalf("notices = %+v, want one", h.notices)
	}
	h.advance(time.Hour)
	h.sweep()
	if len(h.sessions.sends) != 1 || len(h.notices) != 1 || h.store.wait("w1").Phase != domain.LimitWaitStopped {
		t.Fatalf("later pass: sends %v, notices %+v, wait %+v", h.sessions.sends, h.notices, h.store.wait("w1"))
	}
}

// A limit recorded while the sweep reads the account is not overwritten by
// the step that read it; the next pass acts on the new limit.
func TestALimitRecordedDuringAnAccountReadIsKept(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.advance(time.Minute)
	newer := h.now
	h.accounts.onRead = func() { h.accounts.onRead = nil; h.limit("w1") }
	h.sweep()
	if w := h.store.wait("w1"); !w.FailedAt.Equal(newer) || w.Phase != domain.LimitWaitPending {
		t.Fatalf("after the read: %+v; want the limit recorded at %v, still pending", w, newer)
	}
	h.sweep()
	if w := h.store.wait("w1"); !w.FailedAt.Equal(newer) || w.Phase != domain.LimitWaitWaiting || w.ResumeAt == nil {
		t.Fatalf("next pass: %+v; want the new limit waiting for the reset", w)
	}
}

// The daily cap counts a continue that a new limit interrupted as made.
func TestTheCapCountsAContinueALimitInterrupted(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	for i := range limitrecovery.MaxContinuesPerDay {
		h.accounts.used["a"] = 100
		h.accounts.reset = h.now.Add(2 * time.Hour)
		h.limit("w1")
		h.sweep()
		h.advance(2*time.Hour + 2*time.Minute)
		h.accounts.used["a"] = 0
		if i == limitrecovery.MaxContinuesPerDay-1 {
			h.sessions.onSend = func() { h.advance(time.Second); h.limit("w1") }
		}
		h.sweep()
		h.advance(20 * time.Minute)
		h.store.update("w1", func(r *domain.SessionRecord) { r.Activity.LastActivityAt = h.now })
	}
	w := h.store.wait("w1")
	if len(w.Continues) != limitrecovery.MaxContinuesPerDay || !limitrecovery.CapReached(w, h.now) {
		t.Fatalf("continues = %v; want %d counted, the interrupted one too", w.Continues, limitrecovery.MaxContinuesPerDay)
	}
}

// A limit recorded while a move is being started takes the move over: once
// it commits, the session is continued on the new account.
func TestALimitRecordedWhileAMoveStartsAdoptsTheMove(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100, "b": 40}
	h.worker("w1", "a")
	h.limit("w1")
	var newer time.Time
	h.sessions.onStart = func() {
		h.sessions.onStart = nil
		h.advance(time.Second)
		newer = h.now
		h.limit("w1")
	}
	h.sweep()
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitMoving || w.TransitionID != "move-w1" || w.TargetAccountID != "b" || !w.FailedAt.Equal(newer) {
		t.Fatalf("after the move started: %+v; want the new limit moving to b", w)
	}
	h.sessions.finishMove("w1")
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != 1 {
		t.Fatalf("after the move: %+v, sends %v; want continued once", w, h.sessions.sends)
	}
}

// A continue that was not delivered is cleared at once, so activity much
// later is never taken for it, even while a hold delays the next step.
func TestAnUndeliveredContinueIsClearedBeforeAHold(t *testing.T) {
	h := newHarness(t)
	h.accounts.used = map[string]float64{"a": 100}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	h.advance(3 * time.Hour)
	h.accounts.used["a"] = 0
	h.sessions.onSend = func() { h.store.mu.Lock(); h.store.failPut = true; h.store.mu.Unlock() }
	_ = h.svc.Sweep(context.Background()) // the record of the continue is lost
	h.sessions.onSend = nil
	h.store.failPut = false
	// After a restart another move of the session runs: a hold that waits.
	h.store.transitions["other"] = domain.SessionInterfaceTransition{ID: "other", SessionID: "w1", Phase: domain.SessionInterfaceTransitionRequested}
	h.advance(30 * time.Second)
	h.svc = h.newService()
	h.sweep()
	if w := h.store.wait("w1"); w.ContinuingAt != nil || w.Phase != domain.LimitWaitWaiting {
		t.Fatalf("held: %+v; want the attempt cleared", w)
	}
	delete(h.store.transitions, "other")
	h.advance(time.Hour)
	h.store.update("w1", func(r *domain.SessionRecord) { r.Activity.LastActivityAt = h.now })
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitContinued || len(h.sessions.sends) != 2 {
		t.Fatalf("%+v, sends %d; want the continue typed again", w, len(h.sessions.sends))
	}
}

// A worker another computer placed follows that computer's handoff setting:
// its off wins over this server's on, and its on moves a worker although the
// server's own setting is off. The server's other sessions keep its own.
func TestAPlacedWorkerFollowsItsControllersHandoffSetting(t *testing.T) {
	for _, tc := range []struct {
		name   string
		server bool
		placed *bool
		moves  bool
	}{
		{name: "placed with handoff off, server on", server: true, placed: new(false), moves: false},
		{name: "placed with handoff on, server off", server: false, placed: new(true), moves: true},
		{name: "placed by an older controller, server on", server: true, moves: true},
		{name: "placed by an older controller, server off", server: false, moves: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.enabled = tc.server
			if tc.placed != nil {
				h.placed = map[domain.SessionID]bool{"w1": *tc.placed}
			}
			h.accounts.used = map[string]float64{"a": 100, "b": 10}
			h.worker("w1", "a")
			h.limit("w1")
			h.sweep()
			w := h.store.wait("w1")
			if moved := w.Phase == domain.LimitWaitMoving && len(h.sessions.moves) == 1; moved != tc.moves {
				t.Fatalf("wait %+v, moves %v; want moved = %v", w, h.sessions.moves, tc.moves)
			}
		})
	}
}

// The setting turned off while a move runs: the move is not undone halfway.
// It settles on its own (here it commits), and then AO stops without
// continuing the session.
func TestHandoffTurnedOffDuringAMoveLetsItSettleAndContinuesNothing(t *testing.T) {
	h := newHarness(t)
	h.placed = map[domain.SessionID]bool{"w1": true}
	h.accounts.used = map[string]float64{"a": 100, "b": 10}
	h.worker("w1", "a")
	h.limit("w1")
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitMoving {
		t.Fatalf("after the limit: %+v, want a move", w)
	}
	h.placed["w1"] = false
	h.sweep()
	if w := h.store.wait("w1"); w.Phase != domain.LimitWaitMoving {
		t.Fatalf("while the move runs: %+v, want it left to settle", w)
	}
	h.advance(30 * time.Second)
	h.sessions.finishMove("w1")
	h.sweep()
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitStopped || !strings.Contains(w.StopReason, "handoff is off") || len(h.sessions.sends) != 0 {
		t.Fatalf("after the move settled: %+v, sends %v", w, h.sessions.sends)
	}
	if got := h.accounts.bound["w1"]; got != "b" {
		t.Fatalf("session on %q, want the committed move's account b", got)
	}
}

// A server with one signed-in account has nowhere to move a worker: it waits
// for that account's reset and then continues it there.
func TestAServerWithOneAccountResumesAfterTheReset(t *testing.T) {
	h := newHarness(t)
	h.enabled = false
	h.placed = map[domain.SessionID]bool{"w1": true}
	h.accounts.used = map[string]float64{"only": 100}
	h.worker("w1", "only")
	h.limit("w1")
	h.sweep()
	w := h.store.wait("w1")
	if w.Phase != domain.LimitWaitWaiting || w.ResumeAt == nil || len(h.sessions.moves) != 0 {
		t.Fatalf("one account: %+v, moves %v; want a wait for the reset", w, h.sessions.moves)
	}
	h.advance(2*time.Hour + 2*time.Minute)
	h.accounts.used["only"] = 0
	h.sweep()
	w = h.store.wait("w1")
	if w.Phase != domain.LimitWaitContinued || len(h.sessions.moves) != 0 || len(h.sessions.sends) != 1 || !strings.Contains(h.sessions.sends[0], "has reset") {
		t.Fatalf("after the reset: %+v, moves %v, sends %v", w, h.sessions.moves, h.sessions.sends)
	}
}
