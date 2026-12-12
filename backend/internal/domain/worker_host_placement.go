package domain

// WorkerHostPlacement says where development work runs for a project, or for
// every project when ProjectID is empty. A Pool lets the controller pick the
// least-loaded of several servers; otherwise an empty Host means this computer.
type WorkerHostPlacement struct {
	ProjectID string
	Host      string
	Pool      []string
}
