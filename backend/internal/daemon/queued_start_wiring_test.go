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
		typ     domain.NotificationType
		on      domain.SessionID
		project domain.ProjectID
		reason  string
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
			intent, ok := queuedStartIntent(queuedstartsvc.Outcome{Start: tc.start, Session: tc.session}, now)
			if !ok {
				t.Fatal("no notification")
			}
			if intent.Type != tc.typ || intent.SessionID != tc.on || intent.ProjectID != tc.project || intent.QueuedStartReason != tc.reason {
				t.Fatalf("intent = %+v", intent)
			}
			if intent.SourceKey == "" {
				t.Fatal("no source key: the same outcome could notify twice")
			}
		})
	}
}
