package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/attachmentstore"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/sentryobs"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	queuedstartsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/queuedstart"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

const (
	// queuedStartSweepActive is how often queued starts are looked at while
	// one waits; queuedStartSweepIdle while none does. Each start's own next
	// look (at the earliest reset, at most 15 minutes away) decides when it
	// is due.
	queuedStartSweepActive = 30 * time.Second
	queuedStartSweepIdle   = 2 * time.Minute
	// queuedStartSourcePrefix keys a queued start's notifications, so each
	// notifies once.
	queuedStartSourcePrefix = "queued_start:"
)

// wireQueuedStarts builds the service that keeps worker starts waiting for
// an account with room and runs its sweep until ctx ends. pacer is shared
// with the usage-limit recovery, so resumed workers and queued starts are
// spaced on one account together. The HTTP layer wires its start.
func wireQueuedStarts(
	ctx context.Context,
	store *sqlite.Store,
	sessions *sessionsvc.Service,
	dataDir string,
	pacer *limitrecovery.Pacer,
	notifications notificationSink,
	log *slog.Logger,
) *queuedstartsvc.Service {
	svc := queuedstartsvc.New(queuedstartsvc.Config{
		Store: store, Checker: sessions, Files: attachmentstore.New(dataDir), Pacer: pacer,
		Pressured: localMemoryPressured, Notify: queuedStartNotifier(notifications, log),
		Tell: func(ctx context.Context, session domain.SessionID, deliveryID, text string) error {
			return sessions.SendWithOptions(ctx, session, text, nil, ports.MessageDeliveryOptions{ClientMessageID: deliveryID})
		},
		Logger: log.With("component", "queued-starts"),
	})
	go func() {
		defer sentryobs.RecoverBackground()
		// The first pass settles starts a crash left half-made.
		timer := time.NewTimer(queuedStartSweepActive)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-svc.Wake():
			}
			if err := svc.Sweep(ctx); err != nil && ctx.Err() == nil {
				log.Warn("queued starts failed", "err", err)
			}
			wait := queuedStartSweepActive
			if svc.Idle(ctx) {
				wait = queuedStartSweepIdle
			}
			timer.Reset(wait)
		}
	}()
	return svc
}

// queuedStartNotifier tells the user a queued start began, or was not made.
// One that was not made is told on the session that asked for it; one a
// person queued from the desktop shows its end in the sidebar instead, as a
// notification belongs to a session. Nil without a notification writer.
func queuedStartNotifier(notifications notificationSink, log *slog.Logger) func(context.Context, queuedstartsvc.Outcome) {
	if notifications == nil {
		return nil
	}
	return func(ctx context.Context, o queuedstartsvc.Outcome) {
		intent, ok := queuedStartIntent(o, time.Now().UTC())
		if !ok {
			return
		}
		if err := notifications.Notify(ctx, intent); err != nil && log != nil {
			log.Warn("queued start: notification failed", "id", o.Start.ID, "error", err)
		}
	}
}

func queuedStartIntent(o queuedstartsvc.Outcome, now time.Time) (ports.NotificationIntent, bool) {
	q := o.Start
	if q.State == domain.QueuedStartStarted {
		reason := ""
		if q.ParentEnded {
			reason = "the session that asked for it had ended"
		}
		session := o.Session.ID
		if session == "" {
			session = q.SessionID
		}
		return ports.NotificationIntent{
			Type: domain.NotificationQueuedStartStarted, SessionID: session, ProjectID: q.ProjectID, CreatedAt: now,
			SessionDisplayName: o.Session.DisplayName, SourceKey: queuedStartSourcePrefix + q.ID + ":started",
			QueuedStartName: q.DisplayName, QueuedStartReason: reason,
		}, true
	}
	if q.ParentSessionID == "" {
		return ports.NotificationIntent{}, false
	}
	return ports.NotificationIntent{
		Type: domain.NotificationQueuedStartFailed, SessionID: q.ParentSessionID, ProjectID: q.ProjectID, CreatedAt: now,
		SourceKey: queuedStartSourcePrefix + q.ID + ":ended", QueuedStartName: q.DisplayName, QueuedStartReason: q.Reason,
	}, true
}
