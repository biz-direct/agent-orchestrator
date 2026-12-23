package queuedstart

import (
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// ServerRetry is how soon a start on a server is tried again after the server
// could not be reached, was full, or gave no answer. Those tries are not
// counted: only a real refusal or a failed start is.
const ServerRetry = 2 * time.Minute

// UnknownResendWindow is how long a request sent to a server that cannot be
// asked about it is sent again: the shortest time that server can keep an
// ended session's request id. Past it a second worker could be made.
const UnknownResendWindow = 24 * time.Hour

// ServerStepDeadline bounds one server step, long enough for a slow clone:
// past it the outcome is unknown and follows the usual path.
const ServerStepDeadline = 30 * time.Minute

// MinCancelAge is how long after a request was sent a server's "not made and
// not in progress" proves a cancel clean: a younger request may still be on
// its way there.
const MinCancelAge = 2 * time.Minute

// ServerOutcome is what a start on a server came to.
type ServerOutcome int

// Server outcomes.
const (
	// ServerRefused proved no worker was made, and it cannot be made as
	// asked: it counts as a failed start.
	ServerRefused ServerOutcome = iota
	// ServerUnknown may have made a worker: no answer came.
	ServerUnknown
	// ServerUncertain may have made a worker: the server holds another or
	// an unfinished start under its request id, or cannot be asked safely.
	ServerUncertain
	// ServerWait made no worker and may later: unreachable, full, signed
	// out or needing an update.
	ServerWait
	// ServerUsedUp made no worker: every account there is used up.
	ServerUsedUp
	// ServerGone: the server it was sent to, or the one a person named, was
	// removed or paired again. It never moves to another.
	ServerGone
)

// ServerAttemptError is a start on a server that did not report a worker.
type ServerAttemptError struct {
	Outcome ServerOutcome
	Server  string
	// Reason says why, for people.
	Reason   string
	ResetsAt *time.Time
	// NoWorker is an answer that proves the server holds no worker under the
	// request id: the record of it being sent is dropped.
	NoWorker bool
	Err      error
}

func (e *ServerAttemptError) Error() string {
	if e.Err != nil {
		return e.Reason + ": " + e.Err.Error()
	}
	return e.Reason
}

func (e *ServerAttemptError) Unwrap() error { return e.Err }

// Sent records the exact request about to go to host, before it is sent.
func Sent(q domain.QueuedStart, host, hostID string, body []byte, now time.Time) domain.QueuedStart {
	q.SentTo = &domain.SentStart{Host: host, HostID: hostID, At: now, Body: append([]byte(nil), body...)}
	q.UpdatedAt = now
	return q
}

// Unsent forgets a sent request the server proved made no worker.
func Unsent(q domain.QueuedStart, now time.Time) domain.QueuedStart {
	q.SentTo, q.UpdatedAt = nil, now
	return q
}

// ResendWindow is how long after it was sent a request may be sent again or
// taken as never made: retentionDays is how long the server keeps an ended
// session's request id (0 keeps it, so no limit), known false for a server
// that cannot say.
func ResendWindow(retentionDays int, known bool) time.Duration {
	switch {
	case !known:
		return UnknownResendWindow
	case retentionDays <= 0:
		return 0
	}
	return time.Duration(retentionDays) * 24 * time.Hour
}

// ResendClosed reports a sent request older than window (0 never closes).
func ResendClosed(q domain.QueuedStart, window time.Duration, now time.Time) bool {
	return q.SentTo != nil && window > 0 && !now.Before(q.SentTo.At.Add(window))
}

// ServerWaits puts q back to wait ServerRetry, without counting a try.
func ServerWaits(q domain.QueuedStart, reason string, now time.Time) domain.QueuedStart {
	q.Reason = reason
	return Requeue(q, now.Add(ServerRetry), now)
}

// Held puts q back to wait while a server cannot say whether it made it.
func Held(q domain.QueuedStart, reason string, now time.Time) domain.QueuedStart {
	q.Reason = reason
	return Requeue(q, NextCheck(nil, now), now)
}

// NoAnswer is why a start whose request got no answer waits.
func NoAnswer(server string) string {
	return "no answer from server " + server + " yet about this start; it is asked again there, and only there"
}

// MayBeRunning says a start may already run on server.
func MayBeRunning(server string) string {
	return "it may already be running on server " + server
}

// ExpiredReason is why q expired: for a start on a server, the last reason
// it waited.
func ExpiredReason(q domain.QueuedStart) string {
	switch {
	case q.SentTo != nil:
		return "it expired without an answer from server " + q.SentTo.Host + "; " + MayBeRunning(q.SentTo.Host)
	case q.Server != "" && q.Reason != "":
		return "it waited 8 days and expired; last: " + q.Reason
	}
	return "no eligible account had room within 8 days"
}

// ProvenNotMade reports a lookup answer that proves the server made no worker under
// q's request: nothing holds the id, nothing is handling it, and the server
// must still remember it (window from ResendWindow).
func ProvenNotMade(q domain.QueuedStart, exists, inProgress bool, window time.Duration, now time.Time) bool {
	return !exists && !inProgress && !ResendClosed(q, window, now)
}

// HostGoneReason is why a start sent to, or named for, a server that was
// removed or paired again ended.
func HostGoneReason(q domain.QueuedStart, host string, removed bool) string {
	what := "paired again, and the new pairing may not see sessions made under the old one"
	if removed {
		what = "removed"
	}
	reason := "server " + host + " was " + what + "; the start was not moved to another server"
	if q.SentTo != nil && q.SentTo.Host == host {
		reason += ", and " + MayBeRunning(host)
	}
	return reason
}
