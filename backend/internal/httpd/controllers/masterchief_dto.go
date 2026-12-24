package controllers

import "time"

// MasterChiefResponse is the installation state of this daemon's MasterChief.
type MasterChiefResponse struct {
	Capability MasterChiefCapability `json:"capability"`
	State      string                `json:"state" enum:"off,active,paused"`
	Identity   *MasterChiefIdentity  `json:"identity,omitempty"`
	Adapters   []MasterChiefAdapter  `json:"adapters"`
}

// MasterChiefCapability is the contract version a client checks before showing MasterChief.
type MasterChiefCapability struct {
	Version int `json:"version"`
}

// MasterChiefIdentity is the private home identity; it is not a project or session.
type MasterChiefIdentity struct {
	ChiefID      string     `json:"chiefId"`
	HomeThreadID string     `json:"homeThreadId"`
	Version      int64      `json:"version"`
	Epoch        int64      `json:"epoch"`
	ActivatedAt  *time.Time `json:"activatedAt,omitempty"`
	PausedAt     *time.Time `json:"pausedAt,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
}

// MasterChiefAdapter says whether a capability that would use a model or another agent is available.
type MasterChiefAdapter struct {
	Kind      string `json:"kind" enum:"consultation,model"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// SetMasterChiefRequest activates, pauses or resumes MasterChief.
type SetMasterChiefRequest struct {
	Active          *bool `json:"active"`
	ExpectedVersion int64 `json:"expectedVersion"`
}

// MasterChiefPageParams are the paging query parameters of a MasterChief read.
type MasterChiefPageParams struct {
	Cursor string `query:"cursor" description:"Cursor from the previous page's nextCursor."`
	Limit  int    `query:"limit" description:"Page size, 1 to 100; default 25."`
}

// MasterChiefAvailabilityResponse is one page of passive project availability.
type MasterChiefAvailabilityResponse struct {
	ObservedAt time.Time                        `json:"observedAt"`
	Total      int                              `json:"total"`
	NextCursor string                           `json:"nextCursor,omitempty"`
	Projects   []MasterChiefProjectAvailability `json:"projects"`
}

// MasterChiefProjectAvailability is one project's orchestrator as read without touching it.
type MasterChiefProjectAvailability struct {
	ProjectID    string                   `json:"projectId"`
	ProjectName  string                   `json:"projectName"`
	Availability string                   `json:"availability" enum:"active,busy,cold,stopped,absent,unsupported,uncertain"`
	Reason       string                   `json:"reason,omitempty"`
	Candidates   int                      `json:"candidates"`
	ObservedAt   time.Time                `json:"observedAt"`
	Orchestrator *MasterChiefOrchestrator `json:"orchestrator,omitempty"`
}

// MasterChiefOrchestrator pins one orchestrator session and its generation.
type MasterChiefOrchestrator struct {
	SessionID            string     `json:"sessionId"`
	Generation           string     `json:"generation"`
	Harness              string     `json:"harness,omitempty"`
	Mode                 string     `json:"mode"`
	Status               string     `json:"status"`
	EvidenceAt           time.Time  `json:"evidenceAt"`
	LatestFinishedTurnAt *time.Time `json:"latestFinishedTurnAt,omitempty"`
}
