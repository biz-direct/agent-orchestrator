// Package limitrecovery decides what AO does about a session whose turn ended
// on its account's usage limit: move it to an account of the same agent with
// room, or wait for the reset, and then tell it to continue. The rules here
// are pure: callers pass the facts and the time, so a local terminal session
// and a session on a server (#257) are judged the same way.
package limitrecovery

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const (
	// MaxContinuesPerDay caps the automatic continues of one session in any
	// 24 hours. A 5-hour window can reset four or five times a day, so a long
	// job needs more than one or two.
	MaxContinuesPerDay = 6
	// ContinueWindow is the period MaxContinuesPerDay counts over.
	ContinueWindow = 24 * time.Hour
	// QuickReturn is how soon a limit after a continue means the account had
	// no real room: AO stops instead of trying again.
	QuickReturn = 10 * time.Minute
	// RecheckEvery is how long AO waits to read the account again when it
	// knows no reset time, or the account is still used up after its reset.
	RecheckEvery = 15 * time.Minute
	// MaxChecks bounds those re-reads of one limit: about a day at the most.
	MaxChecks = 96
	// ResetSlack is waited after a reset before reading the account again, so
	// the provider has counted the reset.
	ResetSlack = time.Minute
	// Stagger spaces the continues of sessions that wait for the same account,
	// so they do not all start at once at its reset.
	Stagger = 20 * time.Second
	// UnknownResetAvoid is how long a move avoids an account left at a limit
	// whose reset is not known: the shortest usage window.
	UnknownResetAvoid = 5 * time.Hour
	// MessageCap bounds the limit message kept on a wait.
	MessageCap = 512
	// LookAge is how old a reading of another account may be and still be
	// reused when a waiting session looks for room, so the sessions waiting
	// at once share one read of each account.
	LookAge = 2 * time.Minute
	// MoveRetry is how soon a move that did not start or did not commit is
	// tried again.
	MoveRetry = time.Minute
	// MaxMoveTries bounds those moves for one limit; after them the session
	// waits for its own account's reset.
	MaxMoveTries = 3
	// WakeGrace is how long after AO woke a session to move it that it may
	// still be settling: not yet idle is no reason to stop.
	WakeGrace = 3 * time.Minute
)

// Session is what the caller knows about the session when it decides.
type Session struct {
	Found      bool
	Terminated bool
	// Terminal is true while the session runs in a terminal (not Chat).
	Terminal bool
	LaunchID string
	State    domain.ActivityState
	// LastInputAt is the newest input the session took: a prompt, a message
	// AO or a person sent, or a keystroke in its terminal.
	LastInputAt time.Time
	// ReportedDone is true when the session's latest progress report is done
	// and was filed at or after its last input, so the failed turn could only
	// be a reply to a finished task.
	ReportedDone bool
	// Parked is the reason AO has the session parked, or nil when it runs.
	Parked *domain.ParkReason
	// Transition is true while an interface or account move of the session
	// that AO's recovery did not start is running.
	Transition bool
	// LastActivityAt is the session's newest activity: a delivered prompt
	// starts a turn and moves it on.
	LastActivityAt time.Time
	// Now is when the facts were read.
	Now time.Time
}

// Hold says why AO must not move or continue the session now. An empty
// reason means it may. A permanent hold ends the recovery: the session was
// stopped, interrupted, killed, restarted or given input, is waiting for a
// decision, had reported done, or a person parked it. A hold that is not
// permanent is tried again on the next pass.
func Hold(w domain.LimitWait, s Session) (reason string, permanent bool) {
	// Input before the move AO made, or the wake it made to move the
	// session, is part of that move.
	since := w.FailedAt
	for _, at := range []*time.Time{w.MovedAt, w.WokenAt} {
		if at != nil && at.After(since) {
			since = *at
		}
	}
	switch {
	case !s.Found || s.Terminated:
		return "the session ended", true
	case !s.Terminal:
		return "the session left the terminal", true
	case s.ReportedDone:
		return "the worker had reported done", true
	case s.LastInputAt.After(since):
		return "the session got input after the limit", true
	case s.LaunchID != w.LaunchID:
		return "the agent was restarted", true
	case s.Parked != nil:
		if *s.Parked != domain.ParkReasonIdle && *s.Parked != domain.ParkReasonPressure {
			return "the session was parked by a person or after it finished", true
		}
		// Parked by AO while it waited: it is still waiting.
	case s.Transition:
		return "another move of the session is running", false
	case s.State == domain.ActivityWaitingInput || s.State == domain.ActivityBlocked:
		return "the session is waiting for a decision", true
	case s.State != domain.ActivityIdle && w.WokenAt != nil && s.Now.Sub(*w.WokenAt) < WakeGrace:
		return "the session AO woke is still starting", false
	case s.State != domain.ActivityIdle:
		return "the session is no longer idle at the limit", true
	}
	return "", false
}

