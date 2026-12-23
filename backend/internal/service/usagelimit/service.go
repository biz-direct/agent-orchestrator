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
	// PutLimitWait stores a newly recorded limit, whatever is stored.
	PutLimitWait(context.Context, domain.LimitWait) error
	// UpdateLimitWait stores w only while the row is still at revision;
	// false when it changed and nothing was written.
	UpdateLimitWait(ctx context.Context, w domain.LimitWait, revision int64) (bool, error)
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
	// HandoffOutlook picks the account of the session's agent with the most
	// room, never one in avoid, an API key or a metered plan, and says when
	// one without room gets it back. Readings younger than maxAge are reused.
	HandoffOutlook(ctx context.Context, id domain.SessionID, harness domain.AgentHarness, model string, avoid []string, extra map[string]int, maxAge time.Duration) (domain.HandoffOutlook, error)
}

// Sessions moves and messages sessions.
type Sessions interface {
	StartAccountTransition(context.Context, domain.SessionID, string, domain.SessionInterfaceTransitionPolicy) (domain.SessionInterfaceTransition, error)
	// Send types a message into the session. It refuses, without writing, a
	// session whose composer holds a draft.
	Send(ctx context.Context, id domain.SessionID, message string, attachment *ports.SpawnAttachment) error
	// WakeParkedForNudge resumes a parked session on its conversation and
	// delivers msg; false when it is not parked. A failed wake keeps no msg.
	WakeParkedForNudge(ctx context.Context, id domain.SessionID, msg string) (bool, error)
	// Wake resumes a parked session on its conversation without a message.
	Wake(ctx context.Context, id domain.SessionID) (domain.SessionRecord, error)
	// ComposerReadyForAutomaticInput reports whether the session's screen
	// shows its agent idle at an empty composer, so typed text and Enter can
	// only become a prompt and never pick a menu option.
	ComposerReadyForAutomaticInput(ctx context.Context, id domain.SessionID) (bool, error)
}

// StopNotice is a stop the user is told about: AO gave up continuing the
// session on its own for Reason, and a person has to act.
type StopNotice struct {
	Session domain.SessionRecord
	Wait    domain.LimitWait
	Reason  string
}

// Config wires the recovery.
type Config struct {
	Store    Store
	Accounts Accounts
	Sessions Sessions
	// Enabled is the account-handoff setting for a session. Off, AO records
	// the limit and shows the reset but moves and continues nothing.
	Enabled func(context.Context, domain.SessionID) bool
	// Pressured reports critical memory pressure; a parked session is not
	// woken under it.
	Pressured func(context.Context) (bool, error)
	// Notify tells the user about a stop a person has to act on, once per
	// stop. A stop because a person acted, or the session ended or was done,
	// is not notified.
	Notify func(context.Context, StopNotice)
	// Pacer spaces automatic starts on one account, shared with queued
	// starts; nil gets its own.
	Pacer  *limitrecovery.Pacer
	Clock  func() time.Time
	Logger *slog.Logger
}

