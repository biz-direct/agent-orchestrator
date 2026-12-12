package domain

import "time"

// WorkerHostState is what the controller last observed about a worker host.
type WorkerHostState string

// Worker host states: unknown until first checked, then connected,
// unreachable, needs sign-in when GitHub or a coding agent is not signed in
// on the host, or needs update when the host speaks a worker-host protocol
// this controller does not support.
const (
	WorkerHostStateUnknown     WorkerHostState = "unknown"
	WorkerHostStateConnected   WorkerHostState = "connected"
	WorkerHostStateUnreachable WorkerHostState = "unreachable"
	WorkerHostStateNeedsSignIn WorkerHostState = "needs_sign_in"
	WorkerHostStateNeedsUpdate WorkerHostState = "needs_update"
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
	// ProtocolVersion is the worker-host protocol the host last announced;
	// 0 when it announced none (a release from before protocol versions).
	ProtocolVersion int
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
	// AutoUpdate is the host's own choice to be kept on this computer's
	// release; nil follows the global default.
	AutoUpdate *bool
	// LastUpdatedAt and LastUpdatedTo are the last update that succeeded.
	LastUpdatedAt *time.Time
	LastUpdatedTo string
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
