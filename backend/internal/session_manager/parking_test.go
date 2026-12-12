package sessionmanager

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func (f *fakeStore) GetSessionParking(_ context.Context, id domain.SessionID) (domain.SessionParking, bool, error) {
	fact, ok := f.parkings[id]
	return fact, ok, nil
}

func (f *fakeStore) ParkSession(_ context.Context, id domain.SessionID, parking domain.SessionParking) (bool, error) {
	if f.parkings == nil {
		f.parkings = map[domain.SessionID]domain.SessionParking{}
	}
	if existing, ok := f.parkings[id]; ok && existing.Launch == parking.Launch {
		return false, nil
	}
	f.parkings[id] = parking
	return true, nil
}

func (f *fakeStore) SetSessionParkingWakeFailed(_ context.Context, id domain.SessionID, at time.Time, reason, launch string) error {
	fact := f.parkings[id]
	fact.WakeFailedAt, fact.WakeError, fact.Launch = &at, reason, launch
	f.parkings[id] = fact
	return nil
}

func (f *fakeStore) SetSessionParkingPendingMessages(_ context.Context, id domain.SessionID, messages []string) error {
	fact := f.parkings[id]
	fact.PendingMessages = messages
	f.parkings[id] = fact
	return nil
}

func (f *fakeStore) ClearSessionParking(_ context.Context, id domain.SessionID) error {
	delete(f.parkings, id)
	return nil
}

// readyTerminalAgent is ready for input once its first hook has reported.
type readyTerminalAgent struct{ *recordingAgent }

func (readyTerminalAgent) FirstSignalProvesInputReady() bool { return true }

// commandWorkloadRuntime reports a terminal running a command.
type commandWorkloadRuntime struct{ *fakeRuntime }

func (commandWorkloadRuntime) RunningWorkloadCommands(context.Context, ports.RuntimeHandle, ports.SupervisedProcessRef) (int, error) {
	return 1, nil
}

func newParkingTerminalManager(t *testing.T) (*Manager, *fakeStore, *fakeRuntime, *fakeMessenger) {
	t.Helper()
	st := newFakeStore()
	st.projects["mer"] = domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}
	st.sessions["mer-1"] = domain.SessionRecord{
		ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeTUI,
		Activity:      domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now().Add(-time.Minute)},
		FirstSignalAt: time.Now().Add(-time.Minute),
		Metadata: domain.SessionMetadata{
			WorkspacePath: t.TempDir(), Branch: "ao/mer-1",
			RuntimeHandleID: "tmux-mer-1", RuntimeLaunchID: "launch-old", AgentSessionID: "agent-x",
		},
	}
	rt := &fakeRuntime{aliveByHandle: map[string]bool{"tmux-mer-1": true}, exitedLaunches: map[string]bool{"launch-old": true}}
	msg := &fakeMessenger{}
	m := New(Deps{
		Runtime: idleWorkloadRuntime{rt}, Agents: singleAgent{agent: readyTerminalAgent{&recordingAgent{}}},
		Workspace: &fakeWorkspace{}, Store: st, Messenger: msg, Lifecycle: &fakeLCM{store: st},
		DataDir:     t.TempDir(),
		LookPath:    func(string) (string, error) { return "/bin/true", nil },
		Executable:  func() (string, error) { return "/opt/ao", nil },
		NewLaunchID: func() string { return "launch-new" },
	})
	return m, st, rt, msg
}

