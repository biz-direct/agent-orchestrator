package controllers

import "time"

// MasterChiefResponse is the installation state of this daemon's MasterChief.
type MasterChiefResponse struct {
	Capability MasterChiefCapability `json:"capability"`
	State      string                `json:"state" enum:"off,active,paused"`
	Identity   *MasterChiefIdentity  `json:"identity,omitempty"`
	Adapters   []MasterChiefAdapter  `json:"adapters"`
	// SessionID is the agent session MasterChief runs in, while it exists and is not terminated.
	SessionID string `json:"sessionId,omitempty"`
	// Projects are the projects MasterChief works on.
	Projects []string `json:"projects"`
}

// SetMasterChiefProjectsRequest replaces the projects MasterChief works on.
type SetMasterChiefProjectsRequest struct {
	Projects []string `json:"projects"`
}

// StartMasterChiefAgentRequest starts MasterChief's agent session with the chosen projects.
type StartMasterChiefAgentRequest struct {
	Harness     string   `json:"harness" description:"The agent MasterChief runs on, such as claude-code or codex."`
	Model       string   `json:"model,omitempty"`
	Effort      string   `json:"effort,omitempty"`
	Mode        string   `json:"mode,omitempty" description:"The agent's launch mode, for an agent that lists modes in place of models."`
	Permissions string   `json:"permissions,omitempty" description:"The approval mode; empty uses the agent's default."`
	Projects    []string `json:"projects"`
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
	AuthorKind  string    `json:"authorKind" enum:"operator,chief,project"`
	AuthorLabel string    `json:"authorLabel"`
	ClientKey   string    `json:"clientKey,omitempty"`
	ReplyToID   string    `json:"replyToId,omitempty"`
	Channel     string    `json:"channel"`
	Text        string    `json:"text"`
	CreatedAt   time.Time `json:"createdAt"`
	// Claims is a chief answer's sentences, each with the evidence it cites.
	Claims []MasterChiefClaim `json:"claims,omitempty"`
	// Provenance binds a project's answer to the consultation that asked it.
	Provenance *MasterChiefProvenance `json:"provenance,omitempty"`
}

// MasterChiefClaim is one validated sentence of a chief answer.
type MasterChiefClaim struct {
	Text     string                `json:"text"`
	Kind     string                `json:"kind" enum:"cited,inference,unknown"`
	Evidence []MasterChiefEvidence `json:"evidence"`
}

// MasterChiefEvidence is one local fact a claim cites, with its time.
type MasterChiefEvidence struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind" enum:"report,project"`
	ProjectID   string    `json:"projectId"`
	ProjectName string    `json:"projectName"`
	SessionID   string    `json:"sessionId,omitempty"`
	SessionName string    `json:"sessionName,omitempty"`
	ReportID    string    `json:"reportId,omitempty"`
	State       string    `json:"state"`
	At          time.Time `json:"at"`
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

// MasterChiefSetupProject is one registered project setup discovered.
type MasterChiefSetupProject struct {
	ProjectID      string    `json:"projectId"`
	Name           string    `json:"name"`
	RegisteredAt   time.Time `json:"registeredAt"`
	ActiveSessions int       `json:"activeSessions"`
	Group          string    `json:"group,omitempty"`
}

// MasterChiefGroupProposal is a suggested grouping awaiting the operator.
type MasterChiefGroupProposal struct {
	Key        string   `json:"key"`
	Name       string   `json:"name"`
	ProjectIDs []string `json:"projectIds"`
}

// MasterChiefGroup is a decided grouping. Projects lists accepted members that
// still have the registration they were accepted with.
type MasterChiefGroup struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	State      string    `json:"state" enum:"accepted,rejected"`
	DecidedAt  time.Time `json:"decidedAt"`
	ProjectIDs []string  `json:"projectIds"`
}

// MasterChiefCoverageGap is one project the active read did not reach.
type MasterChiefCoverageGap struct {
	ProjectID string `json:"projectId"`
	Reason    string `json:"reason" enum:"sessions_unreadable,reports_unreadable"`
}

// MasterChiefCoverage says what reading the active organization reached.
// Archived and old transcripts are never read in this release.
type MasterChiefCoverage struct {
	Scope      string                   `json:"scope" enum:"active"`
	Projects   int                      `json:"projects"`
	Covered    int                      `json:"covered"`
	Complete   bool                     `json:"complete"`
	Incomplete []MasterChiefCoverageGap `json:"incomplete"`
	Archived   string                   `json:"archived" enum:"not_processed"`
	CheckedAt  time.Time                `json:"checkedAt"`
}

