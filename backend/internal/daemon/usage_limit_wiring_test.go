package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/usagelimit"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

var _ usagelimit.Sessions = (*sessionmanager.Manager)(nil)

// A stop notifies once: its source key names the session and the limit, so
// the same stop seen again is the same notification.
func TestUsageLimitStopIntentNotifiesOncePerStop(t *testing.T) {
	failed := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	reset := failed.Add(2 * time.Hour)
	n := usagelimit.StopNotice{
		Session: domain.SessionRecord{ID: "s1", ProjectID: "p1", DisplayName: "Fix login"},
		Wait:    domain.LimitWait{SessionID: "s1", FailedAt: failed, ResetsAt: &reset},
		Reason:  "the continue could not be delivered",
	}
	a, b := usageLimitStopIntent(n, time.Now()), usageLimitStopIntent(n, time.Now().Add(time.Minute))
	if a.Type != domain.NotificationUsageLimitStopped || a.SourceKey == "" || a.SourceKey != b.SourceKey ||
		a.ProjectID != "p1" || a.SessionDisplayName != "Fix login" || a.UsageLimitReason != n.Reason || a.AccountResetsAt != &reset {
		t.Fatalf("intent = %+v / %+v", a, b)
	}
	later := n
	later.Wait.FailedAt = failed.Add(5 * time.Hour)
	if c := usageLimitStopIntent(later, time.Now()); c.SourceKey == a.SourceKey || !strings.HasPrefix(c.SourceKey, "usage_limit:s1:") {
		t.Fatalf("a later limit's stop shares the key %q", c.SourceKey)
	}
}
