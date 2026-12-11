package sessionmanager

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// parkWakeReadyLimit bounds how long a woken terminal may take to accept input.
var parkWakeReadyLimit = time.Minute

// parkWakeResumeBudget bounds how long a nudge wake may take to start the
// agent again; the wait for input then has parkWakeReadyLimit on top.
var parkWakeResumeBudget = 2 * time.Minute

var (
	// ErrParkingUnsupported reports a store that cannot keep parked facts.
	ErrParkingUnsupported = errors.New("parking is not supported by this build")
	// ErrNotParkable reports a session kind AO never parks.
	ErrNotParkable = errors.New("only worker sessions can be parked")
	// ErrAlreadyParked reports a session that is parked already.
	ErrAlreadyParked = errors.New("session is already parked")
	// ErrNotParked reports a wake of a session that is not parked.
	ErrNotParked = errors.New("session is not parked")
	// ErrWakeFailed reports a parked session whose exact conversation could
	// not be resumed. It stays parked and any message is kept for a retry.
	ErrWakeFailed = errors.New("could not resume the parked session's conversation")
	// errWakeInterrupted reports a scheduled wake cut short by a daemon
	// shutdown. The session keeps its wake time and is not marked failed.
	errWakeInterrupted = errors.New("scheduled wake interrupted by shutdown")
	// ErrWakeAtNotFuture reports a wake time that is not in the future.
	ErrWakeAtNotFuture = errors.New("the wake time must be in the future")
)

// ParkRefusedError says why a session may not be stopped and resumed now.
type ParkRefusedError struct {
	Reason domain.SessionWaitReason
}

func (e *ParkRefusedError) Error() string {
	return "session cannot be parked now: " + string(e.Reason)
}

type parkingStore interface {
	GetSessionParking(context.Context, domain.SessionID) (domain.SessionParking, bool, error)
	ParkSession(context.Context, domain.SessionID, domain.SessionParking) (bool, error)
	SetSessionParkingWakeFailed(ctx context.Context, id domain.SessionID, at time.Time, reason, launch string) error
	SetSessionParkingPendingMessages(context.Context, domain.SessionID, []string) error
	SetSessionParkingWakeAt(ctx context.Context, id domain.SessionID, wakeAt *time.Time, note string) error
	SetSessionParkingLaunch(ctx context.Context, id domain.SessionID, launch string) error
	ListSessionParkings(context.Context) (map[domain.SessionID]domain.SessionParking, error)
	ClearSessionParking(context.Context, domain.SessionID) error
}

// parkLocks serializes park, wake and wake-on-send for one session.
type parkLocks struct {
	mu    sync.Mutex
	locks map[domain.SessionID]*sync.Mutex
}

func (p *parkLocks) lock(id domain.SessionID) func() {
	p.mu.Lock()
	if p.locks == nil {
		p.locks = make(map[domain.SessionID]*sync.Mutex)
	}
	l := p.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		p.locks[id] = l
	}
	p.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (m *Manager) parkingStore() (parkingStore, bool) {
	ps, ok := m.store.(parkingStore)
	return ps, ok
}

// currentParking returns rec's parked fact when it still applies to rec.
func (m *Manager) currentParking(ctx context.Context, rec domain.SessionRecord) (domain.SessionParking, bool, error) {
	ps, ok := m.parkingStore()
	if !ok {
		return domain.SessionParking{}, false, nil
	}
	fact, found, err := ps.GetSessionParking(ctx, rec.ID)
	if err != nil || !found || !fact.AppliesTo(rec) {
		return domain.SessionParking{}, false, err
	}
	return fact, true, nil
}

// Park stops a worker's agent on purpose, keeping its worktree, terminal and
// native conversation, and records it as parked. A session that may not be
// stopped and resumed now is refused with the wait reason and left untouched.
func (m *Manager) Park(ctx context.Context, id domain.SessionID, reason domain.ParkReason, note string) (domain.SessionRecord, error) {
	return m.park(ctx, id, reason, note, nil, nil)
}