// Record starts a wait for a limit that ended a turn at failedAt. prev is
// the session's previous wait, if any: its continues and the accounts it left
// at a limit carry over. A limit within QuickReturn of an automatic continue
// stops at once, since that account had no real room.
func Record(prev *domain.LimitWait, session domain.SessionID, harness domain.AgentHarness, launchID, accountID, message string, failedAt time.Time, resetsAt *time.Time, now time.Time) domain.LimitWait {
	w := domain.LimitWait{
		SessionID: session, Harness: harness, LaunchID: launchID, AccountID: accountID,
		FailedAt: failedAt, Message: capMessage(message), ResetsAt: resetsAt,
		Phase: domain.LimitWaitPending, UpdatedAt: now,
	}
	if prev == nil {
		return w
	}
	w.Continues = recent(prev.Continues, now)
	until := prev.ResetsAt
	if until == nil {
		// No reset known: avoid it for the shortest window. After that the
		// scorer still refuses it while a reading shows it used up.
		until = new(prev.FailedAt.Add(UnknownResetAvoid))
	}
	w.Left = left(append(slices.Clone(prev.Left), domain.LimitWaitAccount{ID: prev.AccountID, ResetsAt: until}), accountID, now)
	// A continue still being typed when this limit came counts as made: for
	// the cap, and as the continue the limit came straight back after.
	last := prev.ContinuingAt
	if last != nil {
		if !slices.ContainsFunc(w.Continues, last.Equal) && now.Sub(*last) < ContinueWindow {
			w.Continues = append(w.Continues, *last)
		}
	} else if prev.Phase == domain.LimitWaitContinued {
		last = prev.ContinuedAt
	}
	if last != nil && failedAt.Sub(*last) < QuickReturn {
		w.Phase = domain.LimitWaitStopped
		w.StopReason = "the usage limit came back within 10 minutes of the last automatic continue"
	}
	return w
}

// CapReached reports whether the session already had MaxContinuesPerDay
// automatic continues in the last ContinueWindow.
func CapReached(w domain.LimitWait, now time.Time) bool {
	return len(recent(w.Continues, now)) >= MaxContinuesPerDay
}

// Continued records an automatic continue at now.
func Continued(w domain.LimitWait, now time.Time) domain.LimitWait {
	w.Continues = append(recent(w.Continues, now), now)
	w.ContinuedAt = &now
	w.Phase = domain.LimitWaitContinued
	w.ResumeAt, w.LookAt, w.ContinuingAt = nil, nil, nil
	w.UpdatedAt = now
	return w
}

// Stopped ends a wait with reason.
func Stopped(w domain.LimitWait, reason string, now time.Time) domain.LimitWait {
	w.Phase = domain.LimitWaitStopped
	w.StopReason = reason
	w.ResumeAt, w.LookAt, w.ContinuingAt = nil, nil, nil
	w.UpdatedAt = now
	return w
}

// Delivered reports whether the continue AO started typing at
// w.ContinuingAt reached the session: it took input, its activity moved on
// (a delivered prompt starts a turn), or a wake gave it a new launch. A
// session that shows none of these did not get it.
func Delivered(w domain.LimitWait, s Session) bool {
	if w.ContinuingAt == nil {
		return false
	}
	at := *w.ContinuingAt
	return !s.Found || s.LastInputAt.After(at) || s.LastActivityAt.After(at) || s.LaunchID != w.LaunchID
}

// NextLook is when a session waiting until resumeAt next looks for another
// account with room: just after outlook.NextRoom, RecheckEvery
// from now while some account's usage is unknown, or when an account it left
// at an earlier limit resets, whichever comes first. Nil when none comes
// before resumeAt: its own reset comes first, and that recheck looks too.
func NextLook(w domain.LimitWait, outlook domain.HandoffOutlook, resumeAt *time.Time, now time.Time) *time.Time {
	var next *time.Time
	consider := func(at time.Time) {
		if at.After(now) && (next == nil || at.Before(*next)) {
			next = &at
		}
	}
	if outlook.NextRoom != nil {
		consider(outlook.NextRoom.Add(ResetSlack))
	}
	if outlook.Unknown {
		consider(now.Add(RecheckEvery))
	}
	for _, a := range left(w.Left, w.AccountID, now) {
		if a.ResetsAt != nil {
			consider(a.ResetsAt.Add(ResetSlack))
		}
	}
	if next == nil || resumeAt != nil && !next.Before(*resumeAt) {
		return nil
	}
	return next
}

