package sessionmanager

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionguard"
)

// lifecycleGuard is the guard lifecycle nudges go through, wired as the
// daemon wires it: its writes reach Session Manager, which wakes parked
// workers.
func lifecycleGuard(m *Manager, st sessionguard.SessionReader) *sessionguard.Guard {
	g := sessionguard.New(st, managerMessenger{m}, nil)
	g.SetParkedWaker(m)
	return g
}

// noticeThen reports whether got carries the resume notice and then msg.
func noticeThen(got, msg string) bool {
	notice := strings.Index(got, "[AO] You were parked at")
	return notice >= 0 && strings.Index(got, msg) > notice
}

var lifecycleNudges = []struct {
	name  string
	msg   string
	nudge func(*sessionguard.Guard, context.Context, domain.SessionID, string) (sessionguard.Outcome, error)
}{
	{"ci failure", "CI is failing on your PR", (*sessionguard.Guard).Nudge},
	{"review comments", "Review comments on your PR: fix this", (*sessionguard.Guard).Nudge},
	{"review done", "AO review done: changes requested", (*sessionguard.Guard).Nudge},
	{"merge conflict", "There are merge conflicts on your PR", func(g *sessionguard.Guard, ctx context.Context, id domain.SessionID, msg string) (sessionguard.Outcome, error) {
		return g.NudgeUrgent(ctx, id, msg, nil)
	}},
}

func TestLifecycleNudgeWakesAParkedTerminalWorker(t *testing.T) {
	for _, tc := range lifecycleNudges {
		t.Run(tc.name, func(t *testing.T) {
			m, st, _, msg := newParkingTerminalManager(t)
			ctx := context.Background()
			if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, "waiting on CI"); err != nil {
				t.Fatal(err)
			}
			outcome, err := tc.nudge(lifecycleGuard(m, st), ctx, "mer-1", tc.msg)
			if err != nil || outcome != sessionguard.Sent {
				t.Fatalf("nudge = %s, %v; want sent", outcome, err)
			}
			woke := st.sessions["mer-1"]
			if woke.Metadata.RuntimeLaunchID != "launch-new" || woke.Metadata.AgentSessionID != "agent-x" {
				t.Fatalf("woke on launch %q conversation %q, want a new launch of agent-x", woke.Metadata.RuntimeLaunchID, woke.Metadata.AgentSessionID)
			}
			if len(msg.msgs) != 1 || !noticeThen(msg.msgs[0], tc.msg) {
				t.Fatalf("delivered %q, want the nudge once after the resume notice", msg.msgs)
			}
			if _, still := st.parkings["mer-1"]; still {
				t.Fatal("the parked fact outlived the wake")
			}
		})
	}
}

// A nudge whose wake fails is retried by lifecycle on its next observation,
// so the session keeps only what `ao session send` left: the retry delivers
// the nudge once, not twice.
func TestLifecycleNudgeFailedWakeMarksTheSessionAndKeepsNothing(t *testing.T) {
	m, st, rt, msg := newParkingTerminalManager(t)
	ctx := context.Background()
	if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, ""); err != nil {
		t.Fatal(err)
	}
	working := m.agents
	m.agents = singleAgent{agent: lostConversationAgent{recordingAgent: &recordingAgent{}}}
	created := rt.created
	guard := lifecycleGuard(m, st)

	outcome, err := guard.Nudge(ctx, "mer-1", "CI is failing on your PR")
	if outcome != sessionguard.SuppressedWakeFailed || !errors.Is(err, ErrWakeFailed) {
		t.Fatalf("nudge = %s, %v; want suppressed_wake_failed with ErrWakeFailed", outcome, err)
	}
	if rt.created != created || len(msg.msgs) != 0 {
		t.Fatalf("failed wake started a fresh agent (created %d) or delivered %q", rt.created-created, msg.msgs)
	}
	fact := st.parkings["mer-1"]
	if fact.WakeFailedAt == nil || fact.WakeError == "" || len(fact.PendingMessages) != 0 {
		t.Fatalf("parked fact after a failed nudge wake = %+v, want a wake failure and no kept message", fact)
	}

	m.agents = working
	if outcome, err := guard.Nudge(ctx, "mer-1", "CI is failing on your PR"); err != nil || outcome != sessionguard.Sent {
		t.Fatalf("retry = %s, %v; want sent", outcome, err)
	}
	if len(msg.msgs) != 1 || !noticeThen(msg.msgs[0], "CI is failing on your PR") {
		t.Fatalf("retry delivered %q, want the nudge once", msg.msgs)
	}
	if _, still := st.parkings["mer-1"]; still {
		t.Fatal("the parked fact outlived the successful retry")
	}
}