func TestParkedTerminalWorkerWakesOnSendWithItsConversation(t *testing.T) {
	m, st, rt, msg := newParkingTerminalManager(t)
	ctx := context.Background()

	rec, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, "waiting on CI")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Activity.State != domain.ActivityExited || rt.destroyed == 0 {
		t.Fatalf("park left the agent running: activity=%s destroyed=%d", rec.Activity.State, rt.destroyed)
	}
	fact, ok := st.parkings["mer-1"]
	if !ok || fact.Reason != domain.ParkReasonManual || fact.Note != "waiting on CI" || fact.Launch != "launch-old" {
		t.Fatalf("parked fact = %+v (found %t)", fact, ok)
	}
	if parked, _ := m.IsParked(ctx, "mer-1"); !parked {
		t.Fatal("session does not read as parked")
	}
	if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, ""); !errors.Is(err, ErrAlreadyParked) {
		t.Fatalf("second park = %v, want ErrAlreadyParked", err)
	}

	if err := m.Send(ctx, "mer-1", "CI failed, please fix it", nil); err != nil {
		t.Fatal(err)
	}
	woke := st.sessions["mer-1"]
	if woke.Metadata.RuntimeLaunchID != "launch-new" || woke.Metadata.AgentSessionID != "agent-x" {
		t.Fatalf("woke on launch %q conversation %q, want a new launch of agent-x", woke.Metadata.RuntimeLaunchID, woke.Metadata.AgentSessionID)
	}
	if len(msg.msgs) != 1 {
		t.Fatalf("delivered %d messages, want 1: %q", len(msg.msgs), msg.msgs)
	}
	for _, want := range []string{"[AO] You were parked at", "reason: manual; note: waiting on CI", "no longer running", "CI failed, please fix it"} {
		if !strings.Contains(msg.msgs[0], want) {
			t.Fatalf("delivered message lacks %q:\n%s", want, msg.msgs[0])
		}
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the parked fact outlived the wake")
	}
	if parked, _ := m.IsParked(ctx, "mer-1"); parked {
		t.Fatal("session still reads as parked after the wake")
	}
}

func TestWakeResumesAParkedWorkerWithoutAMessage(t *testing.T) {
	m, st, _, msg := newParkingTerminalManager(t)
	ctx := context.Background()
	if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, ""); err != nil {
		t.Fatal(err)
	}
	rec, err := m.Wake(ctx, "mer-1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Activity.State == domain.ActivityExited || len(msg.msgs) != 0 {
		t.Fatalf("wake: activity=%s messages=%q, want a running agent and nothing delivered", rec.Activity.State, msg.msgs)
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the parked fact outlived the wake")
	}
	if _, err := m.Wake(ctx, "mer-1"); !errors.Is(err, ErrNotParked) {
		t.Fatalf("wake of a running worker = %v, want ErrNotParked", err)
	}
}

func TestParkRefusesAWorkerThatCannotStopNow(t *testing.T) {
	for name, tc := range map[string]struct {
		change  func(*domain.SessionRecord)
		runtime func(*fakeRuntime) runtimeController
		want    domain.SessionWaitReason
	}{
		"working":  {change: func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityActive }, want: domain.SessionWaitWorking},
		"approval": {change: func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityWaitingInput }, want: domain.SessionWaitApproval},
		"starting": {change: func(r *domain.SessionRecord) { r.ProvisionState = domain.SessionProvisionProvisioning }, want: domain.SessionWaitStarting},
		"resume":   {change: func(r *domain.SessionRecord) { r.Metadata.AgentSessionID = "" }, want: domain.SessionWaitResume},
		"command": {
			runtime: func(rt *fakeRuntime) runtimeController { return commandWorkloadRuntime{rt} },
			want:    domain.SessionWaitCommand,
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, st, rt, _ := newParkingTerminalManager(t)
			rec := st.sessions["mer-1"]
			if tc.change != nil {
				tc.change(&rec)
				st.sessions["mer-1"] = rec
			}
			if tc.runtime != nil {
				m.runtime = tc.runtime(rt)
			}
			_, err := m.Park(context.Background(), "mer-1", domain.ParkReasonManual, "")
			var refused *ParkRefusedError
			if !errors.As(err, &refused) || refused.Reason != tc.want {
				t.Fatalf("park = %v, want a refusal for %s", err, tc.want)
			}
			if rt.destroyed != 0 || st.sessions["mer-1"].Activity.State != rec.Activity.State || len(st.parkings) != 0 {
				t.Fatalf("refused park touched the worker: destroyed=%d activity=%s parkings=%v",
					rt.destroyed, st.sessions["mer-1"].Activity.State, st.parkings)
			}
		})
	}
}

