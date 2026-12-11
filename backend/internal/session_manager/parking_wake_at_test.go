package sessionmanager

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func (f *fakeStore) SetSessionParkingWakeAt(_ context.Context, id domain.SessionID, wakeAt *time.Time, note string) error {
	fact, ok := f.parkings[id]
	if !ok {
		return nil
	}
	fact.WakeAt, fact.Note = wakeAt, note
	f.parkings[id] = fact
	return nil
}

func (f *fakeStore) SetSessionParkingLaunch(_ context.Context, id domain.SessionID, launch string) error {
	fact, ok := f.parkings[id]
	if !ok {
		return nil
	}
	fact.Launch = launch
	f.parkings[id] = fact
	return nil
}

func (f *fakeStore) ListSessionParkings(context.Context) (map[domain.SessionID]domain.SessionParking, error) {
	out := make(map[domain.SessionID]domain.SessionParking, len(f.parkings))
	for id, fact := range f.parkings {
		out[id] = fact
	}
	return out, nil
}

// testClock is a clock the test moves by hand.
type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time { return c.now }

func newWakeAtManager(t *testing.T) (*Manager, *fakeStore, *fakeMessenger, *testClock) {
	t.Helper()
	m, st, _, msg := newParkingTerminalManager(t)
	clock := &testClock{now: time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)}
	m.clock = clock.Now
	return m, st, msg, clock
}

func TestScheduledWakeDeliversTheNoteAtItsTime(t *testing.T) {
	m, st, msg, clock := newWakeAtManager(t)
	ctx := context.Background()
	wakeAt := clock.now.Add(30 * time.Minute)
	if _, err := m.ParkUntil(ctx, "mer-1", domain.ParkReasonManual, "check PR #5's CI", wakeAt); err != nil {
		t.Fatal(err)
	}
	if fact := st.parkings["mer-1"]; fact.WakeAt == nil || !fact.WakeAt.Equal(wakeAt) {
		t.Fatalf("parked fact wake time = %v, want %v", fact.WakeAt, wakeAt)
	}

	clock.now = wakeAt.Add(-time.Second)
	if err := m.WakeDueParked(ctx); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 0 {
		t.Fatalf("the sweep woke the worker before its time: %q", msg.msgs)
	}

	clock.now = wakeAt
	if err := m.WakeDueParked(ctx); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 1 {
		t.Fatalf("delivered %q, want the note once", msg.msgs)
	}
	if !strings.Contains(msg.msgs[0], "[AO] You were parked at") || !strings.Contains(msg.msgs[0], "no longer running.\n\ncheck PR #5's CI") {
		t.Fatalf("delivered %q, want the resume notice and then the note", msg.msgs[0])
	}
	if strings.Contains(msg.msgs[0], "note:") {
		t.Fatalf("the notice repeats the note it precedes: %q", msg.msgs[0])
	}
	if st.sessions["mer-1"].Metadata.RuntimeLaunchID != "launch-new" {
		t.Fatal("the scheduled wake did not resume the worker")
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the parked fact outlived the scheduled wake")
	}
	if err := m.WakeDueParked(ctx); err != nil || len(msg.msgs) != 1 {
		t.Fatalf("a second sweep = %v, delivered %q", err, msg.msgs)
	}
}

func TestScheduledWakeTimeIsRefusedUnlessInTheFuture(t *testing.T) {
	m, st, _, clock := newWakeAtManager(t)
	ctx := context.Background()
	for _, at := range []time.Time{clock.now, clock.now.Add(-time.Minute)} {
		if _, err := m.ParkUntil(ctx, "mer-1", domain.ParkReasonManual, "", at); !errors.Is(err, ErrWakeAtNotFuture) {
			t.Fatalf("park until %v = %v, want ErrWakeAtNotFuture", at, err)
		}
	}
	if _, parked := st.parkings["mer-1"]; parked {
		t.Fatal("a refused wake time parked the worker")
	}
}

