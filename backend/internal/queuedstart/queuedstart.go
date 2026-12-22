// Package queuedstart holds the rules for a worker start that waits until an
// account has room: when to look again, whether the start still makes sense,
// and how it ends. It is pure (now is passed in) so the local sweep and the
// server path (#257) share it.
package queuedstart

import (
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
)

const (
	// CheckEvery bounds the wait between looks for room, so an account freed
	// early (a reset credit, a session that ended) starts it soon.
	CheckEvery = 15 * time.Minute
	// ResetSlack is added to a reset before looking: a provider can report
	// the window full for a moment after its reset time.
	ResetSlack = time.Minute
	// MaxAge is how long a start may wait: a weekly reset and a day more.
	MaxAge = 8 * 24 * time.Hour
	// MaxPerProject bounds the starts one project keeps waiting.
	MaxPerProject = 20
	// StartsPerPass bounds the starts one sweep makes.
	StartsPerPass = 2
	// StartRetry is how soon a start that failed with a transient error is
	// tried again, up to MaxStartTries.
	StartRetry = time.Minute
	// MaxStartTries is how many times one start is tried before it fails.
	MaxStartTries = 2
	// Stagger is the gap between automatic starts on one account, shared
	// with the usage-limit recovery's continues (limitrecovery.Stagger).
	Stagger = limitrecovery.Stagger
)

// New is a queued start asked for at now, resetsAt the earliest reset routing
// named (nil when none is known).
func New(q domain.QueuedStart, resetsAt *time.Time, now time.Time) domain.QueuedStart {
	q.State, q.ResetsAt = domain.QueuedStartQueued, future(resetsAt, now)
	q.CreatedAt, q.UpdatedAt, q.ExpiresAt = now, now, now.Add(MaxAge)
	q.NextCheckAt = NextCheck(q.ResetsAt, now)
	q.Reason = Waiting(q.ResetsAt)
	return q
}

// NextCheck is when to look for room again: just after the earliest known
// reset, but never later than CheckEvery from now.
func NextCheck(resetsAt *time.Time, now time.Time) time.Time {
	next := now.Add(CheckEvery)
	if resetsAt != nil {
		if at := resetsAt.Add(ResetSlack); at.Before(next) {
			next = at
		}
	}
	if next.Before(now) {
		return now
	}
	return next
}

// Waiting says what the start waits for.
func Waiting(resetsAt *time.Time) string {
	if resetsAt != nil {
		return "every eligible account is used up; it starts after the first one resets"
	}
	return "every eligible account is used up; it starts when one has room"
}

// Due reports a queued start the sweep should look at now.
func Due(q domain.QueuedStart, now time.Time) bool {
	return q.State == domain.QueuedStartQueued && !now.Before(q.NextCheckAt)
}

// Expired reports a queued start that waited past its end.
func Expired(q domain.QueuedStart, now time.Time) bool {
	return q.State == domain.QueuedStartQueued && !now.Before(q.ExpiresAt)
}

// StillUsedUp is a look that found no room: routing still refuses for used-up
// accounts, and resetsAt is the earliest reset it names now. A reset that
// moved moves the next look and the time shown.
func StillUsedUp(q domain.QueuedStart, resetsAt *time.Time, now time.Time) domain.QueuedStart {
	q.ResetsAt = future(resetsAt, now)
	q.NextCheckAt, q.Reason, q.UpdatedAt = NextCheck(q.ResetsAt, now), Waiting(q.ResetsAt), now
	q.LookFailures = 0
	return q
}

// Later is a look that must wait: an account still paced, memory pressure.
func Later(q domain.QueuedStart, at, now time.Time) domain.QueuedStart {
	if at.Before(now) {
		at = now
	}
	q.NextCheckAt, q.UpdatedAt = at, now
	return q
}

// ReasonProjectRemoved is why a start whose project was removed ended.
const ReasonProjectRemoved = "its project was removed"

// Facts are what a start checks just before it is made.
type Facts struct {
	ProjectFound    bool
	ProjectArchived bool
	// IssueOpen is nil when the issue's state is not known: it does not
	// block the start.
	IssueOpen *bool
	// IssueWorker is a live worker already on the issue.
	IssueWorker domain.SessionID
	// ParentLive says the session that asked for it still runs; false with
	// a parent named means it ended.
	ParentLive bool
	// FilesKept says the files the request carries are still there.
	FilesKept bool
}

// Verdict is what a check before the start decided.
type Verdict int

// Verdicts.
const (
	// Start makes the start.
	Start Verdict = iota
	// Cancel ends it as cancelled: it no longer makes sense.
	Cancel
	// Fail ends it as failed: it cannot be made as asked.
	Fail
)