func TestFailedWakeStaysParkedAndKeepsTheMessage(t *testing.T) {
	m, st, rt, msg := newParkingTerminalManager(t)
	ctx := context.Background()
	if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, "check the deploy"); err != nil {
		t.Fatal(err)
	}
	working := m.agents
	m.agents = singleAgent{agent: lostConversationAgent{recordingAgent: &recordingAgent{}}}
	created := rt.created

	if err := m.Send(ctx, "mer-1", "is the deploy green?", nil); !errors.Is(err, ErrWakeFailed) {
		t.Fatalf("send = %v, want ErrWakeFailed", err)
	}
	if rt.created != created || len(msg.msgs) != 0 {
		t.Fatalf("failed wake started a fresh agent (created %d) or delivered %q", rt.created-created, msg.msgs)
	}
	fact := st.parkings["mer-1"]
	if fact.WakeFailedAt == nil || fact.WakeError == "" || len(fact.PendingMessages) != 1 {
		t.Fatalf("parked fact after a failed wake = %+v", fact)
	}
	if parked, _ := m.IsParked(ctx, "mer-1"); !parked {
		t.Fatal("a failed wake must leave the session parked")
	}

	m.agents = working
	if _, err := m.Wake(ctx, "mer-1"); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 1 || !strings.Contains(msg.msgs[0], "[AO] You were parked") ||
		!strings.Contains(msg.msgs[0], "is the deploy green?") {
		t.Fatalf("retry delivered %q, want the kept message after the resume notice", msg.msgs)
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the parked fact outlived the successful retry")
	}
}

// relaunchedLCM changes a session the moment its agent is launched again, to
// play an agent that fails after a successful resume.
type relaunchedLCM struct {
	*fakeLCM
	after func(*domain.SessionRecord)
}

func (l relaunchedLCM) MarkSpawned(ctx context.Context, id domain.SessionID, metadata domain.SessionMetadata) error {
	if err := l.fakeLCM.MarkSpawned(ctx, id, metadata); err != nil {
		return err
	}
	rec := l.store.sessions[id]
	l.after(&rec)
	l.store.sessions[id] = rec
	return nil
}

func TestWakeThatFailsAfterTheResumeStaysParked(t *testing.T) {
	cases := []struct {
		name  string
		after func(*domain.SessionRecord)
		fail  func(*fakeMessenger)
	}{
		{name: "agent exits before its first hook", after: func(rec *domain.SessionRecord) {
			rec.FirstSignalAt = time.Time{}
			rec.Activity.State = domain.ActivityExited
		}},
		{name: "agent never reports ready", after: func(rec *domain.SessionRecord) {
			rec.FirstSignalAt = time.Time{}
		}},
		{name: "delivery fails", after: func(*domain.SessionRecord) {}, fail: func(msg *fakeMessenger) {
			msg.err = errors.New("pane write failed")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limit := parkWakeReadyLimit
			parkWakeReadyLimit = 300 * time.Millisecond
			t.Cleanup(func() { parkWakeReadyLimit = limit })
			m, st, _, msg := newParkingTerminalManager(t)
			ctx := context.Background()
			if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, ""); err != nil {
				t.Fatal(err)
			}
			kept := st.parkings["mer-1"]
			kept.PendingMessages = []string{"kept from before"}
			st.parkings["mer-1"] = kept
			m.lcm = relaunchedLCM{fakeLCM: &fakeLCM{store: st}, after: tc.after}
			if tc.fail != nil {
				tc.fail(msg)
			}

			if err := m.Send(ctx, "mer-1", "new message", nil); !errors.Is(err, ErrWakeFailed) {
				t.Fatalf("send = %v, want ErrWakeFailed", err)
			}
			fact, ok := st.parkings["mer-1"]
			if !ok || fact.WakeFailedAt == nil || fact.WakeError == "" {
				t.Fatalf("parked fact after a failed wake = %+v (found %t)", fact, ok)
			}
			if got := strings.Join(fact.PendingMessages, "|"); got != "kept from before|new message" {
				t.Fatalf("kept messages = %q, want the earlier one and the new one", got)
			}
			if parked, _ := m.IsParked(ctx, "mer-1"); !parked {
				t.Fatal("a wake that failed after the resume must leave the session parked")
			}
		})
	}
}

