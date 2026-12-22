package daemon

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/attachmentstore"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/sentryobs"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	rules "github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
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
		// Files kept for a start that never got stored, or not released when
		// one ended, are removed once at startup.
		if err := svc.ReleaseOrphanHolds(ctx); err != nil && ctx.Err() == nil {
			log.Warn("queued starts: remove files no queued start keeps", "err", err)
		}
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

// queuedStartNotifier tells the user, once per outcome, that a queued start
// began or was not made, with the reason in plain words. One that was not
// made is told on the session that asked for it, or on no session when none
// did (a start queued from the desktop or a plain shell). Nil without a
// notification writer.
func queuedStartNotifier(notifications notificationSink, log *slog.Logger) func(context.Context, queuedstartsvc.Outcome) {
	if notifications == nil {
		return nil
	}
	return func(ctx context.Context, o queuedstartsvc.Outcome) {
		if err := notifications.Notify(ctx, queuedStartIntent(o, time.Now().UTC())); err != nil && log != nil {
			log.Warn("queued start: notification failed", "id", o.Start.ID, "error", err)
		}
	}
}

func queuedStartIntent(o queuedstartsvc.Outcome, now time.Time) ports.NotificationIntent {
	q := o.Start
	if q.State == domain.QueuedStartStarted {
		var reasons []string
		if q.ParentEnded {
			reasons = append(reasons, "the session that asked for it had ended")
		}
		if o.PipelineError != "" {
			reasons = append(reasons, "its workflow could not be recorded ("+o.PipelineError+"), so it runs as an ordinary worker")
		}
		if len(o.KeptAttempts) > 0 {
			ids := make([]string, len(o.KeptAttempts))
			for i, id := range o.KeptAttempts {
				ids[i] = string(id)
			}
			reasons = append(reasons, "an earlier attempt ("+strings.Join(ids, ", ")+") was kept because its worktree has work in it")
		}
		reason := strings.Join(reasons, "; ")
		session := o.Session.ID
		if session == "" {
			session = q.SessionID
		}
		return ports.NotificationIntent{
			Type: domain.NotificationQueuedStartStarted, SessionID: session, ProjectID: q.ProjectID, CreatedAt: now,
			SessionDisplayName: o.Session.DisplayName, SourceKey: queuedStartSourcePrefix + q.ID + ":started",
			QueuedStartName: q.DisplayName, QueuedStartReason: reason,
		}
	}
	// One that failed, expired or no longer made sense is always told: on
	// the session that asked for it, or on none (in the project) when no
	// session asked. A removed project is not named: its row is gone.
	project := q.ProjectID
	if q.Reason == rules.ReasonProjectRemoved {
		project = ""
	}
	return ports.NotificationIntent{
		Type: domain.NotificationQueuedStartFailed, SessionID: q.ParentSessionID, ProjectID: project, CreatedAt: now,
		SourceKey: queuedStartSourcePrefix + q.ID + ":ended", QueuedStartName: q.DisplayName, QueuedStartReason: q.Reason,
	}
}
