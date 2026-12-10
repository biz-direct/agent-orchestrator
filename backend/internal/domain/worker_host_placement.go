package domain

// WorkerHostPlacement says where development work runs for a project, or for
// every project when ProjectID is empty. An empty Host means this computer.
type WorkerHostPlacement struct {
	ProjectID string
	Host      string
}