// ParkUntil parks a worker like Park and has the wake sweep wake it at
// wakeAt and deliver note as its first message. A worker that is parked
// already keeps its parked fact and gets the new wake time, and the new note
// when one is given.
func (m *Manager) ParkUntil(ctx context.Context, id domain.SessionID, reason domain.ParkReason, note string, wakeAt time.Time) (domain.SessionRecord, error) {
	if !wakeAt.After(m.clock()) {
		return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, ErrWakeAtNotFuture)
	}
	wakeAt = wakeAt.UTC()
	return m.park(ctx, id, reason, note, &wakeAt, nil)
}

// park is Park with an optional wake time, and admit, when set, asked under
// the park lock whether the session as it reads now may still be parked;
// false refuses with errParkNotAdmitted.
func (m *Manager) park(ctx context.Context, id domain.SessionID, reason domain.ParkReason, note string, wakeAt *time.Time, admit func(domain.SessionRecord) bool) (domain.SessionRecord, error) {
	ps, ok := m.parkingStore()
	if !ok {
		return domain.SessionRecord{}, ErrParkingUnsupported
	}
	defer m.parks.lock(id)()
	rec, err := m.getRecord(ctx, id)
	if err != nil {
		return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, err)
	}
	if admit != nil && !admit(rec) {
		return domain.SessionRecord{}, errParkNotAdmitted
	}
	if rec.IsTerminated {
		return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, ErrTerminated)
	}
	if rec.Kind != domain.KindWorker {
		return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, ErrNotParkable)
	}
	if fact, parked, err := m.currentParking(ctx, rec); err != nil {
		return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, err)
	} else if parked && wakeAt == nil {
		return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, ErrAlreadyParked)
	} else if parked {
		if note = strings.TrimSpace(note); note == "" {
			note = fact.Note
		}
		if err := ps.SetSessionParkingWakeAt(ctx, id, wakeAt, note); err != nil {
			return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, err)
		}
		return rec, nil
	}
	if rec.Activity.State == domain.ActivityExited {
		return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, ErrAgentExited)
	}
	if rec.HibernatedAt == nil {
		if wait, busy := m.stopResumeBlocker(ctx, rec); busy {
			return domain.SessionRecord{}, &ParkRefusedError{Reason: wait}
		}
		if err := m.stopForPark(ctx, rec); err != nil {
			return domain.SessionRecord{}, err
		}
	}
	stopped, err := m.getRecord(ctx, id)
	if err != nil {
		return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, err)
	}
	parking := domain.SessionParking{
		ParkedAt: m.clock().UTC(),
		Reason:   reason,
		Note:     strings.TrimSpace(note),
		Launch:   domain.ParkingLaunch(stopped),
		WakeAt:   wakeAt,
	}
	if _, err := ps.ParkSession(ctx, id, parking); err != nil {
		return domain.SessionRecord{}, errors.Errorf("park %s: %w", id, err)
	}
	return stopped, nil
}

// stopForPark stops rec's agent the way a harness update stops it: Chat
// through the hibernation stop, a terminal as ExitAgent stops it, with its
// input held until the wake.
func (m *Manager) stopForPark(ctx context.Context, rec domain.SessionRecord) error {
	if err := m.beginAgentOperation(ctx, rec.ID, agentOperationExit); err != nil {
		if errors.Is(err, errAgentOperationInProgress) {
			err = ErrOperationInProgress
		}
		return errors.Errorf("park %s: %w", rec.ID, err)
	}
	defer m.endAgentOperation(rec.ID, agentOperationExit)
	if active, err := m.hasActiveInterfaceTransition(ctx, rec.ID); err != nil || active {
		return errors.Errorf("park %s: %w", rec.ID, errors.Join(err, ErrInterfaceTransitionInProgress))
	}
	if domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat {
		hibernator, ok := m.chat.(ChatUpdateHibernator)
		if !ok {
			return errors.Errorf("park %s: %w", rec.ID, ErrInterfaceHandoffUnsupported)
		}
		stopped, err := hibernator.HibernateChatForUpdate(ctx, rec.ID)
		if err != nil {
			return errors.Errorf("park %s: %w", rec.ID, err)
		}
		if !stopped {
			return &ParkRefusedError{Reason: domain.SessionWaitWorking}
		}
		return nil
	}
	lastInputAt, releaseInput := m.beginTerminalInputDrain(rec)
	current, err := m.getRecord(ctx, rec.ID)
	if err == nil {
		if current.Metadata.RuntimeLaunchID != rec.Metadata.RuntimeLaunchID || !m.terminalIdleForRestart(ctx, current, lastInputAt) {
			err = &ParkRefusedError{Reason: domain.SessionWaitWorking}
		} else if wait, busy := m.stopResumeBlocker(ctx, current); busy {
			err = &ParkRefusedError{Reason: wait}
		}
	}
	if err == nil {
		err = m.releaseTerminalRuntime(ctx, current)
	}
	if err == nil {
		err = m.stopSourceControllerConclusive(current)
	}
	if err != nil {
		if releaseInput != nil {
			releaseInput()
		}
		var refused *ParkRefusedError
		if errors.As(err, &refused) {
			return err
		}
		return errors.Errorf("park %s: %w", rec.ID, err)
	}
	if releaseInput != nil {
		m.updateStops.hold(rec.ID, releaseInput)
	}
	if err := m.recordAgentExited(ctx, current); err != nil {
		return errors.Errorf("park %s: record exit: %w", rec.ID, err)
	}
	return nil
}

