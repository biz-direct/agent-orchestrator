package domain

import "time"

// WorkerHostState is what the controller last observed about a worker host.
type WorkerHostState string

// Worker host states: unknown until first checked, then connected,
// unreachable, or needs sign-in when GitHub or a coding agent is not signed in
// on the host.
const (
	WorkerHostStateUnknown     WorkerHostState = "unknown"
	WorkerHostStateConnected   WorkerHostState = "connected"
	WorkerHostStateUnreachable WorkerHostState = "unreachable"
	WorkerHostStateNeedsSignIn WorkerHostState = "needs_sign_in"
)

// Worker host setting defaults and bounds.
const (
	DefaultWorkerHostWorkerLimit       = 3
	DefaultWorkerHostRetentionDays     = 30
	DefaultWorkerHostIdleNoticeMinutes = 120
	MaxWorkerHostWorkerLimit           = 64
	MaxWorkerHostRetentionDays         = 3650
	MaxWorkerHostIdleNoticeMinutes     = 7 * 24 * 60
)

// WorkerHostSettings are the per-host limits the controller enforces.
type WorkerHostSettings struct {
	WorkerLimit       int
	RetentionDays     int
	IdleNoticeMinutes int
}

// DefaultWorkerHostSettings returns the settings a newly paired host gets.
func DefaultWorkerHostSettings() WorkerHostSettings {
	return WorkerHostSettings{
		WorkerLimit:       DefaultWorkerHostWorkerLimit,
		RetentionDays:     DefaultWorkerHostRetentionDays,
		IdleNoticeMinutes: DefaultWorkerHostIdleNoticeMinutes,
	}
}

// WorkerHostHealth is the last health check of a worker host.
type WorkerHostHealth struct {
	State       WorkerHostState
	Reason      string
	LiveWorkers int
	CheckedAt   *time.Time
}

// WorkerHost is another machine's daemon paired with this one to run workers.
// Its scoped credential is not part of it.
type WorkerHost struct {
	Name     string
	URL      string
	HostID   string
	Settings WorkerHostSettings
	Health   WorkerHostHealth
	AddedAt  time.Time
}

// WorkerHostProject links a local project to its clone on a worker host.
type WorkerHostProject struct {
	Host            string
	LocalProjectID  string
	RemoteProjectID string
}

// RemoteWorker is a worker session this daemon placed on a worker host.
type RemoteWorker struct {
	Host            string
	SessionID       string
	RemoteProjectID string
	LocalProjectID  string
	DisplayName     string
	CreatedAt       time.Time
}
