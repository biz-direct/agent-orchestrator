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

// MasterChiefBriefingResponse is one page of the cross-project snapshot.
type MasterChiefBriefingResponse struct {
	ObservedAt time.Time                    `json:"observedAt"`
	Total      int                          `json:"total"`
	NextCursor string                       `json:"nextCursor,omitempty"`
	Partial    bool                         `json:"partial"`
	Projects   []MasterChiefBriefingProject `json:"projects"`
	NeedsYou   []MasterChiefBriefingWorker  `json:"needsYou"`
}

// MasterChiefBriefingProject is one project's availability and its workers' newest reports.
type MasterChiefBriefingProject struct {
	MasterChiefProjectAvailability
	Reports        string                    `json:"reports" enum:"unreadable,none,clear,attention"`
	Counts         MasterChiefBriefingCounts `json:"counts"`
	Workers        int                       `json:"workers"`
	LatestReportAt *time.Time                `json:"latestReportAt,omitempty"`
}

// MasterChiefBriefingCounts counts live workers by the category of their newest report.
type MasterChiefBriefingCounts struct {
	Urgent        int `json:"urgent"`
	Decision      int `json:"decision"`
	Informational int `json:"informational"`
	Background    int `json:"background"`
	NoReport      int `json:"noReport"`
}

// MasterChiefBriefingWorker is a live worker whose newest report asks for the person.
type MasterChiefBriefingWorker struct {
	SessionID   string     `json:"sessionId"`
	SessionName string     `json:"sessionName"`
	ProjectID   string     `json:"projectId"`
	ProjectName string     `json:"projectName"`
	Owner       string     `json:"owner,omitempty"`
	Category    string     `json:"category" enum:"urgent,decision,informational,background"`
	ReportID    string     `json:"reportId"`
	ReportState string     `json:"reportState"`
	Summary     string     `json:"summary"`
	ReportedAt  *time.Time `json:"reportedAt,omitempty"`
}

// MasterChiefSourcePath names the session whose reports the source drawer reads.
type MasterChiefSourcePath struct {
	SessionID string `path:"sessionId"`
}

// MasterChiefSourceResponse is a session's newest state reports.
type MasterChiefSourceResponse struct {
	SessionID string                    `json:"sessionId"`
	Reports   []MasterChiefSourceReport `json:"reports"`
}

// MasterChiefSourceReport is one state report as the source drawer shows it.
type MasterChiefSourceReport struct {
	ID          string    `json:"id"`
	State       string    `json:"state"`
	Note        string    `json:"note"`
	CreatedAt   time.Time `json:"createdAt"`
	RepeatCount int64     `json:"repeatCount"`
}

// MasterChiefInboxResponse is the decision inbox in working order.
type MasterChiefInboxResponse struct {
	ObservedAt time.Time              `json:"observedAt"`
	Ingested   bool                   `json:"ingested"`
	Partial    bool                   `json:"partial"`
	Items      []MasterChiefInboxItem `json:"items"`
}

// MasterChiefInboxItem is one reporting session in the decision inbox.
type MasterChiefInboxItem struct {
	ID          string     `json:"id"`
	ProjectID   string     `json:"projectId"`
	ProjectName string     `json:"projectName"`
	SessionID   string     `json:"sessionId"`
	SessionName string     `json:"sessionName"`
	Owner       string     `json:"owner,omitempty"`
	Revision    string     `json:"revision"`
	ReportState string     `json:"reportState"`
	Category    string     `json:"category" enum:"urgent,decision,informational,background"`
	State       string     `json:"state" enum:"open,acknowledged,snoozed,resolved"`
	Effective   string     `json:"effectiveState" enum:"open,acknowledged,snoozed,resolved"`
	SnoozeUntil *time.Time `json:"snoozeUntil,omitempty"`
	Explanation string     `json:"explanation,omitempty" enum:"new_blocker,progress_reported"`
	Version     int64      `json:"version"`
	SourceAt    time.Time  `json:"sourceAt"`
	FirstSeenAt time.Time  `json:"firstSeenAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	ResolvedAt  *time.Time `json:"resolvedAt,omitempty"`
}

// MasterChiefInboxItemPath names an inbox item.
type MasterChiefInboxItemPath struct {
	ID string `path:"id"`
}

// UpdateMasterChiefInboxItemRequest handles one inbox item at expectedVersion.
type UpdateMasterChiefInboxItemRequest struct {
	Action          string     `json:"action" enum:"acknowledge,snooze,resolve,reopen"`
	ExpectedVersion *int64     `json:"expectedVersion"`
	SnoozeUntil     *time.Time `json:"snoozeUntil,omitempty"`
}
