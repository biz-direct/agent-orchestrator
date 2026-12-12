package domain

import (
	"encoding/json"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// ErrRemoteWorkerAmbiguous is returned for a session id that more than one
// worker host's workers share, so it names no single remote worker.
var ErrRemoteWorkerAmbiguous = errors.New("more than one worker host has a worker with this session id")

// RemoteWorkerMirror is this daemon's copy of a remote worker as its worker
// host last reported it. Snapshot is the host's own session view.
type RemoteWorkerMirror struct {
	Snapshot json.RawMessage
	SyncedAt *time.Time
	// Gone is set once the host no longer has the session at all.
	Gone bool
	// GoneReason says why, when this computer knows better than the host's
	// retention: for instance a reset of the host's copy of the project.
	GoneReason string
}

// MirroredRemoteWorker is a remote worker with its mirror.
type MirroredRemoteWorker struct {
	RemoteWorker
	Mirror RemoteWorkerMirror
}