// MasterChiefSetupResponse is the saved setup with a fresh discovery.
type MasterChiefSetupResponse struct {
	Saved        bool                       `json:"saved"`
	Version      int64                      `json:"version"`
	Step         string                     `json:"step" enum:"discovery,goals,quiet_hours,landing,history,groups,done"`
	Goals        string                     `json:"goals"`
	QuietStart   string                     `json:"quietStart,omitempty"`
	QuietEnd     string                     `json:"quietEnd,omitempty"`
	Landing      string                     `json:"landing" enum:"unchanged,masterchief"`
	HistoryScope string                     `json:"historyScope" enum:"active"`
	SkippedAt    *time.Time                 `json:"skippedAt,omitempty"`
	CompletedAt  *time.Time                 `json:"completedAt,omitempty"`
	Projects     []MasterChiefSetupProject  `json:"projects"`
	Proposals    []MasterChiefGroupProposal `json:"proposals"`
	Groups       []MasterChiefGroup         `json:"groups"`
	Coverage     MasterChiefCoverage        `json:"coverage"`
}

// SetMasterChiefSetupRequest replaces the setup choices.
type SetMasterChiefSetupRequest struct {
	ExpectedVersion *int64 `json:"expectedVersion"`
	Step            string `json:"step,omitempty"`
	Goals           string `json:"goals"`
	QuietStart      string `json:"quietStart,omitempty"`
	QuietEnd        string `json:"quietEnd,omitempty"`
	Landing         string `json:"landing,omitempty"`
	HistoryScope    string `json:"historyScope,omitempty"`
	Skip            bool   `json:"skip,omitempty"`
	Complete        bool   `json:"complete,omitempty"`
}

// DecideMasterChiefGroupRequest accepts or rejects one current proposal.
type DecideMasterChiefGroupRequest struct {
	ProposalKey string `json:"proposalKey"`
	Decision    string `json:"decision" enum:"accept,reject"`
}

// MasterChiefChairResponse is the harness MasterChief answers with and whether
// its installed version passed the self-test on this build.
type MasterChiefChairResponse struct {
	Saved          bool       `json:"saved"`
	Version        int64      `json:"version"`
	Harness        string     `json:"harness"`
	Model          string     `json:"model"`
	Supported      []string   `json:"supported"`
	Consented      bool       `json:"consented"`
	ConsentAt      *time.Time `json:"consentAt,omitempty"`
	HarnessVersion string     `json:"harnessVersion,omitempty"`
	Certification  string     `json:"certification" enum:"passed,failed,not_run,unavailable"`
	Detail         string     `json:"detail,omitempty"`
	CheckedAt      *time.Time `json:"checkedAt,omitempty"`
}

// SetMasterChiefChairRequest saves the chair and the operator's consent.
type SetMasterChiefChairRequest struct {
	ExpectedVersion *int64 `json:"expectedVersion"`
	Harness         string `json:"harness,omitempty"`
	Model           string `json:"model,omitempty"`
	Consent         bool   `json:"consent"`
}

