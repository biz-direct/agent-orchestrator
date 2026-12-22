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
	ResetsAt *time.Time     `json:"resetsAt,omitempty"`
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
	// Automatic is true when the sweep last wrote the wait with the handoff
	// setting on, so AO will move or continue the session itself.
	Automatic bool `json:"automatic,omitempty"`
	// LookAt is when a waiting session next looks for another account with
	// room, before its own account resets: when another account's window
	// resets, or a bounded interval while some account's usage is unknown.
	// These looks do not count towards Checks.
	LookAt *time.Time `json:"lookAt,omitempty"`
	// MoveTries counts the moves for this limit that did not start or did not
	// commit; past a few, the session waits for its own account's reset.
	MoveTries int `json:"moveTries,omitempty"`
	// WokenAt is when AO woke the session it had parked, to move it.
	WokenAt *time.Time `json:"wokenAt,omitempty"`
	// ContinuingAt is set, before AO types a continue, until it records the
	// outcome. Found set after a restart, the session's own activity since
	// says whether that continue reached it, so it is never typed twice.
	ContinuingAt *time.Time `json:"continuingAt,omitempty"`
	// Checks counts the re-reads of an account still used up after ResumeAt.
	Checks int `json:"checks,omitempty"`
	// Revision is the stored row's revision when it was read. Every write
	// raises it; the sweep writes only the revision it read, so a limit
	// recorded meanwhile is never overwritten. Not part of the stored state.
	Revision  int64     `json:"-"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// HandoffOutlook is what a move of a session to another account of its agent
// finds now: the best Target with room, or none; when NextRoom an account
// without room now gets it back (the earliest reset of its limiting window);
// and whether some account's usage was Unknown.
type HandoffOutlook struct {
	Target   string
	NextRoom *time.Time
	Unknown  bool
}

// LimitWaitAccount is an account left at its limit, with its reset if known.
type LimitWaitAccount struct {
	ID       string     `json:"id"`
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
}

// SessionUsageLimit is what a session shows about its usage-limit wait.
type SessionUsageLimit struct {
	Phase LimitWaitPhase `json:"phase" enum:"pending,moving,waiting,stopped" description:"pending: checking the account; moving: moving to another account with room; waiting: waiting for the reset; stopped: AO will not continue it automatically."`
	// ResetsAt is when the account the session hit its limit on has room again.
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
	// ResumeAt is when AO continues the session, while it does so automatically.
	ResumeAt *time.Time `json:"resumeAt,omitempty"`
	// Automatic is true while AO will move or continue the session itself.
	Automatic  bool   `json:"automatic"`
	StopReason string `json:"stopReason,omitempty"`
}

// View is what rec shows of w now: an active wait, or a stopped one that
// nothing has happened to since (the same launch, no input after it). A
// continued wait, or one the session has moved on from, shows nothing.
func (w LimitWait) View(rec SessionRecord) *SessionUsageLimit {
	if rec.IsTerminated || w.SessionID != rec.ID {
		return nil
	}
	switch {
	case w.Phase.Active():
	case w.Phase == LimitWaitStopped:
		input := rec.Metadata.LatestUserPromptAt
		if rec.Metadata.LatestInteractionAt.After(input) {
			input = rec.Metadata.LatestInteractionAt
		}
		if w.LaunchID != rec.Metadata.RuntimeLaunchID || input.After(w.UpdatedAt) || rec.Activity.State == ActivityActive {
			return nil
		}
	default:
		return nil
	}
	view := &SessionUsageLimit{Phase: w.Phase, ResetsAt: w.ResetsAt, Automatic: w.Automatic && w.Phase.Active(), StopReason: w.StopReason}
	if view.Automatic && w.Phase == LimitWaitWaiting {
		view.ResumeAt = w.ResumeAt
	}
	return view
}