// Service is the usage-limit recovery.
type Service struct {
	cfg  Config
	wake chan struct{}

	mu       sync.Mutex
	sweeping bool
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
		cfg.Enabled = func(context.Context, domain.SessionID) bool { return false }
	}
	if cfg.Pacer == nil {
		cfg.Pacer = limitrecovery.NewPacer()
	}
	return &Service{cfg: cfg, wake: make(chan struct{}, 1)}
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
	// Read, decide and write in one revision: a sweep step writing the same
	// row meanwhile (a continue being typed) makes it read again, so the
	// decision always sees the latest attempt.
	var w domain.LimitWait
	for attempt := 0; ; attempt++ {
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
		w = limitrecovery.Record(previous, rec.ID, rec.Harness, rec.Metadata.RuntimeLaunchID, "", message, at, reset, now)
		written := true
		if found && attempt < recordAttempts-1 {
			written, err = s.cfg.Store.UpdateLimitWait(ctx, w, prev.Revision)
		} else {
			err = s.cfg.Store.PutLimitWait(ctx, w)
		}
		if err != nil {
			s.cfg.Logger.Warn("usage limit: record wait", "session", rec.ID, "err", err)
			return
		}
		if written {
			break
		}
	}
	if w.Phase == domain.LimitWaitStopped {
		s.notify(ctx, rec, w)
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
	now := s.cfg.Clock()
	for _, w := range waits {
		// A move still running counts on its target, like a live worker there.
		if w.Phase == domain.LimitWaitMoving && w.TargetAccountID != "" {
			pass.moves[w.TargetAccountID]++
		}
		// Resumed workers go first: a queued start on an account a due
		// worker continues on waits one stagger for it.
		if account := limitrecovery.ContinueAccount(w); account != "" && limitrecovery.ResumeDue(w, now) {
			s.cfg.Pacer.Hold(account, now.Add(limitrecovery.Stagger))
		}
	}
	var errs []error
	for _, w := range waits {
		if ctx.Err() != nil {
			break
		}
		stepCtx, cancel := context.WithTimeout(ctx, stepBudget)
		err := s.step(stepCtx, w, pass)
		cancel()
		if errors.Is(err, errRowChanged) {
			s.cfg.Logger.Info("usage limit: a new limit was recorded during the step; the next pass reads it", "session", w.SessionID)
			continue
		}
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
	if w.ContinuingAt != nil {
		// A continue was being typed when the daemon stopped: the session's
		// own activity says whether it got it, so it is never typed twice.
		facts, err := s.facts(ctx, w, rec, found)
		if err != nil {
			return err
		}
		if limitrecovery.Delivered(w, facts) {
			s.cfg.Logger.Info("usage limit: continue delivered before a restart", "session", w.SessionID)
			done := limitrecovery.Continued(w, *w.ContinuingAt)
			return s.save(ctx, &done)
		}
		// Not delivered: clear the attempt now, so activity long after it
		// is never taken for its delivery.
		w.ContinuingAt = nil
		if err := s.save(ctx, &w); err != nil {
			return err
		}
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
			return s.stop(ctx, w, reason, false, rec)
		}
		return nil
	}
	switch w.Phase {
	case domain.LimitWaitPending:
		return s.confirm(ctx, w, rec, facts, p)
	case domain.LimitWaitWaiting:
		now := s.cfg.Clock()
		if w.ResumeAt != nil && now.Before(*w.ResumeAt) {
			if w.LookAt != nil && !now.Before(*w.LookAt) {
				return s.look(ctx, w, rec, facts, p)
			}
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
		Terminal:       domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeTUI,
		LaunchID:       rec.Metadata.RuntimeLaunchID,
		State:          rec.Activity.State,
		LastInputAt:    later(rec.Metadata.LatestUserPromptAt, rec.Metadata.LatestInteractionAt),
		LastActivityAt: rec.Activity.LastActivityAt,
		Now:            s.cfg.Clock(),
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
func (s *Service) confirm(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, facts limitrecovery.Session, p *pass) error {
	if accountID, err := s.cfg.Accounts.SessionAccountID(ctx, rec.ID, rec.Harness); err == nil && accountID != "" {
		w.AccountID = accountID
	}
	usedUp, reset, known := s.read(ctx, rec)
	switch {
	case known && usedUp:
		w.ResetsAt = cmp.Or(reset, w.ResetsAt)
		return s.moveOrWait(ctx, w, rec, facts, p)
	case known:
		// Room already: the window reset between the limit and this read.
		// Continue after ResetSlack, unless the message named a later reset.
		at := s.cfg.Clock().Add(limitrecovery.ResetSlack)
		return s.waitAt(ctx, w, laterPtr(w.ResetsAt, &at), nil)
	}
	return s.waitFor(ctx, w, w.ResetsAt, nil, p)
}

// recheck runs at ResumeAt: the account has room again, another account has
// room now, or AO waits once more.
func (s *Service) recheck(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, facts limitrecovery.Session, p *pass) error {
	usedUp, reset, known := s.read(ctx, rec)
	now := s.cfg.Clock()
	if known && usedUp {
		w.Checks++
		if w.Checks >= limitrecovery.MaxChecks {
			return s.stop(ctx, w, "the account stayed used up for about a day after its reset", true, rec)
		}
		w.ResetsAt = cmp.Or(reset, w.ResetsAt)
		return s.moveOrWait(ctx, w, rec, facts, p)
	}
	if !known && w.ResetsAt != nil && w.ResetsAt.After(now) {
		return s.waitFor(ctx, w, w.ResetsAt, w.LookAt, p)
	}
	// Room, or no reading but the reset has passed: continue. A limit that
	// comes straight back stops the recovery (limitrecovery.QuickReturn). A
	// move that committed but could not continue at once (a draft on
	// screen) is still told it moved.
	return s.continueSession(ctx, w, rec, facts, w.MovedAt != nil && w.TargetAccountID != "")
}

// moveOrWait moves the session to an account with room, or waits for its
// own account's reset and looks again before it when another account may get
// room first, or when a move had to wait.
func (s *Service) moveOrWait(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, facts limitrecovery.Session, p *pass) error {
	res, look, err := s.tryMove(ctx, &w, rec, facts, p)
	if err != nil || res == moveStarted {
		return err
	}
	return s.waitFor(ctx, w, w.ResetsAt, look, p)
}

// look runs at LookAt, before the session's own reset: another account may
// have room now. It does not count as a check of the session's own account.
func (s *Service) look(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, facts limitrecovery.Session, p *pass) error {
	res, look, err := s.tryMove(ctx, &w, rec, facts, p)
	if err != nil || res == moveStarted {
		return err
	}
	w.LookAt, w.UpdatedAt = look, s.cfg.Clock()
	return s.save(ctx, &w)
}

// read reads the session's account now, for the windows its model draws on.
// known is false when the read failed.
func (s *Service) read(ctx context.Context, rec domain.SessionRecord) (usedUp bool, reset *time.Time, known bool) {
	_, limits, err := s.cfg.Accounts.SessionLimits(ctx, rec.ID, rec.Harness, true)
	if err != nil {
		s.cfg.Logger.Info("usage limit: account not read", "session", rec.ID, "err", err)
		return false, nil, false
	}
	provider, _ := domain.AgentAccountProviderFor(rec.Harness)
	reset, usedUp, known = limitrecovery.UsedUpUntil(&limits, provider, rec.Metadata.Model, s.cfg.Clock())
	return usedUp, reset, known
}

// moveResult is what tryMove did.
type moveResult int

const (
	// moveNone: no move now. look says when to look again, nil for not
	// before the session's own reset.
	moveNone moveResult = iota
	// moveStarted: the move runs and the wait was written.
	moveStarted
)

// tryMove starts an account move when the handoff setting is on, the cap
// allows another continue, and an account of the same agent has room. A
// session AO parked is woken first and moved on a later pass. A move that
// cannot start now (this pass started enough, the start failed, memory
// pressure) is looked at again soon; one with no target, when the outlook
// says room may come.
func (s *Service) tryMove(ctx context.Context, w *domain.LimitWait, rec domain.SessionRecord, facts limitrecovery.Session, p *pass) (moveResult, *time.Time, error) {
	now := s.cfg.Clock()
	if !s.cfg.Enabled(ctx, rec.ID) || limitrecovery.CapReached(*w, now) || w.MoveTries >= limitrecovery.MaxMoveTries {
		return moveNone, nil, nil
	}
	if p.started >= movesPerPass {
		return moveNone, &now, nil // the next pass
	}
	outlook, err := s.cfg.Accounts.HandoffOutlook(ctx, rec.ID, rec.Harness, rec.Metadata.Model, limitrecovery.Avoid(*w, now), p.moves, limitrecovery.LookAge)
	if err != nil {
		s.cfg.Logger.Info("usage limit: no move target", "session", rec.ID, "err", err)
		outlook = domain.HandoffOutlook{Unknown: true}
	}
	if outlook.Target == "" {
		return moveNone, limitrecovery.NextLook(*w, outlook, w.ResetsAt, now), nil
	}
	retry := now.Add(limitrecovery.MoveRetry)
	if facts.Parked != nil {
		// A parked session's agent is stopped: wake it on its conversation,
		// with no message, and move it once it runs.
		if s.pressured(ctx) {
			return moveNone, &retry, nil
		}
		woken, err := s.cfg.Sessions.Wake(ctx, rec.ID)
		if err != nil {
			s.cfg.Logger.Warn("usage limit: parked session not woken to move", "session", rec.ID, "err", err)
			return moveNone, failedMove(w, retry), nil
		}
		p.started++
		after := s.cfg.Clock()
		w.LaunchID, w.WokenAt = woken.Metadata.RuntimeLaunchID, &after
		s.cfg.Logger.Info("usage limit: woke the parked session to move it", "session", rec.ID, "to", outlook.Target)
		return moveNone, &after, nil
	}
	if !s.cfg.Enabled(ctx, rec.ID) {
		return moveNone, nil, nil
	}
	transition, err := s.cfg.Sessions.StartAccountTransition(ctx, rec.ID, outlook.Target, domain.SessionInterfaceTransitionDrain)
	if err != nil {
		s.cfg.Logger.Warn("usage limit: move not started", "session", rec.ID, "target", outlook.Target, "err", err)
		return moveNone, failedMove(w, retry), nil
	}
	p.started++
	p.moves[outlook.Target]++
	w.Phase, w.TransitionID, w.TargetAccountID, w.Automatic = domain.LimitWaitMoving, transition.ID, outlook.Target, true
	w.ResumeAt, w.LookAt, w.UpdatedAt = nil, nil, s.cfg.Clock()
	s.cfg.Logger.Info("usage limit: moving", "session", rec.ID, "from", w.AccountID, "to", outlook.Target)
	if err := s.save(ctx, w); !errors.Is(err, errRowChanged) {
		return moveStarted, nil, err
	}
	return moveStarted, nil, s.adoptMove(ctx, *w)
}

// adoptMove hands a move that started to the limit recorded while it was
// being started, so its commit is followed by a continue under the new
// limit's own rules (quick return, cap). A new limit that already stopped
// keeps its stop.
func (s *Service) adoptMove(ctx context.Context, moving domain.LimitWait) error {
	latest, found, err := s.cfg.Store.GetLimitWait(ctx, moving.SessionID)
	if err != nil || !found {
		return err
	}
	if !latest.Phase.Active() || latest.Phase == domain.LimitWaitMoving {
		return errRowChanged
	}
	latest.Phase, latest.TransitionID, latest.TargetAccountID, latest.Automatic = domain.LimitWaitMoving, moving.TransitionID, moving.TargetAccountID, true
	latest.ResumeAt, latest.LookAt, latest.UpdatedAt = nil, nil, s.cfg.Clock()
	s.cfg.Logger.Info("usage limit: a new limit adopted the running move", "session", moving.SessionID, "to", moving.TargetAccountID)
	return s.save(ctx, &latest)
}

// failedMove counts a move that did not start and says when to try again:
// at retry, or, after MaxMoveTries, not before the session's own reset.
func failedMove(w *domain.LimitWait, retry time.Time) *time.Time {
	w.MoveTries++
	if w.MoveTries >= limitrecovery.MaxMoveTries {
		return nil
	}
	return &retry
}

func (s *Service) pressured(ctx context.Context) bool {
	if s.cfg.Pressured == nil {
		return false
	}
	pressured, err := s.cfg.Pressured(ctx)
	return err == nil && pressured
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
		s.cfg.Logger.Info("usage limit: move did not commit; waiting for the reset and trying again", "session", w.SessionID)
		w.Phase, w.TransitionID, w.TargetAccountID = domain.LimitWaitWaiting, "", ""
		w.LaunchID = rec.Metadata.RuntimeLaunchID // a rollback restarts the old account
		look := failedMove(&w, s.cfg.Clock().Add(limitrecovery.MoveRetry))
		return s.waitFor(ctx, w, w.ResetsAt, look, p)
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
			return s.stop(ctx, w, reason, false, rec)
		}
		return s.waitAt(ctx, w, new(now.Add(retryAfter)), nil)
	}
	return s.continueSession(ctx, w, rec, facts, true)
}

// continueSession tells the session to continue: it types the message into a
// running session whose screen shows a plain empty composer, or wakes one AO
// parked while it waited and delivers it. The attempt is recorded before it
// is made, so a restart never types it twice.
func (s *Service) continueSession(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, facts limitrecovery.Session, moved bool) error {
	now := s.cfg.Clock()
	if !s.cfg.Enabled(ctx, rec.ID) {
		return s.stop(ctx, w, "automatic account handoff is off", false, rec)
	}
	if limitrecovery.CapReached(w, now) {
		return s.stop(ctx, w, "it was continued automatically 6 times in the last 24 hours", true, rec)
	}
	// The account the session continues on: the move's target, or its own.
	account := w.AccountID
	if moved {
		account = cmp.Or(w.TargetAccountID, w.AccountID)
	}
	if next := s.cfg.Pacer.NextFor(account, true, now); next.After(now) {
		// Queued starts on this account wait for this worker.
		s.cfg.Pacer.Hold(account, next.Add(limitrecovery.Stagger))
		return s.waitAt(ctx, w, &next, nil)
	}
	text := limitrecovery.ContinueText(moved)
	if facts.Parked != nil {
		if s.pressured(ctx) {
			s.cfg.Logger.Info("usage limit: not waking under memory pressure", "session", rec.ID)
			return s.waitAt(ctx, w, new(now.Add(retryAfter)), nil)
		}
		if err := s.markContinuing(ctx, &w, now); err != nil {
			return err
		}
		woken, err := s.cfg.Sessions.WakeParkedForNudge(ctx, rec.ID, text)
		if err != nil || !woken {
			return s.retry(ctx, w, rec, "wake", err)
		}
	} else {
		// Enter at a menu picks its option (an upgrade, paid extra usage,
		// another model): type only at a plain empty composer.
		ready, err := s.cfg.Sessions.ComposerReadyForAutomaticInput(ctx, rec.ID)
		if err != nil || !ready {
			return s.retry(ctx, w, rec, "composer", err)
		}
		if err := s.markContinuing(ctx, &w, now); err != nil {
			return err
		}
		if err := s.cfg.Sessions.Send(ctx, rec.ID, text, nil); err != nil {
			// A draft on screen refuses the send without writing it.
			return s.retry(ctx, w, rec, "send", err)
		}
	}
	s.cfg.Pacer.Started(account, now)
	done := limitrecovery.Continued(w, now)
	if err := s.save(ctx, &done); err != nil {
		if errors.Is(err, errRowChanged) {
			// A new limit was recorded while the continue was typed. It
			// counted this continue (ContinuingAt) and stands; a quick
			// return there stopped and notified.
			s.cfg.Logger.Info("usage limit: a new limit came while continuing", "session", rec.ID)
			return nil
		}
		return err
	}
	s.cfg.Logger.Info("usage limit: continued", "session", rec.ID, "moved", moved)
	return nil
}

// markContinuing records the attempt before it is made.
func (s *Service) markContinuing(ctx context.Context, w *domain.LimitWait, now time.Time) error {
	w.ContinuingAt, w.UpdatedAt = &now, now
	return s.save(ctx, w)
}

// retry tries a continue that was not delivered (a draft or a menu on screen,
// a failed send or wake) again soon, up to MaxChecks.
func (s *Service) retry(ctx context.Context, w domain.LimitWait, rec domain.SessionRecord, what string, cause error) error {
	s.cfg.Logger.Info("usage limit: continue not delivered; trying again", "session", w.SessionID, "step", what, "err", cause)
	w.ContinuingAt = nil
	w.Checks++
	if w.Checks >= limitrecovery.MaxChecks {
		return s.stop(ctx, w, "the continue could not be delivered: the session's screen never showed a plain empty prompt", true, rec)
	}
	if w.Phase == domain.LimitWaitMoving {
		w.Phase = domain.LimitWaitWaiting
	}
	return s.waitAt(ctx, w, new(s.cfg.Clock().Add(retryAfter)), nil)
}

// waitFor waits for reset, staggered after the sessions this pass already
// set waiting on the same account, and looks for another account at look.
func (s *Service) waitFor(ctx context.Context, w domain.LimitWait, reset, look *time.Time, p *pass) error {
	at := limitrecovery.ResumeAt(reset, p.waiting[w.AccountID], s.cfg.Clock())
	p.waiting[w.AccountID]++
	if look != nil && !look.Before(at) {
		look = nil
	}
	return s.waitAt(ctx, w, &at, look)
}

func (s *Service) waitAt(ctx context.Context, w domain.LimitWait, at, look *time.Time) error {
	w.Phase, w.ResumeAt, w.LookAt, w.UpdatedAt = domain.LimitWaitWaiting, at, look, s.cfg.Clock()
	w.Automatic = s.cfg.Enabled(ctx, w.SessionID)
	return s.save(ctx, &w)
}

// stop ends the recovery for reason, telling the user when notify is set: a
// person has to act on it.
func (s *Service) stop(ctx context.Context, w domain.LimitWait, reason string, notify bool, rec domain.SessionRecord) error {
	s.cfg.Logger.Info("usage limit: recovery stopped", "session", w.SessionID, "reason", reason)
	w = limitrecovery.Stopped(w, reason, s.cfg.Clock())
	if err := s.save(ctx, &w); err != nil {
		return err
	}
	if notify {
		s.notify(ctx, rec, w)
	}
	return nil
}

// recordAttempts bounds the reads RecordUsageLimit makes while the sweep
// keeps writing the row; the last one writes whatever is stored.
const recordAttempts = 3

// errRowChanged is a sweep write refused because a new limit was recorded
// since the sweep read the row. The step is dropped; the next pass reads
// the new row.
var errRowChanged = errors.New("usage limit: the wait changed since it was read")

// save writes w only if its row is still the one the sweep read, and moves
// w to the revision it wrote.
func (s *Service) save(ctx context.Context, w *domain.LimitWait) error {
	ok, err := s.cfg.Store.UpdateLimitWait(ctx, *w, w.Revision)
	if err != nil {
		return err
	}
	if !ok {
		return errRowChanged
	}
	w.Revision++
	return nil
}

func (s *Service) notify(ctx context.Context, rec domain.SessionRecord, w domain.LimitWait) {
	if s.cfg.Notify != nil {
		s.cfg.Notify(ctx, StopNotice{Session: rec, Wait: w, Reason: w.StopReason})
	}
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
