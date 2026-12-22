// Package usagelimit recovers terminal sessions whose turn ended on their
// account's usage limit. It records the limit, confirms it with a fresh
// reading of the account, moves the session to another account of the same
// agent with room when the account-handoff setting is on, or waits for the
// reset, and then tells the session to continue. The rules it follows are in
// package limitrecovery; this package reads the facts and acts on them.
package usagelimit

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const (
	// retryAfter is how soon a step that could not act (a draft on screen, a
	// failed send, memory pressure) is tried again.
	retryAfter = time.Minute
	// movesPerPass bounds the account moves one pass starts, so many sessions
	// at one limit move a few at a time and each move is counted before the
	// next target is scored.
	movesPerPass = 2
	// stepBudget bounds one step's reads and writes.
	stepBudget = 2 * time.Minute
)

// Store is the durable state the recovery reads and writes.
type Store interface {
	PutLimitWait(context.Context, domain.LimitWait) error
	GetLimitWait(context.Context, domain.SessionID) (domain.LimitWait, bool, error)
	ListActiveLimitWaits(context.Context) ([]domain.LimitWait, error)
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	GetSessionParking(context.Context, domain.SessionID) (domain.SessionParking, bool, error)
	ListReportsBySession(context.Context, domain.SessionID) ([]domain.ReportRecord, error)
	GetActiveSessionInterfaceTransition(context.Context, domain.SessionID) (domain.SessionInterfaceTransition, bool, error)
	GetSessionInterfaceTransition(context.Context, string) (domain.SessionInterfaceTransition, bool, error)
}

// Accounts reads the session's account and picks a move's target.
type Accounts interface {
	SessionAccountID(context.Context, domain.SessionID, domain.AgentHarness) (string, error)
	SessionLimits(ctx context.Context, id domain.SessionID, harness domain.AgentHarness, refresh bool) (string, domain.AgentAccountLimits, error)
	HandoffTargetAvoiding(ctx context.Context, id domain.SessionID, harness domain.AgentHarness, model string, avoid []string, extra map[string]int) (string, error)
}

// Sessions moves and messages sessions.
type Sessions interface {
	StartAccountTransition(context.Context, domain.SessionID, string, domain.SessionInterfaceTransitionPolicy) (domain.SessionInterfaceTransition, error)
	// Send types a message into the session. It refuses, without writing, a
	// session whose composer holds a draft.
	Send(ctx context.Context, id domain.SessionID, message string, attachment *ports.SpawnAttachment) error
	// WakeParkedForNudge resumes a parked session on its conversation and
	// delivers msg; false when it is not parked.
	WakeParkedForNudge(ctx context.Context, id domain.SessionID, msg string) (bool, error)
}

// Config wires the recovery.
type Config struct {
	Store    Store
	Accounts Accounts
	Sessions Sessions
	// Enabled is the account-handoff setting. Off, AO records the limit and
	// shows the reset but moves and continues nothing.
	Enabled func(context.Context) bool
	// Pressured reports critical memory pressure; a parked session is not
	// woken under it.
	Pressured func(context.Context) (bool, error)
	Clock     func() time.Time
	Logger    *slog.Logger
}

// Service is the usage-limit recovery.
type Service struct {
	cfg  Config
	wake chan struct{}

	mu       sync.Mutex
	sweeping bool
	// lastContinue staggers continues on one account.
	lastContinue map[string]time.Time
}

