package domain

import "time"

// LimitWaitPhase is where AO is in recovering a terminal session whose turn
// ended on its account's usage limit.
type LimitWaitPhase string

const (
	// LimitWaitPending is a limit just recorded and not yet confirmed by a
	// fresh reading of the account.
	LimitWaitPending LimitWaitPhase = "pending"
	// LimitWaitMoving is an account move AO started for the session.
	LimitWaitMoving LimitWaitPhase = "moving"
	// LimitWaitWaiting waits until ResumeAt, when the account it is on should
	// have room again.
	LimitWaitWaiting LimitWaitPhase = "waiting"
	// LimitWaitContinued is a session AO told to continue. The row stays to
	// count continues and to catch a limit that returns at once.
	LimitWaitContinued LimitWaitPhase = "continued"
	// LimitWaitStopped is a recovery AO gave up on, with StopReason.
	LimitWaitStopped LimitWaitPhase = "stopped"
)

// Active reports whether the sweep still acts on a wait in this phase.
func (p LimitWaitPhase) Active() bool {
	return p == LimitWaitPending || p == LimitWaitMoving || p == LimitWaitWaiting
}

// LimitWait is AO's durable record of a terminal session whose turn ended on
// a usage limit, and of what AO does about it: move it to an account of the
// same agent with room, or wait for the reset, and then tell it to continue.
// One row per session; a new limit replaces it but keeps Continues.
type LimitWait struct {
	SessionID SessionID    `json:"sessionId"`
	Harness   AgentHarness `json:"harness"`
	// LaunchID is the runtime launch whose turn failed.
	LaunchID string    `json:"launchId,omitempty"`
	FailedAt time.Time `json:"failedAt"`
	// Message is the harness's own limit message, capped.
	Message string `json:"message,omitempty"`
	// AccountID is the account the session was on when it hit the limit.
	AccountID string `json:"accountId,omitempty"`
	// ResetsAt is when that account should have room again: the reset of its
	// used-up window, or the time the limit message named.
	ResetsAt *time.Time    `json:"resetsAt,omitempty"`
	Phase    LimitWaitPhase `json:"phase"`
	// ResumeAt is when the sweep next acts on a waiting row.
	ResumeAt *time.Time `json:"resumeAt,omitempty"`
	// TransitionID and TargetAccountID name the account move AO started.
	TransitionID    string `json:"transitionId,omitempty"`
	TargetAccountID string `json:"targetAccountId,omitempty"`
	// MovedAt is when that move committed. Input after it, not after
	// FailedAt, is what stops the continue that follows a move.
	MovedAt *time.Time `json:"movedAt,omitempty"`
	// Continues are the automatic continues of the last 24 hours, across
	// limits, oldest first.
	Continues   []time.Time `json:"continues,omitempty"`
	ContinuedAt *time.Time  `json:"continuedAt,omitempty"`
	StopReason  string      `json:"stopReason,omitempty"`
	// Left are accounts the session left at an earlier limit, kept until
	// their reset so a move never goes back to one of them.
	Left []LimitWaitAccount `json:"left,omitempty"`
	// Checks counts the re-reads of an account still used up after ResumeAt.
	Checks    int       `json:"checks,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// LimitWaitAccount is an account left at its limit, with its reset if known.
type LimitWaitAccount struct {
	ID       string     `json:"id"`
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
}