// IsParked reports whether the session is parked now.
func (m *Manager) IsParked(ctx context.Context, id domain.SessionID) (bool, error) {
	rec, err := m.getRecord(ctx, id)
	if err != nil {
		return false, err
	}
	_, parked, err := m.currentParking(ctx, rec)
	return parked, err
}

// Wake resumes a parked worker on its exact conversation without sending it
// a message. Messages kept from a failed wake are delivered now.
func (m *Manager) Wake(ctx context.Context, id domain.SessionID) (domain.SessionRecord, error) {
	defer m.parks.lock(id)()
	rec, err := m.getRecord(ctx, id)
	if err != nil {
		return domain.SessionRecord{}, errors.Errorf("wake %s: %w", id, err)
	}
	fact, parked, err := m.currentParking(ctx, rec)
	if err != nil {
		return domain.SessionRecord{}, errors.Errorf("wake %s: %w", id, err)
	}
	if !parked {
		return domain.SessionRecord{}, errors.Errorf("wake %s: %w", id, ErrNotParked)
	}
	if err := m.wakeParked(ctx, rec, fact, nil); err != nil {
		return domain.SessionRecord{}, err
	}
	return m.getRecord(ctx, id)
}

// WakeDueParked wakes every parked session whose wake time has come, oldest
// wake time first, and delivers its note. It wakes those that came due while
// the daemon was stopped as soon as it runs.
func (m *Manager) WakeDueParked(ctx context.Context) error {
	ps, ok := m.parkingStore()
	if !ok {
		return nil
	}
	all, err := ps.ListSessionParkings(ctx)
	if err != nil {
		return err
	}
	now := m.clock()
	due := make([]domain.SessionID, 0, len(all))
	for id, fact := range all {
		if fact.WakeAt != nil && !fact.WakeAt.After(now) {
			due = append(due, id)
		}
	}
	slices.SortFunc(due, func(a, b domain.SessionID) int {
		return cmp.Or(all[a].WakeAt.Compare(*all[b].WakeAt), cmp.Compare(a, b))
	})
	var errs []error
	for _, id := range due {
		if ctx.Err() != nil {
			break
		}
		if err := m.wakeDue(ctx, ps, id, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// scheduledWakeMessage is delivered by a scheduled wake of a worker parked
// without a note.
const scheduledWakeMessage = "Your scheduled wake time has come."

// wakeDue wakes id if its wake time is still due once it holds the session's
// park lock. A wake that fails keeps the note for the next wake and clears
// the wake time, so the sweep does not retry it on every pass. The wake runs
// on its own budget; a daemon shutdown during it keeps the wake time, so the
// wake fires again on the next start.
func (m *Manager) wakeDue(ctx context.Context, ps parkingStore, id domain.SessionID, now time.Time) error {
	if ctx.Err() != nil {
		return nil
	}
	defer m.parks.lock(id)()
	fact, found, err := ps.GetSessionParking(ctx, id)
	if err != nil || !found || fact.WakeAt == nil || fact.WakeAt.After(now) {
		return err
	}
	rec, err := m.getRecord(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return errors.Errorf("scheduled wake %s: %w", id, err)
	}
	// A wake interrupted after it started the agent left the fact on the
	// agent's launch: the note is still owed.
	resumedByWake := !rec.IsTerminated && fact.Launch == domain.ParkingLaunch(rec)
	if !fact.AppliesTo(rec) && !resumedByWake {
		return ps.SetSessionParkingWakeAt(ctx, id, nil, fact.Note)
	}
	text := cmp.Or(strings.TrimSpace(fact.Note), scheduledWakeMessage)
	notice := fact
	notice.Note = ""
	wakeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), parkWakeResumeBudget+parkWakeReadyLimit)
	defer cancel()
	wakeErr := m.wakeParked(wakeCtx, rec, notice, &parkedDelivery{
		text: text, options: ports.MessageDeliveryOptions{InteractionAt: m.clock()},
		retried: true, shutdown: ctx,
	})
	if errors.Is(wakeErr, errWakeInterrupted) {
		m.logger.Info("scheduled wake interrupted by shutdown; it fires again on the next start", "sessionID", id)
		return nil
	}
	if wakeErr != nil && !errors.Is(wakeErr, ErrDeliveryUnconfirmed) {
		if keepErr := ps.SetSessionParkingPendingMessages(context.WithoutCancel(ctx), id, append(m.keptMessages(ctx, ps, id), text)); keepErr != nil {
			wakeErr = errors.Join(wakeErr, keepErr)
		}
		clearErr := ps.SetSessionParkingWakeAt(context.WithoutCancel(ctx), id, nil, fact.Note)
		return errors.Join(wakeErr, clearErr)
	}
	return nil
}

// parkedDelivery is the message whose delivery wakes a parked session.
type parkedDelivery struct {
	text            string
	clientMessageID string
	options         ports.MessageDeliveryOptions
	// retried says the caller delivers text again on its next attempt, as
	// lifecycle nudges do, so a failed wake must not also keep it: the next
	// wake would deliver it twice.
	retried bool
	// shutdown, when set, is the daemon's context: a wake that fails once it
	// is done was cut short by the shutdown and is not recorded as failed.
	shutdown context.Context
}

// WakeParkedForNudge wakes a parked worker for a lifecycle nudge (CI failure,
// review comments, a merge conflict, a review notice) and delivers msg,
// preceded by the resume notice. It reports false, with nothing done, when the
// session is not parked. A failed wake leaves the session parked and marked
// as needing attention but does not keep msg, because lifecycle retries the
// nudge on its next observation. A client message id carried by ctx travels
// with the message, so a Chat relay can be settled by it.
//
// The wake runs on its own budget, not its caller's: a poll's deadline must
// not cut a slow resume short and mark the worker as failing to wake.
func (m *Manager) WakeParkedForNudge(ctx context.Context, id domain.SessionID, msg string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), parkWakeResumeBudget+parkWakeReadyLimit)
	defer cancel()
	woken, err := m.wakeForDelivery(ctx, id, parkedDelivery{
		text:            msg,
		clientMessageID: ports.ClientMessageIDFromContext(ctx),
		options:         ports.MessageDeliveryOptions{InteractionAt: m.clock()},
		retried:         true,
	})
	if err != nil && !woken {
		return false, errors.Errorf("wake %s for nudge: %w", id, err)
	}
	return woken, err
}

