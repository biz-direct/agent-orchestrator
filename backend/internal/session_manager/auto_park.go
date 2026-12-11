package sessionmanager

import (
	"context"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// AutoParkDoneGrace is how long a worker that reported done stays running
// before it is parked.
var AutoParkDoneGrace = 2 * time.Minute

// autoParkRetry is how long a worker that could not be parked is left alone
// before the sweep tries it again.
var autoParkRetry = 5 * time.Minute

var errParkNotAdmitted = errors.New("session no longer qualifies for automatic parking")

// AutoParkPolicy is the daemon's automatic parking setting.
type AutoParkPolicy struct {
	Enabled bool
	// Idle is how long a worker stays idle before it is parked.
	Idle time.Duration
}

type sessionReportLister interface {
	ListReportsBySession(context.Context, domain.SessionID) ([]domain.ReportRecord, error)
}

type delegatedSessionLister interface {
	ListDelegatedSessions(context.Context) ([]domain.SessionID, error)
}

type chatViews interface {
	HasChatView(id domain.SessionID) bool
}

// autoParkBackoff remembers workers whose last automatic park was refused.
type autoParkBackoff struct {
	mu      sync.Mutex
	refused map[domain.SessionID]time.Time
}

func (b *autoParkBackoff) waiting(id domain.SessionID, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	at, ok := b.refused[id]
	if ok && now.Sub(at) >= autoParkRetry {
		delete(b.refused, id)
		return false
	}
	return ok
}

func (b *autoParkBackoff) note(id domain.SessionID, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refused == nil {
		b.refused = make(map[domain.SessionID]time.Time)
	}
	b.refused[id] = now
}

// AutoParkWorkers parks every worker that has been idle for the policy's idle
// period, or for AutoParkDoneGrace since it reported done. It leaves alone
// orchestrators, bots, workers another AO daemon placed here, pinned workers,
// workers whose project turns automatic parking off, workers someone has on
// screen, and any worker the shared stop-and-resume rule says is busy.
func (m *Manager) AutoParkWorkers(ctx context.Context, policy AutoParkPolicy) error {
	if !policy.Enabled || policy.Idle <= 0 {
		return nil
	}
	if _, ok := m.parkingStore(); !ok {
		return nil
	}
	recs, err := m.store.ListAllSessions(ctx)
	if err != nil {
		return errors.Errorf("list sessions to park: %w", err)
	}
	delegated, err := m.delegatedSessions(ctx)
	if err != nil {
		return errors.Errorf("list delegated sessions: %w", err)
	}
	idleByProject := make(map[domain.ProjectID]time.Duration)
	var errs []error
	for _, rec := range recs {
		if delegated[rec.ID] || !m.autoParkCandidate(rec) || m.autoParks.waiting(rec.ID, m.clock()) {
			continue
		}
		idle, known := idleByProject[rec.ProjectID]
		if !known {
			idle = m.projectAutoParkIdle(ctx, rec.ProjectID, policy.Idle)
			idleByProject[rec.ProjectID] = idle
		}
		if idle <= 0 {
			continue
		}
		reason, due := m.autoParkDue(ctx, rec, idle)
		if !due {
			continue
		}
		_, err := m.park(ctx, rec.ID, reason, "", nil, func(current domain.SessionRecord) bool {
			again, stillDue := m.autoParkDue(ctx, current, idle)
			return m.autoParkCandidate(current) && stillDue && again == reason
		})
		switch {
		case err == nil:
			m.logger.Info("parked a worker automatically", "sessionID", rec.ID, "reason", reason)
		case errors.Is(err, errParkNotAdmitted):
		case autoParkRefusal(err):
			m.autoParks.note(rec.ID, m.clock())
		default:
			m.autoParks.note(rec.ID, m.clock())
			errs = append(errs, errors.Errorf("park %s automatically: %w", rec.ID, err))
		}
	}
	return errors.Join(errs...)
}

// delegatedSessions are the sessions another AO daemon placed on this one as
// a worker host. Their controller decides when they stop, so they are not
// parked automatically.
func (m *Manager) delegatedSessions(ctx context.Context) (map[domain.SessionID]bool, error) {
	lister, ok := m.store.(delegatedSessionLister)
	if !ok {
		return nil, nil
	}
	ids, err := lister.ListDelegatedSessions(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[domain.SessionID]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

func autoParkRefusal(err error) bool {
	var refused *ParkRefusedError
	return errors.As(err, &refused) || errors.Is(err, ErrOperationInProgress) ||
		errors.Is(err, ErrAlreadyParked) || errors.Is(err, ErrAgentExited) ||
		errors.Is(err, ErrInterfaceTransitionInProgress)
}

// projectAutoParkIdle is the idle period for a project's workers, 0 when the
// project turns automatic parking off or cannot be read.
func (m *Manager) projectAutoParkIdle(ctx context.Context, id domain.ProjectID, idle time.Duration) time.Duration {
	project, err := m.loadProject(ctx, id)
	if err != nil {
		return 0
	}
	cfg := project.Config.AutoPark
	switch {
	case cfg.Disabled:
		return 0
	case cfg.IdleMinutes > 0:
		return time.Duration(cfg.IdleMinutes) * time.Minute
	}
	return idle
}

// autoParkCandidate reads the session's own facts: a live, unpinned worker
// whose agent is running and idle, and that nobody has on screen.
func (m *Manager) autoParkCandidate(rec domain.SessionRecord) bool {
	if rec.Kind != domain.KindWorker || m.isBotSession(rec) || rec.IsTerminated || rec.IsTaskPreparation ||
		rec.IsPinned || rec.HibernatedAt != nil || rec.Activity.State != domain.ActivityIdle ||
		rec.ProvisionState.IsProvisioning() {
		return false
	}
	return !m.sessionOnScreen(rec)
}

// sessionOnScreen reports whether a client shows the session's terminal or
// Chat. Without a way to tell, it assumes someone may be watching.
func (m *Manager) sessionOnScreen(rec domain.SessionRecord) bool {
	if domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat {
		views, ok := m.chat.(chatViews)
		return !ok || views.HasChatView(rec.ID)
	}
	handle := runtimeHandle(rec.Metadata)
	if handle.ID == "" {
		return true
	}
	m.terminalInputGateMu.Lock()
	gate := m.terminalInputGate
	m.terminalInputGateMu.Unlock()
	viewers, ok := gate.(terminalViewers)
	return !ok || viewers.TerminalOnScreen(handle.ID)
}

// autoParkDue says whether rec has been quiet long enough to park, and why:
// done when its latest report is done, nothing has directed it since and
// AutoParkDoneGrace has passed; idle once it has been quiet for idle.
func (m *Manager) autoParkDue(ctx context.Context, rec domain.SessionRecord, idle time.Duration) (domain.ParkReason, bool) {
	now := m.clock()
	quietSince := rec.Activity.LastActivityAt
	if quietSince.IsZero() {
		quietSince = rec.CreatedAt
	}
	if quietSince.IsZero() {
		return "", false
	}
	if done, ok := m.latestDoneReport(ctx, rec.ID); ok &&
		!rec.Metadata.LatestInteractionAt.After(done) && !rec.Metadata.LatestUserPromptAt.After(done) &&
		!now.Before(done.Add(AutoParkDoneGrace)) && !now.Before(quietSince.Add(AutoParkDoneGrace)) {
		return domain.ParkReasonDone, true
	}
	if !now.Before(quietSince.Add(idle)) {
		return domain.ParkReasonIdle, true
	}
	return "", false
}

// latestDoneReport returns when the session reported done, when the latest
// report that states a progress state says done.
func (m *Manager) latestDoneReport(ctx context.Context, id domain.SessionID) (time.Time, bool) {
	reports, ok := m.store.(sessionReportLister)
	if !ok {
		return time.Time{}, false
	}
	list, err := reports.ListReportsBySession(ctx, id)
	if err != nil {
		return time.Time{}, false
	}
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].State != "" {
			return list[i].CreatedAt, list[i].State == domain.ReportDone
		}
	}
	return time.Time{}, false
}
