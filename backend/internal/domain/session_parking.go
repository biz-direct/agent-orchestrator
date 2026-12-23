package domain

import (
	"strings"
	"time"
)

// ParkReason says why AO parked a worker.
type ParkReason string

const (
	// ParkReasonManual is a worker parked by `ao session park` or the desktop.
	ParkReasonManual ParkReason = "manual"
	// ParkReasonIdle is a worker AO parked after it stayed idle.
	ParkReasonIdle ParkReason = "idle"
	// ParkReasonDone is a worker AO parked after it reported done.
	ParkReasonDone ParkReason = "done"
	// ParkReasonPressure is a worker AO parked to relieve critical memory
	// pressure, or to make room for a spawn under it.
	ParkReasonPressure ParkReason = "pressure"
)

// WorkerPlacementHeader marks a spawn or restore that a controller sends to
// the AO daemon it uses as a worker host.
const WorkerPlacementHeader = "X-AO-Worker-Placement"

// WorkerOrchestratorHeader carries the controller's orchestrator id for the worker prompt.
const WorkerOrchestratorHeader = "X-AO-Worker-Orchestrator"

// WorkerAutoParkIdleHeader carries the controller's effective idle minutes, with zero meaning disabled.
const WorkerAutoParkIdleHeader = "X-AO-Worker-Auto-Park-Idle-Minutes"

// WorkerAccountHandoffHeader carries the controller's usage-limit account handoff setting, "1" or "0".
const WorkerAccountHandoffHeader = "X-AO-Worker-Account-Handoff"

// MaxAutoParkIdleMinutes bounds both global settings and worker idle overrides.
const MaxAutoParkIdleMinutes = 24 * 60

// SessionParking is the durable fact that AO stopped a worker's agent on
// purpose, keeping what it needs to resume the exact conversation.
type SessionParking struct {
	ParkedAt time.Time  `json:"parkedAt"`
	Reason   ParkReason `json:"reason" enum:"manual,idle,done,pressure"`
	Note     string     `json:"note,omitempty"`
	// Launch is the terminal runtime launch or Chat controller generation that
	// was stopped. A session on a later launch is no longer parked.
	Launch string `json:"-"`
	// WakeFailedAt is set when the last attempt to resume the exact
	// conversation failed. The session stays parked and needs attention.
	WakeFailedAt *time.Time `json:"wakeFailedAt,omitempty"`
	WakeError    string     `json:"wakeError,omitempty"`
	// WakeAt is when a daemon sweep wakes the session and delivers Note as
	// its first message. Any earlier wake clears it with the parked fact.
	WakeAt *time.Time `json:"wakeAt,omitempty"`
	// PendingMessages were sent while a wake failed and are delivered, in
	// order, by the next successful wake.
	PendingMessages []string `json:"-"`
}

// ParkingLaunch is the launch a parked fact must name to apply to rec.
func ParkingLaunch(rec SessionRecord) string {
	if NormalizeSessionMode(rec.Mode) == SessionModeChat {
		return strings.TrimSpace(rec.Metadata.ControllerGeneration)
	}
	return strings.TrimSpace(rec.Metadata.RuntimeLaunchID)
}

// AppliesTo reports whether the fact still describes rec: same launch, the
// session not ended, and its agent stopped (or a wake of it failed).
func (p SessionParking) AppliesTo(rec SessionRecord) bool {
	if rec.IsTerminated || p.Launch != ParkingLaunch(rec) {
		return false
	}
	return rec.Activity.State == ActivityExited || rec.HibernatedAt != nil || p.WakeFailedAt != nil
}
