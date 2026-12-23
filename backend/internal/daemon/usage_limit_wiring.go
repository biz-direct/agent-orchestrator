package daemon

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/sentryobs"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/agentaccounts"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/usagelimit"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

const (
	// usageLimitSweepActive is how often the recovery runs while a terminal
	// session waits on a usage limit; usageLimitSweepIdle while none does.
	usageLimitSweepActive = 5 * time.Second
	usageLimitSweepIdle   = time.Minute
	// usageLimitSourcePrefix keys a stop's notification to its session and
	// limit, so each stop notifies once.
	usageLimitSourcePrefix = "usage_limit:"
)

// wireUsageLimitRecovery builds the recovery of terminal sessions whose turn
// ended on a usage limit, hooks it to lifecycle, and runs its sweep until ctx
// ends. Nil when Session Manager cannot move or message sessions.
func wireUsageLimitRecovery(
	ctx context.Context,
	store *sqlite.Store,
	accounts *agentaccounts.Service,
	sessMgr any,
	enabled func(context.Context, domain.SessionID) bool,
	lcm *lifecycle.Manager,
	notifications notificationSink,
	pacer *limitrecovery.Pacer,
	log *slog.Logger,
) *usagelimit.Service {
	sessions, ok := sessMgr.(usagelimit.Sessions)
	if !ok || accounts == nil || lcm == nil {
		return nil
	}
	accounts.SetLiveWorkers(store.CountLiveRoutedWorkersByAccount)
	svc := usagelimit.New(usagelimit.Config{
		Store: store, Accounts: accounts, Sessions: sessions, Enabled: enabled,
		Pressured: localMemoryPressured, Notify: usageLimitStopNotifier(notifications, log), Pacer: pacer,
		Logger: log.With("component", "usage-limit-recovery"),
	})
	lcm.SetUsageLimitRecorder(svc)
	go func() {
		defer sentryobs.RecoverBackground()
		timer := time.NewTimer(usageLimitSweepActive)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-svc.Wake():
			}
			if err := svc.Sweep(ctx); err != nil && ctx.Err() == nil {
				log.Warn("usage-limit recovery failed", "err", err)
			}
			wait := usageLimitSweepActive
			if svc.Idle(ctx) {
				wait = usageLimitSweepIdle
			}
			timer.Reset(wait)
		}
	}()
	return svc
}

// localMemoryPressured reports this machine under the memory pressure that
// parks workers, so a parked one is not woken into it.
func localMemoryPressured(context.Context) (bool, error) {
	sys, err := procmem.ReadSystem()
	if err != nil {
		return false, err
	}
	resources := domain.WorkerHostResources{TotalBytes: sys.TotalBytes, AvailableBytes: sys.AvailableBytes, Load5: sys.Load5, CPUCount: sys.CPUCount}
	if !resources.Valid() {
		return false, nil
	}
	return domain.DefaultWorkerHostAutoLimit().MemoryPressureReason(resources) != "", nil
}

// usageLimitStopNotifier tells the user about a stopped recovery a person has
// to act on. Nil without a notification writer.
func usageLimitStopNotifier(notifications notificationSink, log *slog.Logger) func(context.Context, usagelimit.StopNotice) {
	if notifications == nil {
		return nil
	}
	return func(ctx context.Context, n usagelimit.StopNotice) {
		err := notifications.Notify(ctx, usageLimitStopIntent(n, time.Now().UTC()))
		if err != nil && log != nil {
			log.Warn("usage limit: notification failed", "session", n.Wait.SessionID, "error", err)
		}
	}
}

func usageLimitStopIntent(n usagelimit.StopNotice, now time.Time) ports.NotificationIntent {
	return ports.NotificationIntent{
		Type: domain.NotificationUsageLimitStopped, SessionID: n.Wait.SessionID, ProjectID: n.Session.ProjectID,
		CreatedAt: now, SessionDisplayName: n.Session.DisplayName,
		SourceKey:        usageLimitSourcePrefix + string(n.Wait.SessionID) + ":" + strconv.FormatInt(n.Wait.FailedAt.UnixNano(), 10),
		UsageLimitReason: n.Reason, AccountResetsAt: n.Wait.ResetsAt,
	}
}