// A failed wake keeps a message `ao session send` left; the nudge that wakes
// the worker next delivers both, in order, and the notice only once.
func TestLifecycleNudgeDeliversMessagesKeptFromAFailedSend(t *testing.T) {
	m, st, _, msg := newParkingTerminalManager(t)
	ctx := context.Background()
	if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, ""); err != nil {
		t.Fatal(err)
	}
	working := m.agents
	m.agents = singleAgent{agent: lostConversationAgent{recordingAgent: &recordingAgent{}}}
	if err := m.Send(ctx, "mer-1", "is the deploy green?", nil); !errors.Is(err, ErrWakeFailed) {
		t.Fatalf("send = %v, want ErrWakeFailed", err)
	}
	m.agents = working
	if outcome, err := lifecycleGuard(m, st).Nudge(ctx, "mer-1", "CI is failing on your PR"); err != nil || outcome != sessionguard.Sent {
		t.Fatalf("nudge = %s, %v; want sent", outcome, err)
	}
	if len(msg.msgs) != 2 || !noticeThen(msg.msgs[0], "is the deploy green?") || strings.Contains(msg.msgs[0], "CI is failing") ||
		!strings.Contains(msg.msgs[1], "CI is failing on your PR") || strings.Contains(msg.msgs[1], "[AO] You were parked") {
		t.Fatalf("delivered %q, want the kept message with the notice, then the nudge", msg.msgs)
	}
}

// An agent exited on purpose or after a crash is not parked: a nudge is
// suppressed as before and nothing resumes it.
func TestLifecycleNudgeLeavesAnExitedWorkerThatIsNotParked(t *testing.T) {
	m, st, rt, msg := newParkingTerminalManager(t)
	rec := st.sessions["mer-1"]
	rec.Activity.State = domain.ActivityExited
	st.sessions["mer-1"] = rec
	created := rt.created
	outcome, err := lifecycleGuard(m, st).Nudge(context.Background(), "mer-1", "CI is failing on your PR")
	if err != nil || outcome != sessionguard.SuppressedExited {
		t.Fatalf("nudge = %s, %v; want suppressed_exited", outcome, err)
	}
	if rt.created != created || len(msg.msgs) != 0 {
		t.Fatalf("exited worker was resumed (created %d) or written to: %q", rt.created-created, msg.msgs)
	}
}

func TestLifecycleNudgeWakesAParkedChatWorker(t *testing.T) {
	for _, tc := range lifecycleNudges {
		t.Run(tc.name, func(t *testing.T) {
			launcher := &recordingLauncher{live: true}
			m, st, _ := newChatManager(t, nil)
			m.chat = &parkingChatLauncher{recordingLauncher: launcher, store: st}
			seedChatResumeSession(st, domain.ActivityIdle)
			rec := st.sessions["mer-1"]
			rec.Metadata.ControllerGeneration = "gen-1"
			st.sessions["mer-1"] = rec
			ctx := context.Background()
			if _, err := m.Park(ctx, "mer-1", domain.ParkReasonManual, "waiting on review"); err != nil {
				t.Fatal(err)
			}

			// Chat relays carry a client message id so lifecycle can settle them.
			sendCtx := ports.WithClientMessageID(ctx, "review-feedback:abc:0")
			outcome, err := tc.nudge(lifecycleGuard(m, st), sendCtx, "mer-1", tc.msg)
			if err != nil || outcome != sessionguard.Sent {
				t.Fatalf("nudge = %s, %v; want sent", outcome, err)
			}
			if len(launcher.started) != 1 || launcher.started[0].ProviderConversationID != "thread-existing" {
				t.Fatalf("wake started %+v, want one start on thread-existing", launcher.started)
			}
			if len(launcher.relayed) != 1 || !noticeThen(launcher.relayed[0], tc.msg) || launcher.relayIDs[0] != "review-feedback:abc:0" {
				t.Fatalf("relayed %q with ids %q, want the nudge once after the resume notice", launcher.relayed, launcher.relayIDs)
			}
			if _, still := st.parkings["mer-1"]; still {
				t.Fatal("the parked fact outlived the wake")
			}
		})
	}
}

// A nudge wake runs on its own budget: a poll whose deadline has passed must
// not cut the resume short and mark the worker as failing to wake.
func TestLifecycleNudgeWakeOutlivesItsCallersDeadline(t *testing.T) {
	m, st, _, msg := newParkingTerminalManager(t)
	if _, err := m.Park(context.Background(), "mer-1", domain.ParkReasonManual, ""); err != nil {
		t.Fatal(err)
	}
	pollCtx, cancel := context.WithCancel(ports.WithClientMessageID(context.Background(), "ci:abc"))
	cancel()
	woken, err := m.WakeParkedForNudge(pollCtx, "mer-1", "CI is failing on your PR")
	if !woken || err != nil {
		t.Fatalf("wake = %t, %v; want a wake that ignores its caller's deadline", woken, err)
	}
	if fact, still := st.parkings["mer-1"]; still {
		t.Fatalf("the worker stayed parked: %+v", fact)
	}
	if len(msg.msgs) != 1 || !noticeThen(msg.msgs[0], "CI is failing on your PR") {
		t.Fatalf("delivered %q, want the nudge after the resume notice", msg.msgs)
	}
}