// wakeForDelivery wakes a parked session and delivers d to it. It reports
// false, with nothing done, when the session is not parked.
func (m *Manager) wakeForDelivery(ctx context.Context, id domain.SessionID, d parkedDelivery) (bool, error) {
	ps, ok := m.parkingStore()
	if !ok {
		return false, nil
	}
	if _, found, err := ps.GetSessionParking(ctx, id); err != nil || !found {
		return false, err
	}
	defer m.parks.lock(id)()
	rec, err := m.getRecord(ctx, id)
	if err != nil {
		return false, err
	}
	fact, parked, err := m.currentParking(ctx, rec)
	if err != nil || !parked {
		return false, err
	}
	return true, m.wakeParked(ctx, rec, fact, &d)
}

// wakeParked resumes rec natively, waits until it accepts input and delivers
// the messages kept from a failed wake and then d, the first one prefixed
// with the resume notice. The parked fact is cleared only once all of them
// are delivered. Any failure keeps the session parked, marks the wake failed
// and keeps every message not yet delivered for the next wake; AO never
// starts a fresh conversation.
func (m *Manager) wakeParked(ctx context.Context, rec domain.SessionRecord, fact domain.SessionParking, d *parkedDelivery) error {
	ps, _ := m.parkingStore()
	undelivered := func(kept []string) []string {
		out := append([]string(nil), kept...)
		if d != nil && !d.retried {
			out = append(out, d.text)
		}
		return out
	}
	fail := func(cause error, pending []string) error {
		if d != nil && d.shutdown != nil && d.shutdown.Err() != nil {
			return m.interruptWake(ctx, ps, rec, cause, pending)
		}
		return m.failWake(ctx, ps, rec, cause, pending)
	}
	if err := m.resumeParked(ctx, rec); err != nil {
		return fail(err, undelivered(fact.PendingMessages))
	}
	if d != nil && d.shutdown != nil {
		m.followWakeLaunch(ctx, ps, rec.ID)
	}
	if err := m.waitForWakeInput(ctx, rec.ID); err != nil {
		return fail(errors.Errorf("wait for input: %w", err), undelivered(fact.PendingMessages))
	}
	notice := ParkResumeNotice(fact)
	withNotice := func(text string) string {
		if notice == "" {
			return text
		}
		return notice + "\n\n" + text
	}
	// A message written to the pane is delivered even when the request gives
	// up while its submission is being confirmed, so delivery ignores the
	// caller's cancellation. A write whose submission could not be confirmed
	// counts as delivered too: keeping it would send it twice on the next
	// wake.
	deliverCtx := context.WithoutCancel(ctx)
	for i, text := range fact.PendingMessages {
		err := m.sendWithConfirmationStop(deliverCtx, rec.ID, withNotice(text), "", ports.MessageDeliveryOptions{InteractionAt: m.clock()}, nil)
		if errors.Is(err, ErrDeliveryUnconfirmed) {
			m.logger.Warn("kept message written to a woken session but its submission was not confirmed", "sessionID", rec.ID)
		} else if err != nil {
			return fail(errors.Errorf("deliver kept message: %w", err), undelivered(fact.PendingMessages[i:]))
		}
		notice = ""
	}
	var unconfirmed error
	if d != nil {
		err := m.sendWithConfirmationStop(deliverCtx, rec.ID, withNotice(d.text), d.clientMessageID, d.options, nil)
		if errors.Is(err, ErrDeliveryUnconfirmed) {
			unconfirmed = err
		} else if err != nil {
			return fail(errors.Errorf("deliver message: %w", err), undelivered(nil))
		}
	}
	if err := ps.ClearSessionParking(context.WithoutCancel(ctx), rec.ID); err != nil {
		m.logger.Warn("woke a parked session but could not clear its parked fact", "sessionID", rec.ID, "error", err)
	}
	m.recordWakeInteraction(context.WithoutCancel(ctx), rec.ID)
	// Like any send, an unconfirmed waking message is reported to its caller.
	return unconfirmed
}

