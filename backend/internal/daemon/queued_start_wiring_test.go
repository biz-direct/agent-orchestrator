package daemon

import (
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	rules "github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
	queuedstartsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/queuedstart"
)

// Every outcome notifies once, with its reason: a start that began on the
// session it made; one that was not made on the session that asked, or on
// none when no session asked.
func TestQueuedStartIntentNotifiesEveryOutcome(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		start   domain.QueuedStart
		session domain.SessionRecord
		// pipelineErr is a workflow that could not be recorded.
		pipelineErr string
		kept        []domain.SessionID
		typ         domain.NotificationType
		on          domain.SessionID
		project     domain.ProjectID
		reason      string
	}{
		{
			name:  "started",
			start: domain.QueuedStart{ID: "qs-1", ProjectID: "proj", State: domain.QueuedStartStarted, SessionID: "w-1", ParentSessionID: "orch-1"},
			typ:   domain.NotificationQueuedStartStarted, on: "w-1", project: "proj",
		},
		{
			name:  "started after its parent ended",
			start: domain.QueuedStart{ID: "qs-2", ProjectID: "proj", State: domain.QueuedStartStarted, SessionID: "w-2", ParentSessionID: "orch-gone", ParentEnded: true},
			typ:   domain.NotificationQueuedStartStarted, on: "w-2", project: "proj", reason: "the session that asked for it had ended",
		},
		{
			name:        "started, its workflow not recorded",
			start:       domain.QueuedStart{ID: "qs-6", ProjectID: "proj", State: domain.QueuedStartStarted, SessionID: "w-6"},
			pipelineErr: "Failed to record the task's pipeline selection",
			typ:         domain.NotificationQueuedStartStarted, on: "w-6", project: "proj",
			reason: "its workflow could not be recorded (Failed to record the task's pipeline selection), so it runs as an ordinary worker",
		},
		{
			name:  "started, an earlier attempt kept",
			start: domain.QueuedStart{ID: "qs-7", ProjectID: "proj", State: domain.QueuedStartStarted, SessionID: "w-7"},
			kept:  []domain.SessionID{"w-dead"},
			typ:   domain.NotificationQueuedStartStarted, on: "w-7", project: "proj",
			reason: "an earlier attempt (w-dead) was kept because its worktree has work in it",
		},
		{
			name:  "failed for a parent",
			start: domain.QueuedStart{ID: "qs-3", ProjectID: "proj", State: domain.QueuedStartFailed, ParentSessionID: "orch-1", Reason: "the files it was given are no longer there"},
			typ:   domain.NotificationQueuedStartFailed, on: "orch-1", project: "proj", reason: "the files it was given are no longer there",
		},
		{
			name:  "expired with no parent",
			start: domain.QueuedStart{ID: "qs-4", ProjectID: "proj", State: domain.QueuedStartExpired, Reason: "no eligible account had room within 8 days"},
			typ:   domain.NotificationQueuedStartFailed, on: "", project: "proj", reason: "no eligible account had room within 8 days",
		},
		{
			name:  "project removed, no parent",
			start: domain.QueuedStart{ID: "qs-5", ProjectID: "gone", State: domain.QueuedStartCancelled, Reason: rules.ReasonProjectRemoved},
			typ:   domain.NotificationQueuedStartFailed, on: "", project: "", reason: rules.ReasonProjectRemoved,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			intent := queuedStartIntent(queuedstartsvc.Outcome{Start: tc.start, Session: tc.session, PipelineError: tc.pipelineErr, KeptAttempts: tc.kept}, now)
			if intent.Type != tc.typ || intent.SessionID != tc.on || intent.ProjectID != tc.project || intent.QueuedStartReason != tc.reason {
				t.Fatalf("intent = %+v", intent)
			}
			if intent.SourceKey == "" {
				t.Fatal("no source key: the same outcome could notify twice")
			}
		})
	}
}
