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

// MasterChiefThreadPath names a MasterChief thread.
type MasterChiefThreadPath struct {
	ThreadID string `path:"threadId"`
}

// MasterChiefMessagesParams selects a page of a thread by sequence.
type MasterChiefMessagesParams struct {
	ThreadID string `path:"threadId"`
	After    int64  `query:"after" description:"Return messages after this sequence, oldest first. A cursor past the thread's head returns resync."`
	Before   int64  `query:"before" description:"Return the messages just before this sequence. Without after or before, the newest page."`
	Limit    int    `query:"limit" description:"Page size, 1 to 200; default 50."`
}

// MasterChiefMessage is one saved turn of a MasterChief thread.
type MasterChiefMessage struct {
	ID          string    `json:"id"`
	ThreadID    string    `json:"threadId"`
	Sequence    int64     `json:"sequence"`
	AuthorKind  string    `json:"authorKind" enum:"operator,chief"`
	AuthorLabel string    `json:"authorLabel"`
	ClientKey   string    `json:"clientKey,omitempty"`
	ReplyToID   string    `json:"replyToId,omitempty"`
	Channel     string    `json:"channel"`
	Text        string    `json:"text"`
	CreatedAt   time.Time `json:"createdAt"`
}

// MasterChiefMessagesResponse is a contiguous page of a thread, oldest first.
type MasterChiefMessagesResponse struct {
	ThreadID string               `json:"threadId"`
	Head     int64                `json:"head"`
	Messages []MasterChiefMessage `json:"messages"`
	HasOlder bool                 `json:"hasOlder"`
	HasNewer bool                 `json:"hasNewer"`
	Resync   bool                 `json:"resync"`
}

// PostMasterChiefMessageRequest saves one operator message. clientKey is made
// once per message and sent again on every retry of it.
type PostMasterChiefMessageRequest struct {
	ClientKey string `json:"clientKey"`
	Text      string `json:"text"`
	ReplyToID string `json:"replyToId,omitempty"`
}

// MasterChiefMessageReceipt is the saved message; created is false for a retry
// of a message already saved.
type MasterChiefMessageReceipt struct {
	Message MasterChiefMessage `json:"message"`
	Created bool               `json:"created"`
}

// MasterChiefCapacityLimits is the ceiling on optional MasterChief work.
type MasterChiefCapacityLimits struct {
	MaxConcurrent     int    `json:"maxConcurrent"`
	WindowUnits       int    `json:"windowUnits"`
	WindowMinutes     int    `json:"windowMinutes"`
	SpendCeilingCents *int64 `json:"spendCeilingCents,omitempty"`
	Version           int64  `json:"version"`
}

// MasterChiefCapacityBounds is how far the limits can be moved.
type MasterChiefCapacityBounds struct {
	MaxConcurrent    int `json:"maxConcurrent"`
	MaxWindowUnits   int `json:"maxWindowUnits"`
	MinWindowMinutes int `json:"minWindowMinutes"`
	MaxWindowMinutes int `json:"maxWindowMinutes"`
}

// MasterChiefWork is one reservation of optional work, without its content.
type MasterChiefWork struct {
	ID           string     `json:"id"`
	Purpose      string     `json:"purpose"`
	Units        int        `json:"units"`
	State        string     `json:"state" enum:"held,running,settled,released,uncertain"`
	WindowStart  time.Time  `json:"windowStart"`
	UsageKnown   bool       `json:"usageKnown"`
	InputTokens  *int64     `json:"inputTokens,omitempty"`
	OutputTokens *int64     `json:"outputTokens,omitempty"`
	Reason       string     `json:"reason,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	StartedAt    *time.Time `json:"startedAt,omitempty"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
}

// MasterChiefCapacityResponse is the limits, the current window and its work.
type MasterChiefCapacityResponse struct {
	Limits      MasterChiefCapacityLimits `json:"limits"`
	Bounds      MasterChiefCapacityBounds `json:"bounds"`
	Saved       bool                      `json:"saved"`
	WindowStart time.Time                 `json:"windowStart"`
	WindowEnd   time.Time                 `json:"windowEnd"`
	Active      int                       `json:"active"`
	WindowUsed  int                       `json:"windowUsed"`
	Hold        string                    `json:"hold,omitempty" enum:"concurrency_full,window_exhausted,no_enforceable_bound,paused"`
	ResumesAt   *time.Time                `json:"resumesAt,omitempty"`
	Work        []MasterChiefWork         `json:"work"`
}

// SetMasterChiefCapacityRequest replaces the limits at expectedVersion (0
// before the first save). Leaving out spendCeilingCents removes the ceiling.
type SetMasterChiefCapacityRequest struct {
	ExpectedVersion   *int64 `json:"expectedVersion"`
	MaxConcurrent     int    `json:"maxConcurrent"`
	WindowUnits       int    `json:"windowUnits"`
	WindowMinutes     int    `json:"windowMinutes"`
	SpendCeilingCents *int64 `json:"spendCeilingCents,omitempty"`
}