// MasterChiefRequest is one question MasterChief was asked to answer.
type MasterChiefRequest struct {
	ID                string     `json:"id"`
	ClientKey         string     `json:"clientKey"`
	QuestionMessageID string     `json:"questionMessageId"`
	State             string     `json:"state" enum:"queued,running,answered,failed,cancelled,interrupted,refused"`
	Reason            string     `json:"reason,omitempty"`
	AnswerMessageID   string     `json:"answerMessageId,omitempty"`
	Harness           string     `json:"harness"`
	Model             string     `json:"model"`
	HarnessVersion    string     `json:"harnessVersion,omitempty"`
	EvidenceCount     int        `json:"evidenceCount"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	FinishedAt        *time.Time `json:"finishedAt,omitempty"`
}

// MasterChiefRequestsResponse lists the newest requests first.
type MasterChiefRequestsResponse struct {
	Requests []MasterChiefRequest `json:"requests"`
}

// MasterChiefRequestsParams pages the request list.
type MasterChiefRequestsParams struct {
	Limit int `query:"limit" description:"Page size, 1 to 100; default 20."`
}

// AskMasterChiefRequest asks MasterChief to answer one operator message.
type AskMasterChiefRequest struct {
	ClientKey string `json:"clientKey"`
	MessageID string `json:"messageId"`
}

// MasterChiefRequestReceipt is the stored request; Created is false on a replay.
type MasterChiefRequestReceipt struct {
	Request MasterChiefRequest `json:"request"`
	Created bool               `json:"created"`
}

// MasterChiefRequestPath names one request.
type MasterChiefRequestPath struct {
	RequestID string `path:"requestId"`
}

// MasterChiefIntent is one operator action frozen for review and carried out
// at most once. Text is the exact instruction that would be sent.
type MasterChiefIntent struct {
	ID          string     `json:"id"`
	ClientKey   string     `json:"clientKey"`
	Kind        string     `json:"kind" enum:"instruct,wake"`
	State       string     `json:"state" enum:"prepared,confirmed,handed_off,uncertain,failed,cancelled,expired,stale"`
	Reason      string     `json:"reason,omitempty"`
	ProjectID   string     `json:"projectId"`
	ProjectName string     `json:"projectName"`
	SessionID   string     `json:"sessionId"`
	Generation  string     `json:"generation"`
	Permissions string     `json:"permissions,omitempty"`
	MessageID   string     `json:"messageId,omitempty"`
	RequestID   string     `json:"requestId,omitempty"`
	Text        string     `json:"text,omitempty"`
	PayloadHash string     `json:"payloadHash"`
	WakeKind    string     `json:"wakeKind,omitempty" enum:"resume,restore,create,none,manual"`
	Version     int64      `json:"version"`
	Receipt     string     `json:"receipt,omitempty"`
	Progress    string     `json:"progress,omitempty" description:"Where a handed-off instruction stands in the project's own turn: accepted, started, completed, failed, interrupted or cancelled"`
	ExpiresAt   time.Time  `json:"expiresAt"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	DecidedAt   *time.Time `json:"decidedAt,omitempty"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty"`
}

// MasterChiefIntentsResponse lists the newest intents first.
type MasterChiefIntentsResponse struct {
	Intents []MasterChiefIntent `json:"intents"`
}

// MasterChiefIntentsParams pages the intent list.
type MasterChiefIntentsParams struct {
	Limit int `query:"limit" description:"Page size, 1 to 100; default 20."`
}

// MasterChiefIntentPath names one intent.
type MasterChiefIntentPath struct {
	IntentID string `path:"intentId"`
}

// PrepareMasterChiefInstructionRequest freezes one operator message for one
// project. With no projectId, the one project the message mentions is used.
type PrepareMasterChiefInstructionRequest struct {
	ClientKey string `json:"clientKey"`
	MessageID string `json:"messageId"`
	ProjectID string `json:"projectId,omitempty"`
}

// MasterChiefIntentReceipt is the stored intent; Created is false on a replay.
type MasterChiefIntentReceipt struct {
	Intent  MasterChiefIntent `json:"intent"`
	Created bool              `json:"created"`
}

// PrepareMasterChiefWakeRequest asks what waking one project would take.
type PrepareMasterChiefWakeRequest struct {
	ClientKey string `json:"clientKey"`
	ProjectID string `json:"projectId"`
	RequestID string `json:"requestId,omitempty"`
}

// MasterChiefWakeOffer is what waking a project would take. Only a resume
// carries an intent to confirm; the other kinds are manual guidance.
type MasterChiefWakeOffer struct {
	ProjectID    string             `json:"projectId"`
	ProjectName  string             `json:"projectName"`
	Kind         string             `json:"kind" enum:"resume,restore,create,none,manual"`
	Availability string             `json:"availability,omitempty"`
	Reason       string             `json:"reason,omitempty"`
	Intent       *MasterChiefIntent `json:"intent,omitempty"`
	Created      bool               `json:"created"`
}

// ConfirmMasterChiefIntentRequest is the decision on the intent as it was shown.
type ConfirmMasterChiefIntentRequest struct {
	ExpectedVersion *int64 `json:"expectedVersion"`
	PayloadHash     string `json:"payloadHash"`
}