func TestWakeCountsAWrittenMessageAsDelivered(t *testing.T) {
	t.Run("submission not confirmed", func(t *testing.T) {
		m, st, _, msg := newParkingTerminalManager(t)
		ctx := context.Background()
		if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, ""); err != nil {
			t.Fatal(err)
		}
		kept := st.parkings["mer-1"]
		kept.PendingMessages = []string{"kept from before"}
		st.parkings["mer-1"] = kept
		msg.err = ErrDeliveryUnconfirmed

		if err := m.Send(ctx, "mer-1", "new message", nil); !errors.Is(err, ErrDeliveryUnconfirmed) || errors.Is(err, ErrWakeFailed) {
			t.Fatalf("send = %v, want the unconfirmed delivery reported, not a failed wake", err)
		}
		if len(msg.msgs) != 2 {
			t.Fatalf("delivered %q, want the kept message and the new one", msg.msgs)
		}
		if fact, still := st.parkings["mer-1"]; still {
			t.Fatalf("parked fact %+v kept messages already written to the agent", fact)
		}
	})
	t.Run("request cancelled after the write", func(t *testing.T) {
		m, st, _, msg := newParkingTerminalManager(t)
		if _, err := m.Park(context.Background(), "mer-1", domain.ParkReasonManual, ""); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		msg.onSend = func(domain.SessionID, string) { cancel() }

		if err := m.Send(ctx, "mer-1", "new message", nil); err != nil {
			t.Fatalf("send = %v, want the written message delivered", err)
		}
		if len(msg.msgs) != 1 {
			t.Fatalf("delivered %q, want the one message", msg.msgs)
		}
		if fact, still := st.parkings["mer-1"]; still {
			t.Fatalf("parked fact %+v outlived a delivered wake", fact)
		}
	})
}

func TestSendToAnExitedAgentThatIsNotParkedStillFails(t *testing.T) {
	m, st, _, msg := newParkingTerminalManager(t)
	rec := st.sessions["mer-1"]
	rec.Activity.State = domain.ActivityExited
	st.sessions["mer-1"] = rec
	// A fact from an earlier launch no longer applies.
	st.parkings = map[domain.SessionID]domain.SessionParking{"mer-1": {Reason: domain.ParkReasonManual, Launch: "launch-older"}}

	if err := m.Send(context.Background(), "mer-1", "hello", nil); !errors.Is(err, ErrAgentExited) {
		t.Fatalf("send = %v, want ErrAgentExited", err)
	}
	if len(msg.msgs) != 0 {
		t.Fatalf("delivered %q to an exited agent", msg.msgs)
	}
}

// parkingChatLauncher stops a Chat provider the way the hibernation stop does.
type parkingChatLauncher struct {
	*recordingLauncher
	store *fakeStore
}

func (l *parkingChatLauncher) HibernateChatForUpdate(_ context.Context, id domain.SessionID) (bool, error) {
	rec := l.store.sessions[id]
	at := time.Now().UTC()
	rec.HibernatedAt = &at
	l.store.sessions[id] = rec
	l.live = false
	return true, nil
}

func TestParkAndWakeAChatWorker(t *testing.T) {
	launcher := &recordingLauncher{live: true}
	m, st, _ := newChatManager(t, nil)
	chat := &parkingChatLauncher{recordingLauncher: launcher, store: st}
	m.chat = chat
	seedChatResumeSession(st, domain.ActivityIdle)
	rec := st.sessions["mer-1"]
	rec.Metadata.ControllerGeneration = "gen-1"
	st.sessions["mer-1"] = rec
	ctx := context.Background()

	if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, ""); err != nil {
		t.Fatal(err)
	}
	if fact := st.parkings["mer-1"]; fact.Launch != "gen-1" || st.sessions["mer-1"].HibernatedAt == nil {
		t.Fatalf("chat park: fact=%+v hibernated=%v", fact, st.sessions["mer-1"].HibernatedAt)
	}
	if parked, _ := m.IsParked(ctx, "mer-1"); !parked {
		t.Fatal("parked chat does not read as parked")
	}
	if _, err := m.Wake(ctx, "mer-1"); err != nil {
		t.Fatal(err)
	}
	if len(launcher.started) != 1 || launcher.started[0].ProviderConversationID != "thread-existing" {
		t.Fatalf("wake started %+v, want one start on thread-existing", launcher.started)
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the parked fact outlived the wake")
	}
}

// reportingStore adds a session's reports to the fake store.
type reportingStore struct {
	*fakeStore
	reports   map[domain.SessionID][]domain.ReportRecord
	delegated map[domain.SessionID]time.Duration
}

func (s *reportingStore) ListDelegatedSessions(context.Context) (map[domain.SessionID]time.Duration, error) {
	return s.delegated, nil
}