// Check decides whether the start still makes sense. reason says why not, for
// people. A start whose parent ended still starts: ParentEnded is set on the
// result and the user is told instead.
func Check(q domain.QueuedStart, f Facts) (domain.QueuedStart, Verdict, string) {
	switch {
	case !f.ProjectFound:
		return q, Cancel, ReasonProjectRemoved
	case f.ProjectArchived:
		return q, Cancel, "its project was archived"
	case f.IssueOpen != nil && !*f.IssueOpen:
		return q, Cancel, "its issue " + string(q.IssueID) + " is closed"
	case f.IssueWorker != "":
		return q, Cancel, "its issue " + string(q.IssueID) + " already has a worker (" + string(f.IssueWorker) + ")"
	case q.Files && !f.FilesKept:
		return q, Fail, "the files it was given are no longer there"
	}
	if q.ParentSessionID != "" && !f.ParentLive {
		q.ParentEnded = true
	}
	return q, Start, ""
}

// Claim marks q as being started at now.
func Claim(q domain.QueuedStart, now time.Time) domain.QueuedStart {
	q.State, q.UpdatedAt, q.LookFailures = domain.QueuedStartStarting, now, 0
	return q
}

// Started records the session q made.
func Started(q domain.QueuedStart, session domain.SessionID, now time.Time) domain.QueuedStart {
	q.State, q.SessionID, q.Reason, q.UpdatedAt = domain.QueuedStartStarted, session, "", now
	return q
}

// Requeue puts a claimed start back to wait, after a start that did not
// happen (routing refused again, or a crash before it was made).
func Requeue(q domain.QueuedStart, at, now time.Time) domain.QueuedStart {
	q.State = domain.QueuedStartQueued
	return Later(q, at, now)
}

// StartFailed handles a start that returned an error: transient ones are
// tried again StartRetry later, up to MaxStartTries; then, or for a
// permanent error, it fails with reason.
func StartFailed(q domain.QueuedStart, reason string, transient bool, now time.Time) domain.QueuedStart {
	q.StartTries++
	if transient && q.StartTries < MaxStartTries {
		q.Reason = "the start failed and is tried again: " + reason
		return Requeue(q, now.Add(StartRetry), now)
	}
	return End(q, domain.QueuedStartFailed, reason, now)
}

// Attempt is what the session a start attempt left says about it.
type Attempt int

// Attempts.
const (
	// NotMade: no session holds the attempt's request id; it waits again.
	NotMade Attempt = iota
	// Made: the session runs, or is still being set up: it started.
	Made
	// Dead: the session failed to start or ended before the start was
	// confirmed; it is not reported as started.
	Dead
)

// AttemptOf classifies the session found under an attempt's request id.
func AttemptOf(rec domain.SessionRecord, found bool) Attempt {
	switch {
	case !found:
		return NotMade
	case rec.IsTerminated || rec.ProvisionState.WithDefault() == domain.SessionProvisionFailed:
		return Dead
	}
	return Made
}

// DeadReason says why an attempt's session does not count as started.
func DeadReason(rec domain.SessionRecord) string {
	if rec.ClientRequestCommitted {
		return "the worker it started (" + string(rec.ID) + ") ended before its start was confirmed"
	}
	return "the worker it started (" + string(rec.ID) + ") stopped before it was ready"
}

// Looked is a look that asked Smart Routing: failures before it are
// forgotten, and the reason they showed with them.
func Looked(q domain.QueuedStart) domain.QueuedStart {
	if q.LookFailures >= LookFailuresShown {
		q.Reason = Waiting(q.ResetsAt)
	}
	q.LookFailures = 0
	return q
}

// OrphanHoldAge is how old kept files must be before a startup sweep may
// remove them as no queued start's: younger ones may be a start being
// queued now.
const OrphanHoldAge = 10 * time.Minute

// OrphanHold reports kept files to remove: no active queued start names
// them, and they are older than OrphanHoldAge.
func OrphanHold(active bool, writtenAt, now time.Time) bool {
	return !active && now.Sub(writtenAt) >= OrphanHoldAge
}

// LookFailuresShown is how many looks in a row may fail before the start
// says why it waits longer.
const LookFailuresShown = 3

// LookFailed is a look that could not ask Smart Routing: it tries again
// StartRetry later, and after LookFailuresShown in a row says why.
func LookFailed(q domain.QueuedStart, reason string, now time.Time) domain.QueuedStart {
	q.LookFailures++
	if q.LookFailures >= LookFailuresShown {
		q.Reason = "Smart Routing could not be asked whether an account has room (" + strings.TrimSpace(reason) + "); it keeps trying"
	}
	return Later(q, now.Add(StartRetry), now)
}

// End finishes q in state with reason.
func End(q domain.QueuedStart, state domain.QueuedStartState, reason string, now time.Time) domain.QueuedStart {
	q.State, q.Reason, q.UpdatedAt = state, strings.TrimSpace(reason), now
	return q
}

func future(at *time.Time, now time.Time) *time.Time {
	if at == nil || !at.After(now) {
		return nil
	}
	t := *at
	return &t
}