func TestParkingAParkedWorkerAgainSetsItsWakeTime(t *testing.T) {
	m, st, _, clock := newWakeAtManager(t)
	ctx := context.Background()
	if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, "waiting on review"); err != nil {
		t.Fatal(err)
	}
	parkedAt := st.parkings["mer-1"].ParkedAt
	if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, ""); !errors.Is(err, ErrAlreadyParked) {
		t.Fatalf("park again without a wake time = %v, want ErrAlreadyParked", err)
	}

	first := clock.now.Add(time.Hour)
	if _, err := m.ParkUntil(ctx, "mer-1", domain.ParkReasonManual, "", first); err != nil {
		t.Fatal(err)
	}
	fact := st.parkings["mer-1"]
	if fact.WakeAt == nil || !fact.WakeAt.Equal(first) || fact.Note != "waiting on review" || !fact.ParkedAt.Equal(parkedAt) {
		t.Fatalf("parked fact = %+v, want the wake time set and the rest kept", fact)
	}

	second := clock.now.Add(2 * time.Hour)
	if _, err := m.ParkUntil(ctx, "mer-1", domain.ParkReasonManual, "check the review", second); err != nil {
		t.Fatal(err)
	}
	if fact := st.parkings["mer-1"]; !fact.WakeAt.Equal(second) || fact.Note != "check the review" {
		t.Fatalf("parked fact = %+v, want the new wake time and note", fact)
	}
}

func TestScheduledWakeMissedWhileTheDaemonWasDownFiresOnStart(t *testing.T) {
	m, st, msg, clock := newWakeAtManager(t)
	ctx := context.Background()
	wakeAt := clock.now.Add(10 * time.Minute)
	if _, err := m.ParkUntil(ctx, "mer-1", domain.ParkReasonManual, "check the deploy", wakeAt); err != nil {
		t.Fatal(err)
	}

	// The daemon restarts an hour later: a new manager over the same store.
	restarted := New(Deps{
		Runtime: m.runtime, Agents: m.agents, Workspace: m.workspace, Store: st, Messenger: msg, Lifecycle: m.lcm,
		DataDir:     t.TempDir(),
		LookPath:    func(string) (string, error) { return "/bin/true", nil },
		Executable:  func() (string, error) { return "/opt/ao", nil },
		NewLaunchID: func() string { return "launch-new" },
		Clock:       func() time.Time { return wakeAt.Add(time.Hour) },
	})
	if err := restarted.WakeDueParked(ctx); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 1 || !strings.Contains(msg.msgs[0], "running.\n\ncheck the deploy") {
		t.Fatalf("delivered %q, want the missed note on start", msg.msgs)
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the parked fact outlived the wake on start")
	}
}

func TestAnEarlierWakeCancelsTheScheduledWake(t *testing.T) {
	m, st, msg, clock := newWakeAtManager(t)
	ctx := context.Background()
	wakeAt := clock.now.Add(time.Hour)
	if _, err := m.ParkUntil(ctx, "mer-1", domain.ParkReasonManual, "check the deploy", wakeAt); err != nil {
		t.Fatal(err)
	}
	if err := m.Send(ctx, "mer-1", "CI failed", nil); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 1 {
		t.Fatalf("delivered %q, want the message", msg.msgs)
	}

	clock.now = wakeAt.Add(time.Minute)
	if err := m.WakeDueParked(ctx); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 1 {
		t.Fatalf("the sweep woke the worker again: %q", msg.msgs)
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the earlier wake kept the parked fact")
	}
}