// New builds the recovery.
func New(cfg Config) *Service {
	if cfg.Clock == nil {
		cfg.Clock = func() time.Time { return time.Now().UTC() }
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Enabled == nil {
		cfg.Enabled = func(context.Context) bool { return false }
	}
	return &Service{cfg: cfg, wake: make(chan struct{}, 1), lastContinue: map[string]time.Time{}}
}

// Wake is signalled when a limit is recorded, so the sweep runs at once.
func (s *Service) Wake() <-chan struct{} { return s.wake }

// RecordUsageLimit records a terminal session's turn that ended on a usage
// limit at at. Lifecycle calls it while it holds its own lock, so it only
// reads and writes the session's wait row.
func (s *Service) RecordUsageLimit(ctx context.Context, rec domain.SessionRecord, message string, at time.Time) {
	if domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeTUI {
		return
	}
	if _, ok := domain.AgentAccountProviderFor(rec.Harness); !ok {
		return
	}
	prev, found, err := s.cfg.Store.GetLimitWait(ctx, rec.ID)
	if err != nil {
		s.cfg.Logger.Warn("usage limit: read wait", "session", rec.ID, "err", err)
		return
	}
	var previous *domain.LimitWait
	if found {
		if prev.LaunchID == rec.Metadata.RuntimeLaunchID && !at.After(prev.FailedAt) {
			return // the same failure seen again
		}
		previous = &prev
	}
	now := s.cfg.Clock()
	var reset *time.Time
	if limit := domain.ParseConversationUsageLimit(message, &at); limit != nil && limit.ResetsAt != nil && limit.ResetsAt.After(now) {
		reset = limit.ResetsAt
	}
	w := limitrecovery.Record(previous, rec.ID, rec.Harness, rec.Metadata.RuntimeLaunchID, "", message, at, reset, now)
	if err := s.cfg.Store.PutLimitWait(ctx, w); err != nil {
		s.cfg.Logger.Warn("usage limit: record wait", "session", rec.ID, "err", err)
		return
	}
	s.cfg.Logger.Info("usage limit: recorded", "session", rec.ID, "harness", rec.Harness, "phase", w.Phase, "reason", w.StopReason)
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Idle reports that no wait is due before the next slow pass: the caller
// may sleep longer.
func (s *Service) Idle(ctx context.Context) bool {
	waits, err := s.cfg.Store.ListActiveLimitWaits(ctx)
	return err == nil && len(waits) == 0
}

// Sweep advances every active wait by one step. Passes do not overlap.
func (s *Service) Sweep(ctx context.Context) error {
	s.mu.Lock()
	if s.sweeping {
		s.mu.Unlock()
		return nil
	}
	s.sweeping = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.sweeping = false
		s.mu.Unlock()
	}()
	waits, err := s.cfg.Store.ListActiveLimitWaits(ctx)
	if err != nil {
		return err
	}
	// Oldest limit first: it waited longest and gets the first target.
	slices.SortFunc(waits, func(a, b domain.LimitWait) int {
		return cmp.Or(a.FailedAt.Compare(b.FailedAt), cmp.Compare(a.SessionID, b.SessionID))
	})
	pass := &pass{moves: map[string]int{}, waiting: map[string]int{}}
	var errs []error
	for _, w := range waits {
		if ctx.Err() != nil {
			break
		}
		stepCtx, cancel := context.WithTimeout(ctx, stepBudget)
		err := s.step(stepCtx, w, pass)
		cancel()
		if err != nil {
			errs = append(errs, errors.Errorf("usage limit %s: %w", w.SessionID, err))
		}
	}
	return errors.Join(errs...)
}

// pass is what one sweep has done so far.
type pass struct {
	started int
	// moves counts the moves started this pass, by target account, so the
	// next target is scored with them.
	moves map[string]int
	// waiting counts the sessions this pass set waiting, by account, so the
	// ones that wait for the same reset are staggered.
	waiting map[string]int
}

func (s *Service) step(ctx context.Context, w domain.LimitWait, p *pass) error {
	rec, found, err := s.cfg.Store.GetSession(ctx, w.SessionID)
	if err != nil {
		return err
	}
	if w.Phase == domain.LimitWaitMoving {
		return s.settleMove(ctx, w, rec, found, p)
	}
	facts, err := s.facts(ctx, w, rec, found)
	if err != nil {
		return err
	}
	if reason, permanent := limitrecovery.Hold(w, facts); reason != "" {
		if permanent {
			return s.stop(ctx, w, reason)
		}
		return nil
	}
	switch w.Phase {
	case domain.LimitWaitPending:
		return s.confirm(ctx, w, rec, p)
	case domain.LimitWaitWaiting:
		if w.ResumeAt != nil && s.cfg.Clock().Before(*w.ResumeAt) {
			return nil
		}
		return s.recheck(ctx, w, rec, facts, p)
	}
	return nil
}

func (s *Service) facts(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, found bool) (limitrecovery.Session, error) {
	if !found {
		return limitrecovery.Session{}, nil
	}
	facts := limitrecovery.Session{
		Found: true, Terminated: rec.IsTerminated,
		Terminal:    domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeTUI,
		LaunchID:    rec.Metadata.RuntimeLaunchID,
		State:       rec.Activity.State,
		LastInputAt: later(rec.Metadata.LatestUserPromptAt, rec.Metadata.LatestInteractionAt),
	}
	fact, parked, err := s.cfg.Store.GetSessionParking(ctx, rec.ID)
	if err != nil {
		return facts, err
	}
	if parked && fact.AppliesTo(rec) {
		reason := fact.Reason
		facts.Parked = &reason
	}
	reports, err := s.cfg.Store.ListReportsBySession(ctx, rec.ID)
	if err != nil {
		return facts, err
	}
	// A done report counts only for the task it ended: one filed at or after
	// the session's last input. An older one belongs to an earlier task, and
	// the input after it gave the worker new work.
	for i := len(reports) - 1; i >= 0; i-- {
		if reports[i].State != "" {
			facts.ReportedDone = reports[i].State == domain.ReportDone && !reports[i].CreatedAt.Before(facts.LastInputAt)
			break
		}
	}
	transition, active, err := s.cfg.Store.GetActiveSessionInterfaceTransition(ctx, rec.ID)
	if err != nil {
		return facts, err
	}
	facts.Transition = active && transition.ID != w.TransitionID
	return facts, nil
}

// confirm reads the session's account again. A used-up window confirms the
// limit: AO moves the session when it may and another account has room, or
// waits for the reset. A reading with room means the limit is already over;
// one that failed leaves the reset the message named.
func (s *Service) confirm(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, p *pass) error {
	if accountID, err := s.cfg.Accounts.SessionAccountID(ctx, rec.ID, rec.Harness); err == nil && accountID != "" {
		w.AccountID = accountID
	}
	usedUp, reset, known := s.read(ctx, rec)
	switch {
	case known && usedUp:
		w.ResetsAt = cmp.Or(reset, w.ResetsAt)
		if moved, err := s.tryMove(ctx, &w, rec, p); err != nil || moved {
			return err
		}
		return s.waitFor(ctx, w, w.ResetsAt, p)
	case known:
		// Room already: the window reset between the limit and this read.
		// Continue after ResetSlack, unless the message named a later reset.
		at := s.cfg.Clock().Add(limitrecovery.ResetSlack)
		return s.waitAt(ctx, w, laterPtr(w.ResetsAt, &at))
	}
	return s.waitFor(ctx, w, w.ResetsAt, p)
}

// recheck runs at ResumeAt: the account has room again, another account has
// room now, or AO waits once more.
func (s *Service) recheck(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, facts limitrecovery.Session, p *pass) error {
	usedUp, reset, known := s.read(ctx, rec)
	now := s.cfg.Clock()
	if known && usedUp {
		if moved, err := s.tryMove(ctx, &w, rec, p); err != nil || moved {
			return err
		}
		w.Checks++
		if w.Checks >= limitrecovery.MaxChecks {
			return s.stop(ctx, w, "the account stayed used up for about a day after its reset")
		}
		w.ResetsAt = cmp.Or(reset, w.ResetsAt)
		return s.waitFor(ctx, w, w.ResetsAt, p)
	}
	if !known && w.ResetsAt != nil && w.ResetsAt.After(now) {
		return s.waitFor(ctx, w, w.ResetsAt, p)
	}
	// Room, or no reading but the reset has passed: continue. A limit that
	// comes straight back stops the recovery (limitrecovery.QuickReturn). A
	// move that committed but could not continue at once (a draft on
	// screen) is still told it moved.
	return s.continueSession(ctx, w, rec, facts, w.MovedAt != nil && w.TargetAccountID != "")
}

// read reads the session's account now. known is false when the read failed.
func (s *Service) read(ctx context.Context, rec domain.SessionRecord) (usedUp bool, reset *time.Time, known bool) {
	_, limits, err := s.cfg.Accounts.SessionLimits(ctx, rec.ID, rec.Harness, true)
	if err != nil {
		s.cfg.Logger.Info("usage limit: account not read", "session", rec.ID, "err", err)
		return false, nil, false
	}
	reset, usedUp, known = limitrecovery.UsedUpUntil(&limits, s.cfg.Clock())
	return usedUp, reset, known
}

// tryMove starts an account move when the handoff setting is on, the cap
// allows another continue, and an account of the same agent has room.
func (s *Service) tryMove(ctx context.Context, w *domain.LimitWait, rec domain.SessionRecord, p *pass) (bool, error) {
	if !s.cfg.Enabled(ctx) || p.started >= movesPerPass || limitrecovery.CapReached(*w, s.cfg.Clock()) {
		return false, nil
	}
	target, err := s.cfg.Accounts.HandoffTargetAvoiding(ctx, rec.ID, rec.Harness, rec.Metadata.Model, limitrecovery.Avoid(*w, s.cfg.Clock()), p.moves)
	if err != nil || target == "" {
		if err != nil {
			s.cfg.Logger.Info("usage limit: no move target", "session", rec.ID, "err", err)
		}
		return false, nil
	}
	if !s.cfg.Enabled(ctx) {
		return false, nil
	}
	transition, err := s.cfg.Sessions.StartAccountTransition(ctx, rec.ID, target, domain.SessionInterfaceTransitionDrain)
	if err != nil {
		s.cfg.Logger.Warn("usage limit: move not started", "session", rec.ID, "target", target, "err", err)
		return false, nil
	}
	p.started++
	p.moves[target]++
	w.Phase, w.TransitionID, w.TargetAccountID, w.Automatic = domain.LimitWaitMoving, transition.ID, target, true
	w.ResumeAt, w.UpdatedAt = nil, s.cfg.Clock()
	s.cfg.Logger.Info("usage limit: moving", "session", rec.ID, "from", w.AccountID, "to", target)
	return true, s.cfg.Store.PutLimitWait(ctx, *w)
}

// settleMove follows the move AO started. Once it commits the session runs on
// the new account's launch and is told to continue; a move that failed falls
// back to waiting for the reset.
func (s *Service) settleMove(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, found bool, p *pass) error {
	transition, ok, err := s.cfg.Store.GetSessionInterfaceTransition(ctx, w.TransitionID)
	if err != nil {
		return err
	}
	if ok && !transition.Phase.Terminal() {
		return nil
	}
	if !ok || transition.Phase != domain.SessionInterfaceTransitionCompleted || !found {
		s.cfg.Logger.Info("usage limit: move did not commit; waiting for the reset", "session", w.SessionID)
		w.Phase, w.TransitionID, w.TargetAccountID = domain.LimitWaitWaiting, "", ""
		w.LaunchID = rec.Metadata.RuntimeLaunchID // a rollback restarts the old account
		return s.waitFor(ctx, w, w.ResetsAt, p)
	}
	now := s.cfg.Clock()
	// Input after the move committed, not after this pass saw it, stops the
	// continue.
	movedAt := cmp.Or(transition.CompletedAt, transition.UpdatedAt, now)
	w.MovedAt = &movedAt
	w.LaunchID = rec.Metadata.RuntimeLaunchID
	facts, err := s.facts(ctx, w, rec, found)
	if err != nil {
		return err
	}
	if reason, permanent := limitrecovery.Hold(w, facts); reason != "" {
		if permanent {
			return s.stop(ctx, w, reason)
		}
		return s.waitAt(ctx, w, new(now.Add(retryAfter)))
	}
	return s.continueSession(ctx, w, rec, facts, true)
}

// continueSession tells the session to continue: it types the message into a
// running session, or wakes one AO parked while it waited and delivers it.
func (s *Service) continueSession(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, facts limitrecovery.Session, moved bool) error {
	now := s.cfg.Clock()
	if !s.cfg.Enabled(ctx) {
		return s.stop(ctx, w, "automatic account handoff is off")
	}
	if limitrecovery.CapReached(w, now) {
		return s.stop(ctx, w, "it was continued automatically 6 times in the last 24 hours")
	}
	// The account the session continues on: the move's target, or its own.
	account := cmp.Or(w.TargetAccountID, w.AccountID)
	s.mu.Lock()
	last := s.lastContinue[account]
	s.mu.Unlock()
	if !last.IsZero() && now.Sub(last) < limitrecovery.Stagger {
		return s.waitAt(ctx, w, new(last.Add(limitrecovery.Stagger)))
	}
	text := limitrecovery.ContinueText(moved)
	if facts.Parked != nil {
		if s.cfg.Pressured != nil {
			if pressured, err := s.cfg.Pressured(ctx); err == nil && pressured {
				s.cfg.Logger.Info("usage limit: not waking under memory pressure", "session", rec.ID)
				return s.waitAt(ctx, w, new(now.Add(retryAfter)))
			}
		}
		woken, err := s.cfg.Sessions.WakeParkedForNudge(ctx, rec.ID, text)
		if err != nil || !woken {
			return s.retry(ctx, w, "wake", err)
		}
	} else if err := s.cfg.Sessions.Send(ctx, rec.ID, text, nil); err != nil {
		// A draft on screen refuses the send without writing it.
		return s.retry(ctx, w, "send", err)
	}
	s.mu.Lock()
	s.lastContinue[account] = now
	s.mu.Unlock()
	s.cfg.Logger.Info("usage limit: continued", "session", rec.ID, "moved", moved)
	return s.cfg.Store.PutLimitWait(ctx, limitrecovery.Continued(w, now))
}

func (s *Service) retry(ctx context.Context, w domain.LimitWait, what string, cause error) error {
	s.cfg.Logger.Info("usage limit: continue not delivered; trying again", "session", w.SessionID, "step", what, "err", cause)
	w.Checks++
	if w.Checks >= limitrecovery.MaxChecks {
		return s.stop(ctx, w, "the continue could not be delivered")
	}
	if w.Phase == domain.LimitWaitMoving {
		w.Phase = domain.LimitWaitWaiting
	}
	return s.waitAt(ctx, w, new(s.cfg.Clock().Add(retryAfter)))
}

// waitFor waits for reset, staggered after the sessions this pass already
// set waiting on the same account.
func (s *Service) waitFor(ctx context.Context, w domain.LimitWait, reset *time.Time, p *pass) error {
	at := limitrecovery.ResumeAt(reset, p.waiting[w.AccountID], s.cfg.Clock())
	p.waiting[w.AccountID]++
	return s.waitAt(ctx, w, &at)
}

func (s *Service) waitAt(ctx context.Context, w domain.LimitWait, at *time.Time) error {
	w.Phase, w.ResumeAt, w.UpdatedAt = domain.LimitWaitWaiting, at, s.cfg.Clock()
	w.Automatic = s.cfg.Enabled(ctx)
	return s.cfg.Store.PutLimitWait(ctx, w)
}

func (s *Service) stop(ctx context.Context, w domain.LimitWait, reason string) error {
	s.cfg.Logger.Info("usage limit: recovery stopped", "session", w.SessionID, "reason", reason)
	return s.cfg.Store.PutLimitWait(ctx, limitrecovery.Stopped(w, reason, s.cfg.Clock()))
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func laterPtr(a, b *time.Time) *time.Time {
	switch {
	case a == nil:
		return b
	case b == nil || a.After(*b):
		return a
	}
	return b
}
