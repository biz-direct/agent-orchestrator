package domain

import (
	"encoding/json"
	"time"
)

// RemoteWorkerMirror is this daemon's copy of a remote worker as its worker
// host last reported it. Snapshot is the host's own session view.
type RemoteWorkerMirror struct {
	Snapshot json.RawMessage
	SyncedAt *time.Time
	// Gone is set once the host no longer has the session at all.
	Gone bool
}

// MirroredRemoteWorker is a remote worker with its mirror.
type MirroredRemoteWorker struct {
	RemoteWorker
	Mirror RemoteWorkerMirror
}
