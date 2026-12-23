package domain

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// QueuedStartState is where a start that waits for an account with room is.
type QueuedStartState string

// Queued start states. Queued and starting are active: the sweep still acts
// on them. The others are final.
const (
	// QueuedStartQueued waits for an account with room.
	QueuedStartQueued QueuedStartState = "queued"
	// QueuedStartStarting was claimed and its start is being made. A row left
	// here by a crash is settled at startup through its request id.
	QueuedStartStarting QueuedStartState = "starting"
	// QueuedStartStarted made its session (SessionID).
	QueuedStartStarted QueuedStartState = "started"
	// QueuedStartCancelled was cancelled by a person, or no longer made sense
	// (its project was removed, its issue closed or already has a worker).
	QueuedStartCancelled QueuedStartState = "cancelled"
	// QueuedStartExpired found no account with room before ExpiresAt.
	QueuedStartExpired QueuedStartState = "expired"
	// QueuedStartFailed could not be started (Reason says why).
	QueuedStartFailed QueuedStartState = "failed"
)

// Active reports a state the sweep still acts on.
func (s QueuedStartState) Active() bool {
	return s == QueuedStartQueued || s == QueuedStartStarting
}

// Valid reports a known state.
func (s QueuedStartState) Valid() bool {
	switch s {
	case QueuedStartQueued, QueuedStartStarting, QueuedStartStarted, QueuedStartCancelled, QueuedStartExpired, QueuedStartFailed:
		return true
	}
	return false
}

// QueuedStartKind is the request a queued start replays.
type QueuedStartKind string

// Queued start kinds.
const (
	// QueuedStartSpawn replays POST /api/v1/sessions (ao spawn).
	QueuedStartSpawn QueuedStartKind = "spawn"
	// QueuedStartDelegate replays POST /api/v1/orchestrators/delegate (the
	// desktop's new task).
	QueuedStartDelegate QueuedStartKind = "delegate"
)

// QueuedStart is a worker start that Smart Routing refused because every
// eligible account was used up, kept to begin by itself once one has room.
// The request it replays is stored beside it and dropped once it ends.
type QueuedStart struct {
	ID        string          `json:"id"`
	ProjectID ProjectID       `json:"projectId"`
	Kind      QueuedStartKind `json:"kind"`
	// ClientRequestID is the asking client's id: asking again with it
	// returns this queued start instead of a second one.
	ClientRequestID string `json:"clientRequestId,omitempty"`
	// ClientRequestHash fingerprints the asking request: the same id with
	// another request is refused, as a spawn's replay refuses it.
	ClientRequestHash string `json:"clientRequestHash,omitempty"`
	// CallerSessionID is the session that made the request. The start is
	// made as that caller, so routing reads it and the spawn holds the
	// session's approval mode to the same limit as the request it replays.
	// Empty means the person at the desktop or a full-trust device; a caller
	// with a grant may not queue a start.
	CallerSessionID SessionID        `json:"callerSessionId,omitempty"`
	ParentSessionID SessionID        `json:"parentSessionId,omitempty"`
	IssueID         IssueID          `json:"issueId,omitempty"`
	TrackerProvider TrackerProvider  `json:"trackerProvider,omitempty"`
	DisplayName     string           `json:"displayName,omitempty"`
	Category        string           `json:"category,omitempty"`
	State           QueuedStartState `json:"state"`
	// Reason says, for people, why it ended other than by starting, or why
	// it is still waiting.
	Reason string `json:"reason,omitempty"`
	// ResetsAt is when the first used-up account has room again, when known.
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
	// NextCheckAt is when the sweep looks for room again.
	NextCheckAt time.Time `json:"nextCheckAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
	// Files says the request carries files kept for it until the start;
	// Uploads names them (attachment uploads held under the queued start's
	// id).
	Files   bool     `json:"files,omitempty"`
	Uploads []string `json:"uploads,omitempty"`
	// SessionID is the session it started.
	SessionID SessionID `json:"sessionId,omitempty"`
	// StartTries counts starts that failed with a transient error.
	StartTries int `json:"startTries,omitempty"`
	// LookFailures counts looks in a row that could not ask Smart Routing.
	LookFailures int `json:"lookFailures,omitempty"`
	// ParentEnded says the session that asked for it had ended when it
	// started: the user is told instead.
	ParentEnded bool `json:"parentEnded,omitempty"`
	// Server is where it starts: the server a person named (ServerNamed),
	// which it never leaves, or the server placement chose, chosen again when
	// it is due. Empty starts on this computer.
	Server      string `json:"server,omitempty"`
	ServerNamed bool   `json:"serverNamed,omitempty"`
	// SentTo is the server its last request may have reached, with no
	// answer that proves no worker was made: it is asked there again, under
	// the same request id, and never sent anywhere else.
	SentTo    *SentStart `json:"sentTo,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	// Revision is the stored row's revision when it was read; writes are
	// made at it, so two writers never overwrite each other.
	Revision int64 `json:"-"`
}

// SentStart is a session request sent to a server: the server as it was
// paired then, when, and the exact body, re-sent as it was so the server's
// request fingerprint matches.
type SentStart struct {
	Host   string          `json:"host"`
	HostID string          `json:"hostId,omitempty"`
	At     time.Time       `json:"at"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// StartRequestID is the client request id the replayed start uses: the
// spawn's own replay of it returns the session it already made, so a start
// repeated after a crash never makes a second one. Each attempt after a
// failed one has its own id, so a retry is not answered with the session the
// failed attempt left.
func (q QueuedStart) StartRequestID() string {
	return q.AttemptRequestID(q.StartTries + 1)
}

// AttemptRequestID is the client request id of attempt n, counted from 1.
func (q QueuedStart) AttemptRequestID(n int) string {
	if n <= 1 {
		return "queued:" + q.ID
	}
	return "queued:" + q.ID + ":" + strconv.Itoa(n)
}

// MadeSession reports whether clientRequestID is one of q's own attempts.
func (q QueuedStart) MadeSession(clientRequestID string) bool {
	base := "queued:" + q.ID
	return clientRequestID == base || strings.HasPrefix(clientRequestID, base+":")
}

// QueuedStartCancelledByPerson is the reason of a start a person cancelled.
const QueuedStartCancelledByPerson = "cancelled by a person"

// Dismissed reports that q needs no row once it is stored: it started (its
// session shows instead), or a person cancelled it.
func (q QueuedStart) Dismissed() bool {
	return q.State == QueuedStartStarted || (q.State == QueuedStartCancelled && q.Reason == QueuedStartCancelledByPerson)
}