func (s *reportingStore) RecordSessionInteraction(_ context.Context, id domain.SessionID, _ string, at time.Time) error {
	rec := s.sessions[id]
	rec.Metadata.LatestInteractionAt = at
	s.sessions[id] = rec
	return nil
}

func (s *reportingStore) ListReportsBySession(_ context.Context, id domain.SessionID) ([]domain.ReportRecord, error) {
	return s.reports[id], nil
}

// viewedChatLauncher reports whether a Chat is on screen.
type viewedChatLauncher struct {
	*parkingChatLauncher
	viewed bool
}

func (l *viewedChatLauncher) HasChatView(domain.SessionID) bool { return l.viewed }

var autoParkPolicy = AutoParkPolicy{Enabled: true, Idle: 15 * time.Minute}

// newAutoParkManager is a terminal worker that went quiet at quietAt, on a
// clock the test moves.
func newAutoParkManager(t *testing.T) (*Manager, *reportingStore, *time.Time, *viewerGate) {
	t.Helper()
	m, st, _, _ := newParkingTerminalManager(t)
	rs := &reportingStore{fakeStore: st, reports: map[domain.SessionID][]domain.ReportRecord{}}
	m.store = rs
	quietAt := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	rec := st.sessions["mer-1"]
	rec.Activity.LastActivityAt = quietAt
	st.sessions["mer-1"] = rec
	now := quietAt
	m.clock = func() time.Time { return now }
	gate := &viewerGate{}
	m.SetTerminalInputGate(gate)
	return m, rs, &now, gate
}

func TestAutoParkParksAWorkerIdleForTheIdlePeriod(t *testing.T) {
	m, st, now, _ := newAutoParkManager(t)
	ctx := context.Background()

	*now = now.Add(14 * time.Minute)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if _, parked := st.parkings["mer-1"]; parked {
		t.Fatal("parked a worker idle for less than the idle period")
	}
	*now = now.Add(time.Minute)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if fact, parked := st.parkings["mer-1"]; !parked || fact.Reason != domain.ParkReasonIdle {
		t.Fatalf("parked fact = %+v (found %t), want reason idle", fact, parked)
	}
}