type sessionInteractionRecorder interface {
	RecordSessionInteraction(ctx context.Context, id domain.SessionID, sender string, at time.Time) error
}

// recordWakeInteraction counts a wake as direction, so automatic parking
// restarts its timers: a woken worker that had reported done then follows
// the idle rule instead of being parked again after the done grace.
func (m *Manager) recordWakeInteraction(ctx context.Context, id domain.SessionID) {
	recorder, ok := m.store.(sessionInteractionRecorder)
	if !ok {
		return
	}
	if err := recorder.RecordSessionInteraction(ctx, id, "", m.clock().UTC()); err != nil {
		m.logger.Warn("woke a parked session but could not record the wake", "sessionID", id, "error", err)
	}
}

// failWake keeps rec parked after a wake failed: it marks the failure
// against the launch running now, which shows the session as needing
// attention, and keeps pending for the next wake.
func (m *Manager) failWake(ctx context.Context, ps parkingStore, rec domain.SessionRecord, cause error, pending []string) error {
	writeCtx := context.WithoutCancel(ctx)
	current, readErr := m.getRecord(writeCtx, rec.ID)
	if readErr != nil {
		current = rec
	}
	markErr := errors.Join(
		ps.SetSessionParkingWakeFailed(writeCtx, rec.ID, m.clock().UTC(), cause.Error(), domain.ParkingLaunch(current)),
		ps.SetSessionParkingPendingMessages(writeCtx, rec.ID, pending),
	)
	m.logger.Warn("could not wake a parked session; it stays parked", "sessionID", rec.ID, "error", cause)
	return errors.Errorf("wake %s: %w: %w", rec.ID, ErrWakeFailed, errors.Join(cause, markErr))
}

