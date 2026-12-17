package sessionmanager

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/pi"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestSendPiRequiresPromptSubmission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		human     bool
		submitted bool
		unrelated bool
		slash     bool
		starting  bool
		active    bool
		merged    bool
		late      bool
		message   string
		paneText  string
	}{
		{name: "coordination accepted", submitted: true},
		{name: "coordination not accepted"},
		{name: "idle during compaction, accepted after the deadline", late: true},
		{name: "unrelated activity", unrelated: true},
		{name: "human accepted despite a lagging hook clock", human: true, submitted: true},
		{name: "human accepted by appending to an open turn", human: true, submitted: true, merged: true},
		{name: "old identical human turn does not count", human: true},
		{name: "native slash command does not require a turn", human: true, slash: true, message: "/settings"},
		{name: "native shell command does not require a turn", human: true, slash: true, message: "!!pwd"},
		{name: "startup input is refused", starting: true},
		{name: "active Pi accepts queued input without a new turn hook", active: true},
		{
			name: "human accepted after editor normalization", human: true, submitted: true,
			message: "reply with\r\n\tACK\rplease", paneText: "reply with\n    ACK\nplease",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := sqlitetest.MustOpen(t)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
			rec, err := st.CreateSession(ctx, domain.SessionRecord{
				Kind: domain.KindWorker, Harness: domain.HarnessPi, Mode: domain.SessionModeTUI,
				CreatedAt: at, UpdatedAt: at, Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
				Metadata: domain.SessionMetadata{RuntimeHandleID: "h1", RuntimeLaunchID: "pi-launch"},
			})
			if err != nil {
				t.Fatal(err)
			}
			lcm := lifecycle.New(st, nil)
			apply := func(sig ports.ActivitySignal) {
				t.Helper()
				sig.Valid, sig.LaunchID = true, "pi-launch"
				if err := lcm.ApplyActivitySignal(ctx, rec.ID, sig); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.starting {
				apply(ports.ActivitySignal{Event: "session-start", State: domain.ActivityIdle, Timestamp: at})
			}
			if tc.active {
				apply(ports.ActivitySignal{Event: "user-prompt-submit", State: domain.ActivityActive, Timestamp: at.Add(time.Second)})
			}
			message := cmp.Or(tc.message, "reply with ACK")
			if tc.merged {
				if err := st.RecordTerminalTurnRequest(ctx, domain.TerminalTurn{SessionID: rec.ID, Harness: domain.HarnessPi, UserRequest: "previous prompt", RequestedAt: at}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.human && !tc.submitted && !tc.slash {
				apply(ports.ActivitySignal{Event: "user-prompt-submit", State: domain.ActivityActive, Timestamp: at.Add(time.Second), TurnUserRequest: message})
				apply(ports.ActivitySignal{Event: "stop", State: domain.ActivityIdle, Timestamp: at.Add(2 * time.Second)})
			}
			msg := &fakeMessenger{onSend: func(_ domain.SessionID, text string) {
				if !tc.submitted && !tc.unrelated {
					return
				}
				now := at.Add(3 * time.Second)
				sig := ports.ActivitySignal{Event: "user-prompt-submit", State: domain.ActivityActive, Timestamp: now}
				if tc.human {
					if tc.paneText != "" && text != tc.paneText {
						t.Fatalf("pane input = %q, want %q", text, tc.paneText)
					}
					sig.TurnUserRequest = text
				} else {
					delivered, ok := domain.CoordinationDeliveryID(text)
					if !ok {
						t.Fatalf("pi send has no delivery ID: %q", text)
					}
					if tc.unrelated {
						delivered = "another-send"
					}
					sig.ConversationCheckpointOrigin = domain.ConversationCheckpointOriginCoordination
					sig.CoordinationID = delivered
				}
				apply(sig)
				if !tc.unrelated {
					apply(ports.ActivitySignal{Event: "stop", State: domain.ActivityIdle, Timestamp: now.Add(time.Millisecond)})
				}
			}}
			m := New(Deps{Store: st, Lifecycle: lcm, Agents: singleAgent{agent: pi.New()}, Runtime: &fakeRuntime{}, Workspace: &fakeWorkspace{}, Messenger: msg, Logger: slog.New(slog.DiscardHandler)})
			m.sendConfirm = sendConfirmConfig{pollInterval: time.Millisecond, attemptDeadline: 20 * time.Millisecond, maxAttempts: 1}
			pending := false
			err = m.SendWithOptions(ctx, rec.ID, message, nil, ports.MessageDeliveryOptions{
				AuthoredByUser: tc.human, SubmissionPending: &pending,
			})
			if tc.starting {
				if !errors.Is(err, ErrStartupPending) || len(msg.msgs) != 0 {
					t.Fatalf("starting Pi send: %d writes, error = %v; want no writes and ErrStartupPending", len(msg.msgs), err)
				}
				return
			}
			wantPending := !tc.submitted && !tc.slash && !tc.active
			if err != nil || pending != wantPending {
				t.Fatalf("send error = %v, pending = %v, want success with pending = %v", err, pending, wantPending)
			}
			if len(msg.msgs) != 1 {
				t.Fatalf("pane writes = %d, want 1", len(msg.msgs))
			}
			if tc.human && !tc.submitted && !tc.slash {
				current, _, err := st.GetSession(ctx, rec.ID)
				if err != nil || !current.Metadata.LatestUserPromptAt.Equal(at.Add(time.Second).Truncate(time.Microsecond)) {
					t.Fatalf("unconfirmed prompt recorded as latest: %v, %v", current.Metadata.LatestUserPromptAt, err)
				}
			}
			if tc.merged {
				turns, err := st.ListTerminalTurns(ctx, rec.ID)
				if err != nil || len(turns) != 1 || turns[0].UserRequest != "previous prompt\n\n"+message {
					t.Fatalf("merged turn = %+v, %v", turns, err)
				}
			}
			if tc.late {
				id, ok := domain.CoordinationDeliveryID(msg.msgs[0])
				if !ok {
					t.Fatal("missing delivery ID")
				}
				apply(ports.ActivitySignal{
					Event: "user-prompt-submit", State: domain.ActivityActive, Timestamp: at.Add(4 * time.Second),
					ConversationCheckpointOrigin: domain.ConversationCheckpointOriginCoordination, CoordinationID: id,
				})
				if accepted, err := st.SemanticDeliveryAccepted(ctx, rec.ID, "pi-launch", id); err != nil || !accepted || len(msg.msgs) != 1 {
					t.Fatalf("late receipt = %v, %v; pane writes = %d", accepted, err, len(msg.msgs))
				}
			}
		})
	}
}

func TestPendingPiWriteDoesNotReplayTransitionOrFailAutomationSend(t *testing.T) {
	ctx := t.Context()
	at := time.Now().UTC()
	st := sqlitetest.MustOpen(t)
	rec, err := st.CreateSession(ctx, domain.SessionRecord{
		Kind: domain.KindWorker, Harness: domain.HarnessPi, Mode: domain.SessionModeTUI,
		CreatedAt: at, UpdatedAt: at, FirstSignalAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
		Metadata: domain.SessionMetadata{RuntimeHandleID: "pi-handle", RuntimeLaunchID: "pi-launch"},
	})
	if err != nil {
		t.Fatal(err)
	}
	transition, created, err := st.CreateSessionInterfaceTransition(ctx, domain.SessionInterfaceTransition{
		ID: "pi-transition", SessionID: rec.ID, SourceMode: domain.SessionModeChat, TargetMode: domain.SessionModeTUI,
		CreatedAt: at, UpdatedAt: at, Policy: domain.SessionInterfaceTransitionDrain, HistoryPolicy: domain.SessionInterfaceTransitionHistoryStrict,
		Phase: domain.SessionInterfaceTransitionCompleted,
	})
	if err != nil || !created {
		t.Fatalf("create transition: %v, created = %v", err, created)
	}
	if err := st.EnqueueSessionInterfaceTransitionMessage(ctx, transition.ID, "outbox-1", "queued during handoff", at, ports.MessageDeliveryOptions{}); err != nil {
		t.Fatal(err)
	}
	msg := &fakeMessenger{}
	m := New(Deps{Store: st, Lifecycle: lifecycle.New(st, nil), Agents: singleAgent{agent: pi.New()}, Runtime: &fakeRuntime{}, Workspace: &fakeWorkspace{}, Messenger: msg, Logger: slog.New(slog.DiscardHandler)})
	m.sendConfirm = sendConfirmConfig{pollInterval: time.Millisecond, attemptDeadline: 20 * time.Millisecond, maxAttempts: 1}
	for range 2 {
		if err := m.deliverTransitionMessages(ctx, transition); err != nil {
			t.Fatalf("drain transition: %v", err)
		}
	}
	if len(msg.msgs) != 1 {
		t.Fatalf("draining twice wrote %d prompts, want 1", len(msg.msgs))
	}
	if err := m.SendWithClientMessageID(ctx, rec.ID, "reused automation worker", "automation-run-1"); err != nil {
		t.Fatalf("automation send failed after pane write: %v", err)
	}
	if len(msg.msgs) != 2 {
		t.Fatalf("pane writes = %d, want one transition and one automation prompt", len(msg.msgs))
	}
}

// TestSend_CoordinationAcceptanceMarker_RealStore is the real-data counterpart
// to TestSend_ConfirmAcceptsCoordinationAcceptanceMarker. Instead of hand-setting
// the checkpoint fields on a fake store, it drives the ACTUAL lifecycle hook
// emission against a real sqlite store, so the test proves the production write
// path yields exactly the fields semanticMessageAccepted reads.
//
// Scenario (the one the reviewer asked for): an ao send (coordination) delivery
// is accepted and its turn finishes between activity polls. The harness emits a
// coordination UserPromptSubmit (advancing the session to active, recording the
// coordination checkpoint keyed to this delivery ID and scoped to the current
// runtime launch) and then a Stop (returning the session to idle). By the time
// send()'s confirmation polls, Active is gone — only the durable marker remains.
// Confirmation must honor it and return nil instead of a false
// ErrDeliveryUnconfirmed that would trigger a duplicate ao send.
func TestSend_CoordinationAcceptanceMarker_RealStore(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 10, 23, 9, 0, 0, 0, time.UTC)
	const (
		launch     = "launch-1"
		nativeID   = "native-1"
		deliveryID = "coord-abc123"
	)

	st := sqlitetest.MustOpen(t)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "coord", Path: t.TempDir(), RegisteredAt: at}); err != nil {
		t.Fatal(err)
	}
	rec, err := st.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "coord", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
		Mode: domain.SessionModeTUI, CreatedAt: at, UpdatedAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
		Metadata: domain.SessionMetadata{
			RuntimeHandleID: "h1", RuntimeLaunchID: launch,
			AgentSessionID: nativeID, AgentSessionIDLaunchID: launch, NativeIdentityObservedAt: at,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	lcm := lifecycle.New(st, nil)

	// The harness accepts the coordination prompt: a coordination-origin
	// UserPromptSubmit carrying this delivery's CoordinationID. This is what
	// durably records ConversationCheckpointTurnID == deliveryID, scoped to the
	// current launch.
	if err := lcm.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{
		Valid: true, Event: "user-prompt-submit", State: domain.ActivityActive,
		LaunchID: launch, AgentSessionID: nativeID, ProviderTurnID: "turn-1",
		Timestamp:                    at.Add(time.Second),
		ConversationCheckpointOrigin: domain.ConversationCheckpointOriginCoordination,
		CoordinationID:               deliveryID,
	}); err != nil {
		t.Fatal(err)
	}
	// The turn finishes and the session returns to idle before confirmation polls.
	if err := lcm.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{
		Valid: true, Event: "stop", State: domain.ActivityIdle,
		LaunchID: launch, AgentSessionID: nativeID, ProviderTurnID: "turn-1",
		Timestamp:                    at.Add(2 * time.Second),
		ConversationCheckpointOrigin: domain.ConversationCheckpointOriginCoordination,
		CoordinationID:               deliveryID,
	}); err != nil {
		t.Fatal(err)
	}

	// Precondition: the real write path produced exactly the marker
	// semanticMessageAccepted keys on, and the session is idle (Active gone).
	seeded, ok, err := st.GetSession(ctx, rec.ID)
	if err != nil || !ok {
		t.Fatalf("read seeded session: ok=%v err=%v", ok, err)
	}
	if seeded.Activity.State != domain.ActivityIdle {
		t.Fatalf("precondition: Activity.State = %v, want idle", seeded.Activity.State)
	}
	if !semanticMessageAccepted(seeded, deliveryID) {
		t.Fatalf("precondition: coordination marker not recorded by the real lifecycle path: state=%q gen=%q(launch=%q) turnID=%q(want %q)",
			seeded.Metadata.ConversationCheckpointState, seeded.Metadata.ConversationCheckpointGeneration,
			seeded.Metadata.RuntimeLaunchID, seeded.Metadata.ConversationCheckpointTurnID, deliveryID)
	}

	msg := &fakeMessenger{}
	m := New(Deps{
		Store: st, Lifecycle: lcm, Agents: singleAgent{agent: signalingAgent{}},
		Runtime: &fakeRuntime{}, Workspace: &fakeWorkspace{}, Messenger: msg,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		Logger:   slog.New(slog.DiscardHandler),
	})
	// Shrink the confirmation budget so the loop runs in milliseconds.
	m.sendConfirm = sendConfirmConfig{
		pollInterval:    time.Millisecond,
		attemptDeadline: 2 * time.Millisecond,
		maxAttempts:     3,
	}

	// A coordination send carrying this exact delivery ID. Confirmation must
	// recognize the retained acceptance marker and succeed without nudging.
	if err := m.send(ctx, rec.ID, "status update please", deliveryID, ports.MessageDeliveryOptions{}); err != nil {
		t.Fatalf("send error = %v, want nil (real coordination acceptance marker recognized)", err)
	}
	if got := len(msg.msgs); got != 1 {
		t.Fatalf("messenger calls = %d, want 1 (delivery only; the marker confirms without an Enter nudge)", got)
	}
	final, ok, err := st.GetSession(ctx, rec.ID)
	if err != nil || !ok {
		t.Fatalf("read final session: ok=%v err=%v", ok, err)
	}
	if final.Activity.State == domain.ActivityActive {
		t.Fatalf("Activity.State = active, want it to have stayed idle (evidence path, not the active path)")
	}
}