func TestDelegatedAutoParkUsesTheControllerIdlePeriod(t *testing.T) {
	m, st, now, _ := newAutoParkManager(t)
	ctx := context.Background()
	project := st.projects["mer"]
	project.Config.AutoPark.Disabled = true
	st.projects["mer"] = project
	st.delegated = map[domain.SessionID]time.Duration{"mer-1": 20 * time.Minute}

	*now = now.Add(19 * time.Minute)
	if err := m.AutoParkWorkers(ctx, AutoParkPolicy{Enabled: true, Idle: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, parked := st.parkings["mer-1"]; parked {
		t.Fatal("the host's shorter idle period parked the delegated worker")
	}
	*now = now.Add(time.Minute)
	if err := m.AutoParkWorkers(ctx, AutoParkPolicy{}); err != nil {
		t.Fatal(err)
	}
	if fact := st.parkings["mer-1"]; fact.Reason != domain.ParkReasonIdle {
		t.Fatalf("delegated worker with host auto-park disabled: got %+v", fact)
	}
}

func TestAutoParkParksAWorkerThatReportedDoneAfterTheGrace(t *testing.T) {
	m, st, now, _ := newAutoParkManager(t)
	ctx := context.Background()
	quietAt := *now
	st.reports["mer-1"] = []domain.ReportRecord{
		{State: domain.ReportCheckpoint, CreatedAt: quietAt.Add(-time.Hour)},
		{State: domain.ReportDone, CreatedAt: quietAt},
		{Message: "a note after done", CreatedAt: quietAt},
	}

	*now = quietAt.Add(AutoParkDoneGrace - time.Second)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if _, parked := st.parkings["mer-1"]; parked {
		t.Fatal("parked a finished worker inside the grace period")
	}
	*now = quietAt.Add(AutoParkDoneGrace)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if fact, parked := st.parkings["mer-1"]; !parked || fact.Reason != domain.ParkReasonDone {
		t.Fatalf("parked fact = %+v (found %t), want reason done", fact, parked)
	}
}

func TestAutoParkTreatsAWorkerDirectedAfterDoneAsIdle(t *testing.T) {
	m, st, now, _ := newAutoParkManager(t)
	quietAt := *now
	st.reports["mer-1"] = []domain.ReportRecord{{State: domain.ReportDone, CreatedAt: quietAt.Add(-time.Minute)}}
	rec := st.sessions["mer-1"]
	rec.Metadata.LatestInteractionAt = quietAt.Add(-30 * time.Second)
	st.sessions["mer-1"] = rec

	*now = quietAt.Add(AutoParkDoneGrace)
	if err := m.AutoParkWorkers(context.Background(), autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if _, parked := st.parkings["mer-1"]; parked {
		t.Fatal("parked a worker given new work after it reported done before the idle period")
	}
}

// autoParkSkipCase is a worker automatic parking must leave running.
type autoParkSkipCase struct {
	name  string
	setup func(m *Manager, st *reportingStore, gate *viewerGate)
	idle  AutoParkPolicy
}

// workersParkingLeavesRunning are the workers no automatic parking, idle or
// pressure, may park, whatever its timing.
func workersParkingLeavesRunning() []autoParkSkipCase {
	return []autoParkSkipCase{
		{name: "terminal on screen", setup: func(_ *Manager, _ *reportingStore, gate *viewerGate) {
			gate.onScreen = true
		}},
		{name: "no way to tell who watches", setup: func(m *Manager, _ *reportingStore, _ *viewerGate) {
			m.SetTerminalInputGate(nil)
		}},
		{name: "running a command", setup: func(m *Manager, _ *reportingStore, _ *viewerGate) {
			m.runtime = commandWorkloadRuntime{&fakeRuntime{aliveByHandle: map[string]bool{"tmux-mer-1": true}}}
		}},
		{name: "taking a turn", setup: func(_ *Manager, st *reportingStore, _ *viewerGate) {
			setActivity(st, domain.ActivityActive)
		}},
		{name: "waiting for approval", setup: func(_ *Manager, st *reportingStore, _ *viewerGate) {
			setActivity(st, domain.ActivityBlocked)
		}},
		{name: "waiting for input", setup: func(_ *Manager, st *reportingStore, _ *viewerGate) {
			setActivity(st, domain.ActivityWaitingInput)
		}},
		{name: "pinned", setup: func(_ *Manager, st *reportingStore, _ *viewerGate) {
			rec := st.sessions["mer-1"]
			rec.IsPinned = true
			st.sessions["mer-1"] = rec
		}},
		{name: "orchestrator", setup: func(_ *Manager, st *reportingStore, _ *viewerGate) {
			rec := st.sessions["mer-1"]
			rec.Kind = domain.KindOrchestrator
			st.sessions["mer-1"] = rec
		}},
		{name: "bot", setup: func(_ *Manager, st *reportingStore, _ *viewerGate) {
			rec := st.sessions["mer-1"]
			rec.ProjectID, rec.BotID = "", "bot-1"
			st.sessions["mer-1"] = rec
		}},
		{name: "placed here by another AO daemon", setup: func(_ *Manager, st *reportingStore, _ *viewerGate) {
			st.delegated = map[domain.SessionID]time.Duration{"mer-1": 0}
		}},
		{name: "project turns it off", setup: func(_ *Manager, st *reportingStore, _ *viewerGate) {
			project := st.projects["mer"]
			project.Config.AutoPark.Disabled = true
			st.projects["mer"] = project
		}},
	}
}

func TestAutoParkSkipsWorkersItMustLeaveRunning(t *testing.T) {
	for _, tc := range append(workersParkingLeavesRunning(), []autoParkSkipCase{
		{name: "turned off", idle: AutoParkPolicy{Idle: 15 * time.Minute}},
		{name: "project idle period not reached", setup: func(_ *Manager, st *reportingStore, _ *viewerGate) {
			project := st.projects["mer"]
			project.Config.AutoPark.IdleMinutes = 60
			st.projects["mer"] = project
		}},
	}...) {
		t.Run(tc.name, func(t *testing.T) {
			m, st, now, gate := newAutoParkManager(t)
			if tc.setup != nil {
				tc.setup(m, st, gate)
			}
			policy := autoParkPolicy
			if tc.idle.Idle != 0 {
				policy = tc.idle
			}
			*now = now.Add(30 * time.Minute)
			if err := m.AutoParkWorkers(context.Background(), policy); err != nil {
				t.Fatal(err)
			}
			if fact, parked := st.parkings["mer-1"]; parked {
				t.Fatalf("parked %+v", fact)
			}
			if st.sessions["mer-1"].Activity.State == domain.ActivityExited {
				t.Fatal("stopped the agent")
			}
		})
	}
}

func TestAutoParkLeavesARefusedWorkerAloneUntilTheRetry(t *testing.T) {
	m, st, now, _ := newAutoParkManager(t)
	ctx := context.Background()
	rt := m.runtime
	m.runtime = commandWorkloadRuntime{&fakeRuntime{aliveByHandle: map[string]bool{"tmux-mer-1": true}}}
	*now = now.Add(30 * time.Minute)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	m.runtime = rt
	*now = now.Add(autoParkRetry - time.Second)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if _, parked := st.parkings["mer-1"]; parked {
		t.Fatal("retried a refused worker before the retry interval")
	}
	*now = now.Add(time.Second)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if _, parked := st.parkings["mer-1"]; !parked {
		t.Fatal("did not retry the worker once its command ended")
	}
}

func TestAutoParkedWorkerWakesOnSendLikeAManualOne(t *testing.T) {
	m, st, now, _ := newAutoParkManager(t)
	ctx := context.Background()
	*now = now.Add(15 * time.Minute)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if err := m.Send(ctx, "mer-1", "new task", nil); err != nil {
		t.Fatal(err)
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the parked fact outlived the wake")
	}
	if st.sessions["mer-1"].Metadata.RuntimeLaunchID != "launch-new" {
		t.Fatal("send did not resume the automatically parked worker")
	}
}

func TestAutoParkChatWorkerRespectsAnOpenView(t *testing.T) {
	launcher := &recordingLauncher{live: true}
	m, st, _ := newChatManager(t, nil)
	chat := &viewedChatLauncher{parkingChatLauncher: &parkingChatLauncher{recordingLauncher: launcher, store: st}, viewed: true}
	m.chat = chat
	seedChatResumeSession(st, domain.ActivityIdle)
	rec := st.sessions["mer-1"]
	rec.Metadata.ControllerGeneration = "gen-1"
	quietAt := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	rec.Activity.LastActivityAt = quietAt
	st.sessions["mer-1"] = rec
	m.clock = func() time.Time { return quietAt.Add(time.Hour) }
	ctx := context.Background()

	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if _, parked := st.parkings["mer-1"]; parked {
		t.Fatal("parked a Chat worker someone has open")
	}
	chat.viewed = false
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if fact, parked := st.parkings["mer-1"]; !parked || fact.Reason != domain.ParkReasonIdle {
		t.Fatalf("parked fact = %+v (found %t), want reason idle", fact, parked)
	}
}

func setActivity(st *reportingStore, state domain.ActivityState) {
	rec := st.sessions["mer-1"]
	rec.Activity.State = state
	st.sessions["mer-1"] = rec
}

func TestAutoParkGivesAWokenFinishedWorkerTheIdlePeriod(t *testing.T) {
	m, st, now, _ := newAutoParkManager(t)
	ctx := context.Background()
	quietAt := *now
	st.reports["mer-1"] = []domain.ReportRecord{{State: domain.ReportDone, CreatedAt: quietAt}}
	*now = quietAt.Add(AutoParkDoneGrace)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if fact := st.parkings["mer-1"]; fact.Reason != domain.ParkReasonDone {
		t.Fatalf("parked fact = %+v, want reason done", fact)
	}

	woken := now.Add(time.Minute)
	*now = woken
	if _, err := m.Wake(ctx, "mer-1"); err != nil {
		t.Fatal(err)
	}
	rec := st.sessions["mer-1"]
	rec.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: woken}
	st.sessions["mer-1"] = rec

	*now = woken.Add(AutoParkDoneGrace)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if fact, parked := st.parkings["mer-1"]; parked {
		t.Fatalf("parked a woken finished worker again after the done grace: %+v", fact)
	}
	*now = woken.Add(autoParkPolicy.Idle)
	if err := m.AutoParkWorkers(ctx, autoParkPolicy); err != nil {
		t.Fatal(err)
	}
	if fact, parked := st.parkings["mer-1"]; !parked || fact.Reason != domain.ParkReasonIdle {
		t.Fatalf("parked fact = %+v (found %t), want reason idle after the idle period", fact, parked)
	}
}