// interruptWake keeps rec parked as it was after a daemon shutdown cut its
// wake short: no failure is marked and pending is kept for the next wake.
func (m *Manager) interruptWake(ctx context.Context, ps parkingStore, rec domain.SessionRecord, cause error, pending []string) error {
	keepErr := ps.SetSessionParkingPendingMessages(context.WithoutCancel(ctx), rec.ID, pending)
	m.logger.Info("wake of a parked session interrupted by shutdown; it stays parked", "sessionID", rec.ID, "cause", cause)
	return errors.Errorf("wake %s: %w: %w", rec.ID, errWakeInterrupted, errors.Join(cause, keepErr))
}

// followWakeLaunch moves id's parked fact to the launch its wake just
// started, so a shutdown before the wake finishes leaves a fact that still
// names the session's agent.
func (m *Manager) followWakeLaunch(ctx context.Context, ps parkingStore, id domain.SessionID) {
	current, err := m.getRecord(ctx, id)
	if err == nil {
		err = ps.SetSessionParkingLaunch(context.WithoutCancel(ctx), id, domain.ParkingLaunch(current))
	}
	if err != nil {
		m.logger.Warn("could not move a waking session's parked fact to its new launch", "sessionID", id, "error", err)
	}
}

// keptMessages returns the messages kept on id's parked fact now.
func (m *Manager) keptMessages(ctx context.Context, ps parkingStore, id domain.SessionID) []string {
	fact, _, err := ps.GetSessionParking(context.WithoutCancel(ctx), id)
	if err != nil {
		m.logger.Warn("could not read a parked session's kept messages", "sessionID", id, "error", err)
	}
	return fact.PendingMessages
}

// resumeParked starts rec's agent again on its exact conversation. An agent
// that is already running, after a wake that failed only once it had
// started, is left as it is.
func (m *Manager) resumeParked(ctx context.Context, rec domain.SessionRecord) error {
	if domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat {
		if m.chat == nil {
			return ErrIncompleteHandle
		}
		if err := m.WakeHibernatedChat(ctx, rec.ID); err != nil {
			return err
		}
		return m.chat.DrainChatQueue(ctx, rec.ID)
	}
	defer m.updateStops.release(rec.ID)
	if rec.Activity.State != domain.ActivityExited {
		return nil
	}
	_, err := m.resumeAgentWithMode(ctx, rec.ID, true, nil)
	return err
}

// waitForWakeInput waits until a woken terminal accepts input: the session
// guard refuses a new launch until the agent's first hook has reported.
func (m *Manager) waitForWakeInput(ctx context.Context, id domain.SessionID) error {
	ctx, cancel := context.WithTimeout(ctx, parkWakeReadyLimit)
	defer cancel()
	ticker := time.NewTicker(messageDeliveryReadyPoll)
	defer ticker.Stop()
	for {
		rec, err := m.getRecord(ctx, id)
		if err != nil {
			return err
		}
		switch {
		case rec.IsTerminated:
			return ErrTerminated
		case rec.Activity.State == domain.ActivityExited:
			return ErrAgentExited
		case domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeTUI,
			!rec.FirstSignalAt.IsZero(),
			!m.harnessStartupSignalGatesInput(rec.Harness):
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// ParkResumeNotice is the one line that precedes the first message a parked
// worker receives after it wakes.
func ParkResumeNotice(fact domain.SessionParking) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[AO] You were parked at %s (reason: %s", fact.ParkedAt.UTC().Format("2006-01-02 15:04 UTC"), fact.Reason)
	if note := strings.Join(strings.Fields(fact.Note), " "); note != "" {
		fmt.Fprintf(&b, "; note: %s", note)
	}
	b.WriteString(") and have just been resumed. Processes you had started, such as dev servers and background shells, are no longer running.")
	return b.String()
}
