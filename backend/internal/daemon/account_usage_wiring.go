package daemon

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/agentaccounts"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// accountUsageSourcePrefix keys an account-usage notification to its session
// and start.
const accountUsageSourcePrefix = "account_usage:"

// wireAccountUsage lets session starts and restores check their account's
// usage before anything starts (#264), and raise a notification when a start
// nobody waits on goes ahead on an account with no usage left.
func wireAccountUsage(dataDir string, store *sqlite.Store, sessions *sessionsvc.Service, manager any, accounts *agentaccounts.Service, notifications notificationSink, log *slog.Logger) {
	notifyUsedUp := func(ctx context.Context, rec domain.SessionRecord, exhausted *accountusage.Exhausted) {
		if notifications == nil {
			return
		}
		err := notifications.Notify(ctx, ports.NotificationIntent{
			Type: domain.NotificationAccountUsageExhausted, SessionID: rec.ID, ProjectID: rec.ProjectID,
			CreatedAt: time.Now().UTC(), SourceKey: accountUsageSourcePrefix + string(rec.ID) + ":" + strconv.FormatInt(time.Now().UnixNano(), 10),
			SessionDisplayName: rec.DisplayName,
			AccountName:        exhausted.Account.Label(), AccountWindow: exhausted.Account.Window,
			AccountResetsAt: exhausted.Account.ResetsAt,
		})
		if err != nil && log != nil {
			log.Warn("account usage: notification failed", "session", rec.ID, "error", err)
		}
	}
	sessions.SetAccountUsage(sessionsvc.AccountUsageHooks{
		Check: func(ctx context.Context, harness domain.AgentHarness, accountID, model string, projectEnv map[string]string) (*accountusage.Exhausted, error) {
			return accounts.StartUsage(ctx, agentaccounts.StartUsageInput{
				Harness: harness, AccountID: accountID, Model: model, ProjectEnv: projectEnv, DataDir: dataDir,
				LiveWorkers: store.CountLiveRoutedWorkersByAccount,
			})
		},
		SessionAccount: accounts.SessionAccountID,
		Validate:       accounts.ValidateAccount,
		Rebind:         accounts.BindSession,
		Notify:         notifyUsedUp,
	})
	if m, ok := manager.(interface {
		SetAutoRestoreUsage(func(context.Context, domain.SessionRecord))
	}); ok {
		// Off the restore loop: a stale reading may take a moment to refresh.
		m.SetAutoRestoreUsage(func(ctx context.Context, rec domain.SessionRecord) {
			go sessions.NotifyRestoredUsage(context.WithoutCancel(ctx), rec)
		})
	}
}