// MasterChiefProvenance binds a project's answer to the consultation, target
// and orchestrator generation that produced it.
type MasterChiefProvenance struct {
	ConsultationID string `json:"consultationId"`
	TargetID       string `json:"targetId"`
	ProjectID      string `json:"projectId"`
	SessionID      string `json:"sessionId"`
	Generation     string `json:"generation"`
	AnchorTurnID   string `json:"anchorTurnId,omitempty"`
	Via            string `json:"via"`
	Late           bool   `json:"late,omitempty" description:"The answer arrived after its deadline and after the round's summary"`
}

// MasterChiefConsultation is one operator question to named projects and
// where each answer stands.
type MasterChiefConsultation struct {
	ID                string                     `json:"id"`
	ClientKey         string                     `json:"clientKey"`
	QuestionMessageID string                     `json:"questionMessageId"`
	Recorded          bool                       `json:"recorded" description:"Recorded facts only: no project is contacted"`
	State             string                     `json:"state" enum:"prepared,open,closed,cancelled,expired"`
	Reason            string                     `json:"reason,omitempty"`
	Version           int64                      `json:"version"`
	PayloadHash       string                     `json:"payloadHash"`
	ExpiresAt         time.Time                  `json:"expiresAt"`
	DeadlineAt        *time.Time                 `json:"deadlineAt,omitempty"`
	SummaryMessageID  string                     `json:"summaryMessageId,omitempty"`
	CreatedAt         time.Time                  `json:"createdAt"`
	UpdatedAt         time.Time                  `json:"updatedAt"`
	ConfirmedAt       *time.Time                 `json:"confirmedAt,omitempty"`
	ClosedAt          *time.Time                 `json:"closedAt,omitempty"`
	Targets           []MasterChiefConsultTarget `json:"targets"`
}

// MasterChiefConsultTarget is one recipient, pinned to the orchestrator
// generation it was shown with.
type MasterChiefConsultTarget struct {
	ID                 string     `json:"id"`
	ProjectID          string     `json:"projectId"`
	ProjectName        string     `json:"projectName"`
	SessionID          string     `json:"sessionId,omitempty"`
	Generation         string     `json:"generation,omitempty"`
	Harness            string     `json:"harness,omitempty"`
	Availability       string     `json:"availability" enum:"active,busy,cold,stopped,absent,unsupported,uncertain"`
	AvailabilityReason string     `json:"availabilityReason,omitempty"`
	State              string     `json:"state" enum:"prepared,held,claimed,submitted,timed_out,answered,unanswered,unavailable,unsupported,recorded,failed,cancelled,uncertain"`
	Reason             string     `json:"reason,omitempty"`
	Attempt            int        `json:"attempt"`
	AnswerMessageID    string     `json:"answerMessageId,omitempty"`
	Late               bool       `json:"late,omitempty"`
	ObservedAt         time.Time  `json:"observedAt"`
	FinishedAt         *time.Time `json:"finishedAt,omitempty"`
}

// MasterChiefConsultationsResponse lists the newest consultations first.
type MasterChiefConsultationsResponse struct {
	Consultations []MasterChiefConsultation `json:"consultations"`
}

// MasterChiefConsultationsParams pages the consultation list.
type MasterChiefConsultationsParams struct {
	Limit int `query:"limit" minimum:"1" maximum:"100"`
}

// MasterChiefConsultationPath names one consultation.
type MasterChiefConsultationPath struct {
	ConsultationID string `path:"consultationId"`
}

// PrepareMasterChiefConsultationRequest names one operator message and the
// projects to ask; with no projectIds, the projects it @mentions.
type PrepareMasterChiefConsultationRequest struct {
	ClientKey  string   `json:"clientKey"`
	MessageID  string   `json:"messageId"`
	ProjectIDs []string `json:"projectIds,omitempty"`
	Recorded   bool     `json:"recorded,omitempty"`
}

// MasterChiefConsultationReceipt is a prepared consultation; Created is false
// when the client key already prepared it.
type MasterChiefConsultationReceipt struct {
	Consultation MasterChiefConsultation `json:"consultation"`
	Created      bool                    `json:"created"`
}

// ConfirmMasterChiefConsultationRequest opens a consultation as it was shown;
// recordedOnly narrows it so no project is contacted.
type ConfirmMasterChiefConsultationRequest struct {
	ExpectedVersion *int64 `json:"expectedVersion"`
	PayloadHash     string `json:"payloadHash"`
	RecordedOnly    bool   `json:"recordedOnly,omitempty"`
}