func recent(continues []time.Time, now time.Time) []time.Time {
	var out []time.Time
	for _, at := range continues {
		if now.Sub(at) < ContinueWindow {
			out = append(out, at)
		}
	}
	return out
}

// UsedUpUntil reads limits at now for a request for model on provider. Only
// the windows that request draws on count (all of them when the model is
// unknown), and a scope the provider reports exhausted counts as used up.
// usedUp is true when one of them is at its limit; until is the latest reset
// among the windows at their limit, nil when one of them names no reset. An
// exhausted scope with no window of its own names no reset, but does not hide
// the reset of a window at its limit. A reading taken after now, or with no
// windows, proves nothing: known is false.
func UsedUpUntil(limits *domain.AgentAccountLimits, provider domain.AgentAccountProvider, model string, now time.Time) (until *time.Time, usedUp, known bool) {
	if limits == nil || len(limits.Windows) == 0 || limits.FetchedAt.IsZero() || limits.FetchedAt.After(now) {
		return nil, false, false
	}
	var latest time.Time
	noReset := false
	for _, scope := range limits.ReachedScopes {
		if (domain.AgentAccountLimitWindow{Scope: scope}).AppliesToModel(provider, model) {
			usedUp = true
		}
	}
	for _, window := range limits.Windows {
		if window.UsedPercent < 100 || !window.AppliesToModel(provider, model) {
			continue
		}
		if window.ResetsAt == nil {
			noReset = true
			usedUp = true
			continue
		}
		if !window.ResetsAt.After(now) {
			continue // reset already: the reading is about to change
		}
		usedUp = true
		if window.ResetsAt.After(latest) {
			latest = *window.ResetsAt
		}
	}
	if usedUp && !noReset && !latest.IsZero() {
		until = &latest
	}
	return until, usedUp, true
}

// ResumeAt is when to try the account again: ResetSlack after reset, or
// RecheckEvery from now when no reset is known or it already passed. The
// position of the session among those waiting for the same account adds a
// Stagger each.
func ResumeAt(reset *time.Time, position int, now time.Time) time.Time {
	at := now.Add(RecheckEvery)
	if reset != nil && reset.Add(ResetSlack).After(now) {
		at = reset.Add(ResetSlack)
	}
	return at.Add(time.Duration(max(position, 0)) * Stagger)
}

// Avoid lists the accounts a move must not go to: the one the session is on
// at its limit and those it left at an earlier limit whose reset has not come.
func Avoid(w domain.LimitWait, now time.Time) []string {
	var out []string
	if w.AccountID != "" {
		out = append(out, w.AccountID)
	}
	for _, a := range left(w.Left, "", now) {
		if !slices.Contains(out, a.ID) {
			out = append(out, a.ID)
		}
	}
	return out
}

// left keeps the accounts whose reset has not come, once each, without
// current.
func left(accounts []domain.LimitWaitAccount, current string, now time.Time) []domain.LimitWaitAccount {
	var out []domain.LimitWaitAccount
	for _, a := range accounts {
		if a.ID == "" || a.ID == current || a.ResetsAt != nil && !a.ResetsAt.After(now) ||
			slices.ContainsFunc(out, func(o domain.LimitWaitAccount) bool { return o.ID == a.ID }) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// ContinueText is the message AO sends a session it continues. It says the
// last turn was cut off, so the agent checks what that turn already did
// before it repeats any of it.
func ContinueText(moved bool) string {
	why := "the usage limit has reset"
	if moved {
		why = "Orchestrator moved this session to another account of the same agent with room"
	}
	return "Orchestrator continued this session automatically: your last turn was cut off by your account's usage limit, and " + why + ". " +
		"Part of that turn may already have run, so before you repeat anything check the current state: changed files, git status and log, " +
		"commands still running, and pull requests and their checks. Then carry on with the task from where it stopped."
}

func capMessage(message string) string {
	message = strings.TrimSpace(message)
	if len(message) <= MessageCap {
		return message
	}
	cut := message[:MessageCap]
	for cut != "" && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return strings.TrimSpace(cut) + "…"
}