func TestFailedScheduledWakeKeepsTheNoteAndIsNotRetriedBySweep(t *testing.T) {
	m, st, msg, clock := newWakeAtManager(t)
	ctx := context.Background()
	wakeAt := clock.now.Add(time.Minute)
	if _, err := m.ParkUntil(ctx, "mer-1", domain.ParkReasonManual, "check the deploy", wakeAt); err != nil {
		t.Fatal(err)
	}
	working := m.agents
	m.agents = singleAgent{agent: lostConversationAgent{recordingAgent: &recordingAgent{}}}
	clock.now = wakeAt

	if err := m.WakeDueParked(ctx); !errors.Is(err, ErrWakeFailed) {
		t.Fatalf("sweep = %v, want ErrWakeFailed", err)
	}
	fact := st.parkings["mer-1"]
	if fact.WakeAt != nil || fact.WakeFailedAt == nil || len(fact.PendingMessages) != 1 || fact.PendingMessages[0] != "check the deploy" {
		t.Fatalf("parked fact after a failed scheduled wake = %+v", fact)
	}
	if err := m.WakeDueParked(ctx); err != nil {
		t.Fatalf("a second sweep retried the failed wake: %v", err)
	}

	m.agents = working
	if _, err := m.Wake(ctx, "mer-1"); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 1 || !strings.Contains(msg.msgs[0], "running.\n\ncheck the deploy") {
		t.Fatalf("retry delivered %q, want the kept note", msg.msgs)
	}
}

func TestSweepDropsTheWakeTimeOfAFactThatNoLongerApplies(t *testing.T) {
	m, st, msg, clock := newWakeAtManager(t)
	ctx := context.Background()
	wakeAt := clock.now.Add(time.Minute)
	if _, err := m.ParkUntil(ctx, "mer-1", domain.ParkReasonManual, "check the deploy", wakeAt); err != nil {
		t.Fatal(err)
	}
	rec := st.sessions["mer-1"]
	rec.Metadata.RuntimeLaunchID = "launch-other"
	rec.Activity.State = domain.ActivityIdle
	st.sessions["mer-1"] = rec

	clock.now = wakeAt
	if err := m.WakeDueParked(ctx); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 0 {
		t.Fatalf("the sweep delivered to a session that is no longer parked: %q", msg.msgs)
	}
	if fact := st.parkings["mer-1"]; fact.WakeAt != nil {
		t.Fatalf("stale fact kept its wake time: %+v", fact)
	}
}

func TestShutdownDuringAScheduledWakeKeepsTheSchedule(t *testing.T) {
	m, st, msg, clock := newWakeAtManager(t)
	limit := parkWakeReadyLimit
	parkWakeReadyLimit = 300 * time.Millisecond
	t.Cleanup(func() { parkWakeReadyLimit = limit })
	wakeAt := clock.now.Add(time.Minute)
	if _, err := m.ParkUntil(context.Background(), "mer-1", domain.ParkReasonManual, "check the deploy", wakeAt); err != nil {
		t.Fatal(err)
	}
	daemon, shutdown := context.WithCancel(context.Background())
	// The resumed agent has not reported ready when the daemon shuts down.
	m.lcm = relaunchedLCM{fakeLCM: &fakeLCM{store: st}, after: func(rec *domain.SessionRecord) {
		rec.FirstSignalAt = time.Time{}
		shutdown()
	}}
	clock.now = wakeAt

	if err := m.WakeDueParked(daemon); err != nil {
		t.Fatalf("sweep interrupted by shutdown = %v, want nil", err)
	}
	fact, ok := st.parkings["mer-1"]
	if !ok || fact.WakeAt == nil || !fact.WakeAt.Equal(wakeAt) || fact.WakeFailedAt != nil || len(fact.PendingMessages) != 0 {
		t.Fatalf("parked fact after an interrupted wake = %+v (found %t), want the schedule kept and no failure", fact, ok)
	}
	if fact.Launch != "launch-new" || len(msg.msgs) != 0 {
		t.Fatalf("launch %q, delivered %q; want the fact on the started launch and nothing delivered", fact.Launch, msg.msgs)
	}

	// The next start finds the agent the interrupted wake started, ready.
	rec := st.sessions["mer-1"]
	rec.FirstSignalAt = clock.now
	st.sessions["mer-1"] = rec
	if err := m.WakeDueParked(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 1 || !strings.Contains(msg.msgs[0], "running.\n\ncheck the deploy") {
		t.Fatalf("delivered %q on the next start, want the note", msg.msgs)
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the parked fact outlived the wake on the next start")
	}
}
