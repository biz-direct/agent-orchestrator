package domain

import "time"

// MasterChief is the one optional command-center identity of a local data root.
// Epoch changes on every pause and resume so work started under an older epoch
// can be fenced; Version guards concurrent settings writes.
type MasterChief struct {
	ChiefID      string
	HomeThreadID string
	// SessionID is the agent session MasterChief runs in; empty before its first start.
	SessionID   SessionID
	Active      bool
	Epoch       int64
	Version     int64
	ActivatedAt *time.Time
	PausedAt    *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// MasterChiefState is the installation state derived from the identity row.
type MasterChiefState string

// Installation states.
const (
	MasterChiefOff    MasterChiefState = "off"
	MasterChiefActive MasterChiefState = "active"
	MasterChiefPaused MasterChiefState = "paused"
)

// MasterChiefAction is one operation the MasterChief policy decides on.
type MasterChiefAction string

// Policy actions.
const (
	MasterChiefActionRead        MasterChiefAction = "read"
	MasterChiefActionActivate    MasterChiefAction = "activate"
	MasterChiefActionPause       MasterChiefAction = "pause"
	MasterChiefActionInspect     MasterChiefAction = "inspect"
	MasterChiefActionBriefing    MasterChiefAction = "briefing"
	MasterChiefActionInboxRead   MasterChiefAction = "inbox_read"
	MasterChiefActionInboxUpdate MasterChiefAction = "inbox_update"
	MasterChiefActionConsult     MasterChiefAction = "consult"
	MasterChiefActionModelEgress MasterChiefAction = "model_egress"
	MasterChiefActionThreadRead  MasterChiefAction = "thread_read"
	MasterChiefActionThreadWrite MasterChiefAction = "thread_write"
	MasterChiefActionCapacity    MasterChiefAction = "capacity_read"
	MasterChiefActionSetCapacity MasterChiefAction = "capacity_update"
	MasterChiefActionAdmit       MasterChiefAction = "admit"
	MasterChiefActionSetupRead   MasterChiefAction = "setup_read"
	MasterChiefActionSetupUpdate MasterChiefAction = "setup_update"
	MasterChiefActionChairRead   MasterChiefAction = "chair_read"
	MasterChiefActionChairUpdate MasterChiefAction = "chair_update"
	MasterChiefActionAsk         MasterChiefAction = "ask"
	MasterChiefActionAskCancel   MasterChiefAction = "ask_cancel"
	MasterChiefActionInstruct    MasterChiefAction = "instruct"
	MasterChiefActionWake        MasterChiefAction = "wake"
	MasterChiefActionIntentRead  MasterChiefAction = "intent_read"
	MasterChiefActionIntentClose MasterChiefAction = "intent_cancel"
)

// Mutates reports whether the action changes durable MasterChief state.
func (a MasterChiefAction) Mutates() bool {
	switch a {
	case MasterChiefActionActivate, MasterChiefActionPause, MasterChiefActionInboxUpdate,
		MasterChiefActionThreadWrite, MasterChiefActionSetCapacity, MasterChiefActionSetupUpdate,
		MasterChiefActionChairUpdate, MasterChiefActionAsk, MasterChiefActionAskCancel,
		MasterChiefActionInstruct, MasterChiefActionWake, MasterChiefActionIntentClose:
		return true
	}
	return false
}

// MasterChiefReason is the safe, content-free reason of a policy decision.
type MasterChiefReason string

// Decision reasons.
const (
	MasterChiefReasonAllowed                 MasterChiefReason = "allowed"
	MasterChiefReasonNotActive               MasterChiefReason = "not_active"
	MasterChiefReasonPaused                  MasterChiefReason = "paused"
	MasterChiefReasonScopeDenied             MasterChiefReason = "scope_denied"
	MasterChiefReasonChannelDenied           MasterChiefReason = "channel_denied"
	MasterChiefReasonAgentCaller             MasterChiefReason = "agent_caller"
	MasterChiefReasonUnsupportedConsultation MasterChiefReason = "unsupported_consultation"
	MasterChiefReasonNoCertifiedModel        MasterChiefReason = "no_certified_model"
	MasterChiefReasonNoConsent               MasterChiefReason = "no_consent"
)

// MasterChiefCallerKind is how the policy classified the caller, from transport facts only.
type MasterChiefCallerKind string

// Caller kinds.
const (
	MasterChiefCallerLocal MasterChiefCallerKind = "local"
	MasterChiefCallerAgent MasterChiefCallerKind = "agent"
	MasterChiefCallerGrant MasterChiefCallerKind = "grant"
	MasterChiefCallerLAN   MasterChiefCallerKind = "lan"
)

// MasterChiefDecision is one redacted policy record: no text, names or targets.
// EgressProvider names the provider account evidence would go to, empty when none.
type MasterChiefDecision struct {
	ID                  string
	RequestID           string
	Action              MasterChiefAction
	Allowed             bool
	Reason              MasterChiefReason
	CallerKind          MasterChiefCallerKind
	Epoch               int64
	EgressProvider      string
	EgressEvidenceCount int
	CreatedAt           time.Time
}

// OrchestratorAvailability is what a passive read can say about a project's orchestrator.
type OrchestratorAvailability string

// Availability values.
const (
	OrchestratorAvailable   OrchestratorAvailability = "active"
	OrchestratorBusy        OrchestratorAvailability = "busy"
	OrchestratorCold        OrchestratorAvailability = "cold"
	OrchestratorStopped     OrchestratorAvailability = "stopped"
	OrchestratorAbsent      OrchestratorAvailability = "absent"
	OrchestratorUnsupported OrchestratorAvailability = "unsupported"
	OrchestratorUncertain   OrchestratorAvailability = "uncertain"
)

// ProjectAvailability is one project's orchestrator as seen without touching it.
type ProjectAvailability struct {
	ProjectID    ProjectID
	ProjectName  string
	Availability OrchestratorAvailability
	// Reason narrows Availability, such as hibernated or parked for cold.
	Reason string
	// Orchestrator is nil when the project has none to name.
	Orchestrator *OrchestratorTarget
	// Candidates counts live orchestrator sessions; more than one is uncertain.
	Candidates int
	ObservedAt time.Time
}

// OrchestratorTarget pins one orchestrator session. Generation changes when the
// session is restored, so a replacement or a restart is never its predecessor.
type OrchestratorTarget struct {
	SessionID                    SessionID
	Generation                   string
	Harness                      AgentHarness
	Mode                         SessionMode
	Status                       SessionStatus
	EvidenceAt                   time.Time
	ProviderConversationID       string
	LatestFinishedProviderTurnID string
	LatestFinishedTurnAt         *time.Time
}

// MasterChiefCategory ranks evidence in the briefing and the decision inbox.
type MasterChiefCategory string

// MasterChief categories, most urgent first.
const (
	MasterChiefCategoryUrgent        MasterChiefCategory = "urgent"
	MasterChiefCategoryDecision      MasterChiefCategory = "decision"
	MasterChiefCategoryInformational MasterChiefCategory = "informational"
	MasterChiefCategoryBackground    MasterChiefCategory = "background"
)

// Rank orders categories, most pressing first.
func (c MasterChiefCategory) Rank() int {
	switch c {
	case MasterChiefCategoryUrgent:
		return 0
	case MasterChiefCategoryDecision:
		return 1
	case MasterChiefCategoryInformational:
		return 2
	default:
		return 3
	}
}

// NeedsYou reports whether the category asks for the person.
func (c MasterChiefCategory) NeedsYou() bool {
	return c == MasterChiefCategoryUrgent || c == MasterChiefCategoryDecision
}

// CategoryOfReport maps a worker report state to its category.
func CategoryOfReport(state ReportState) MasterChiefCategory {
	switch state {
	case ReportSilent:
		return MasterChiefCategoryUrgent
	case ReportBlocked, ReportNeedsInput, ReportStuck:
		return MasterChiefCategoryDecision
	case ReportDone:
		return MasterChiefCategoryInformational
	default:
		return MasterChiefCategoryBackground
	}
}

// WorkerLatestReport is a live worker with its newest state report, if any.
type WorkerLatestReport struct {
	SessionID   SessionID
	ProjectID   ProjectID
	DisplayName string
	OwnerName   string
	Num         int64
	ReportID    string
	ReportState ReportState
	ReportNote  string
	ReportedAt  *time.Time
}

// SourceReport is one state report of a session, as the source drawer shows it.
type SourceReport struct {
	ID          string
	State       ReportState
	Note        string
	CreatedAt   time.Time
	RepeatCount int64
}

// InboxState is the stored handling state of an inbox item.
type InboxState string

// Inbox handling states.
const (
	InboxOpen         InboxState = "open"
	InboxAcknowledged InboxState = "acknowledged"
	InboxSnoozed      InboxState = "snoozed"
	InboxResolved     InboxState = "resolved"
)

// InboxExplanation says why MasterChief last changed an item's state.
type InboxExplanation string

// Inbox explanations for a change the person did not make.
const (
	InboxExplainNone      InboxExplanation = ""
	InboxExplainNewReport InboxExplanation = "new_blocker"
	InboxExplainProgress  InboxExplanation = "progress_reported"
)

// InboxItem is one source (a reporting session) in the decision inbox. Revision
// is the newest report MasterChief has taken from that source.
type InboxItem struct {
	ID          string
	ProjectID   ProjectID
	SessionID   SessionID
	Revision    string
	ReportState ReportState
	Category    MasterChiefCategory
	State       InboxState
	SnoozeUntil *time.Time
	Explanation InboxExplanation
	Version     int64
	SourceAt    time.Time
	FirstSeenAt time.Time
	UpdatedAt   time.Time
	ResolvedAt  *time.Time
}

// EffectiveState is the state to show at now: a snooze that has run out is open.
func (i InboxItem) EffectiveState(now time.Time) InboxState {
	if i.State == InboxSnoozed && i.SnoozeUntil != nil && !now.Before(*i.SnoozeUntil) {
		return InboxOpen
	}
	return i.State
}

// MasterChiefAuthorKind says who wrote a MasterChief message.
type MasterChiefAuthorKind string

// Message authors.
const (
	MasterChiefAuthorOperator MasterChiefAuthorKind = "operator"
	MasterChiefAuthorChief    MasterChiefAuthorKind = "chief"
	MasterChiefAuthorProject  MasterChiefAuthorKind = "project"
)

// MasterChiefMessage is one durable turn of a MasterChief thread. Sequence is
// its position in the thread; ClientKey makes a retried submission idempotent
// within its author.
type MasterChiefMessage struct {
	ID          string
	ThreadID    string
	Sequence    int64
	AuthorKind  MasterChiefAuthorKind
	AuthorID    string
	AuthorLabel string
	ClientKey   string
	ReplyToID   string
	Channel     string
	Text        string
	// ClaimsJSON is a chief answer's validated claims; empty for operator messages.
	ClaimsJSON string
	// ProvenanceJSON binds a project's answer to the consultation that asked it.
	ProvenanceJSON string
	CreatedAt      time.Time
}

// MasterChiefCapacity is the operator's ceiling on optional MasterChief work.
// A nil SpendCeilingCents means no monetary ceiling is required.
type MasterChiefCapacity struct {
	MaxConcurrent     int
	WindowUnits       int
	Window            time.Duration
	SpendCeilingCents *int64
	Version           int64
	UpdatedAt         *time.Time
}

// ReservationState is where a reservation of optional work stands.
type ReservationState string

// Reservation states. Uncertain work may have reached a provider; it keeps its
// units until it is settled.
const (
	ReservationHeld      ReservationState = "held"
	ReservationRunning   ReservationState = "running"
	ReservationSettled   ReservationState = "settled"
	ReservationReleased  ReservationState = "released"
	ReservationUncertain ReservationState = "uncertain"
)

// MasterChiefReservation is one admitted unit of optional work. Its units
// count against the window it was admitted in, whenever it settles.
type MasterChiefReservation struct {
	ID           string
	RequestKey   string
	Purpose      string
	Units        int
	State        ReservationState
	Epoch        int64
	WindowStart  time.Time
	UsageKnown   bool
	InputTokens  *int64
	OutputTokens *int64
	Reason       string
	CreatedAt    time.Time
	StartedAt    *time.Time
	FinishedAt   *time.Time
	UpdatedAt    time.Time
}

// MasterChiefHoldReason says why optional work was not admitted.
type MasterChiefHoldReason string

// Hold reasons.
const (
	HoldNone              MasterChiefHoldReason = ""
	HoldConcurrencyFull   MasterChiefHoldReason = "concurrency_full"
	HoldWindowExhausted   MasterChiefHoldReason = "window_exhausted"
	HoldNoEnforceableCost MasterChiefHoldReason = "no_enforceable_bound"
	HoldPaused            MasterChiefHoldReason = "paused"
)

// MasterChiefAdmission is the result of one admission attempt, decided in one
// transaction against every cap.
type MasterChiefAdmission struct {
	Reservation  MasterChiefReservation
	Admitted     bool
	Deduplicated bool
	Hold         MasterChiefHoldReason
	Capacity     MasterChiefCapacity
	Active       int
	WindowUsed   int
}

// MasterChiefSetupStep is where guided setup stands.
type MasterChiefSetupStep string

// Guided setup steps, in order.
const (
	SetupStepDiscovery  MasterChiefSetupStep = "discovery"
	SetupStepGoals      MasterChiefSetupStep = "goals"
	SetupStepQuietHours MasterChiefSetupStep = "quiet_hours"
	SetupStepLanding    MasterChiefSetupStep = "landing"
	SetupStepHistory    MasterChiefSetupStep = "history"
	SetupStepGroups     MasterChiefSetupStep = "groups"
	SetupStepDone       MasterChiefSetupStep = "done"
)

// MasterChiefLanding is the page the desktop app opens on.
type MasterChiefLanding string

// Landing choices.
const (
	LandingUnchanged   MasterChiefLanding = "unchanged"
	LandingMasterChief MasterChiefLanding = "masterchief"
)

// HistoryScopeActive reads only the live organization: no old or archived transcript.
const HistoryScopeActive = "active"

// MasterChiefSetup is the operator's guided-setup choices. Version 0 means none were saved.
type MasterChiefSetup struct {
	Step         MasterChiefSetupStep
	Goals        string
	QuietStart   string
	QuietEnd     string
	Landing      MasterChiefLanding
	HistoryScope string
	SkippedAt    *time.Time
	CompletedAt  *time.Time
	Version      int64
	UpdatedAt    *time.Time
}

// Group decisions on a proposed grouping.
const (
	GroupAccepted = "accepted"
	GroupRejected = "rejected"
)

// MasterChiefGroup is an operator decision on a proposed project grouping.
// Members bind to a project's registration, so a re-registered project is new.
type MasterChiefGroup struct {
	ID          string
	ProposalKey string
	Name        string
	State       string
	DecidedAt   time.Time
	Projects    []MasterChiefGroupProject
}

// MasterChiefGroupProject is one accepted member of a group.
type MasterChiefGroupProject struct {
	ProjectID    ProjectID
	RegisteredAt time.Time
}

// MasterChiefChair is the harness and model MasterChief answers with, and the
// operator's consent to send evidence to that provider.
type MasterChiefChair struct {
	Harness         AgentHarness
	Model           string
	ConsentProvider string
	ConsentAt       *time.Time
	Version         int64
	UpdatedAt       *time.Time
}

// MasterChiefCertification is the self-test result for one harness version on one AO build.
type MasterChiefCertification struct {
	Harness        AgentHarness
	HarnessVersion string
	AOVersion      string
	Passed         bool
	Detail         string
	CheckedAt      time.Time
}

// MasterChiefRequestState is where one question to MasterChief stands.
type MasterChiefRequestState string

// Request states.
const (
	RequestQueued      MasterChiefRequestState = "queued"
	RequestRunning     MasterChiefRequestState = "running"
	RequestAnswered    MasterChiefRequestState = "answered"
	RequestFailed      MasterChiefRequestState = "failed"
	RequestCancelled   MasterChiefRequestState = "cancelled"
	RequestInterrupted MasterChiefRequestState = "interrupted"
	RequestRefused     MasterChiefRequestState = "refused"
)

// Terminal reports whether no more work happens for the request.
func (s MasterChiefRequestState) Terminal() bool {
	return s != RequestQueued && s != RequestRunning
}

// MasterChiefRequest is one question the operator asked MasterChief to answer.
type MasterChiefRequest struct {
	ID                string
	ClientKey         string
	QuestionMessageID string
	State             MasterChiefRequestState
	Reason            string
	ReservationID     string
	AnswerMessageID   string
	Harness           AgentHarness
	Model             string
	HarnessVersion    string
	EvidenceCount     int
	CreatedAt         time.Time
	UpdatedAt         time.Time
	FinishedAt        *time.Time
}

// MasterChiefIntentKind is what a confirmed intent does once.
type MasterChiefIntentKind string

// Intent kinds.
const (
	IntentInstruct MasterChiefIntentKind = "instruct"
	IntentWake     MasterChiefIntentKind = "wake"
)

// MasterChiefIntentState is where one single-use intent stands.
type MasterChiefIntentState string

// Intent states. Confirmed means its one handoff is under way.
const (
	IntentPrepared  MasterChiefIntentState = "prepared"
	IntentConfirmed MasterChiefIntentState = "confirmed"
	IntentHandedOff MasterChiefIntentState = "handed_off"
	IntentUncertain MasterChiefIntentState = "uncertain"
	IntentFailed    MasterChiefIntentState = "failed"
	IntentCancelled MasterChiefIntentState = "cancelled"
	IntentExpired   MasterChiefIntentState = "expired"
	IntentStale     MasterChiefIntentState = "stale"
)

// Open reports whether the intent can still be confirmed or cancelled.
func (s MasterChiefIntentState) Open() bool { return s == IntentPrepared }

// MasterChiefWakeKind says what waking a target would take.
type MasterChiefWakeKind string

// Wake kinds. Only resume is carried out; the rest are manual guidance.
const (
	WakeResume  MasterChiefWakeKind = "resume"
	WakeRestore MasterChiefWakeKind = "restore"
	WakeCreate  MasterChiefWakeKind = "create"
	WakeNone    MasterChiefWakeKind = "none"
	WakeManual  MasterChiefWakeKind = "manual"
)

// MasterChiefIntent is one operator action frozen for review and confirmed at
// most once: the exact text and target generation it was shown with.
type MasterChiefIntent struct {
	ID          string
	ClientKey   string
	Kind        MasterChiefIntentKind
	State       MasterChiefIntentState
	Reason      string
	ProjectID   ProjectID
	ProjectName string
	SessionID   SessionID
	Generation  string
	Permissions PermissionMode
	MessageID   string
	RequestID   string
	Text        string
	PayloadHash string
	WakeKind    MasterChiefWakeKind
	Epoch       int64
	Version     int64
	Receipt     string
	ExpiresAt   time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DecidedAt   *time.Time
	FinishedAt  *time.Time
}

// MasterChiefProvenance binds a project answer to the exact question, target
// and orchestrator generation that produced it.
type MasterChiefProvenance struct {
	ConsultationID string    `json:"consultationId"`
	TargetID       string    `json:"targetId"`
	ProjectID      ProjectID `json:"projectId"`
	SessionID      SessionID `json:"sessionId"`
	Generation     string    `json:"generation"`
	AnchorTurnID   string    `json:"anchorTurnId,omitempty"`
	Via            string    `json:"via"`
	Late           bool      `json:"late,omitempty"`
}

// MasterChiefConsultationState is a consultation's lifecycle.
type MasterChiefConsultationState string

// Consultation states.
const (
	ConsultationPrepared  MasterChiefConsultationState = "prepared"
	ConsultationOpen      MasterChiefConsultationState = "open"
	ConsultationClosed    MasterChiefConsultationState = "closed"
	ConsultationCancelled MasterChiefConsultationState = "cancelled"
	ConsultationExpired   MasterChiefConsultationState = "expired"
)

// MasterChiefTargetState is one recipient's progress in a consultation.
type MasterChiefTargetState string

// Target states.
const (
	TargetPrepared    MasterChiefTargetState = "prepared"
	TargetHeld        MasterChiefTargetState = "held"
	TargetClaimed     MasterChiefTargetState = "claimed"
	TargetSubmitted   MasterChiefTargetState = "submitted"
	TargetTimedOut    MasterChiefTargetState = "timed_out"
	TargetAnswered    MasterChiefTargetState = "answered"
	TargetUnanswered  MasterChiefTargetState = "unanswered"
	TargetUnavailable MasterChiefTargetState = "unavailable"
	TargetUnsupported MasterChiefTargetState = "unsupported"
	TargetRecorded    MasterChiefTargetState = "recorded"
	TargetFailed      MasterChiefTargetState = "failed"
	TargetCancelled   MasterChiefTargetState = "cancelled"
	TargetUncertain   MasterChiefTargetState = "uncertain"
)

// Settled reports a target the round summary can describe as it is.
func (s MasterChiefTargetState) Settled() bool {
	switch s {
	case TargetPrepared, TargetHeld, TargetClaimed, TargetSubmitted:
		return false
	}
	return true
}

// MasterChiefConsultation is one operator question to named projects.
type MasterChiefConsultation struct {
	ID                string
	ClientKey         string
	QuestionMessageID string
	Recorded          bool
	State             MasterChiefConsultationState
	Reason            string
	Epoch             int64
	Version           int64
	PayloadHash       string
	ExpiresAt         time.Time
	DeadlineAt        *time.Time
	SummaryMessageID  string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	ConfirmedAt       *time.Time
	ClosedAt          *time.Time
	Targets           []MasterChiefConsultTarget
}

// MasterChiefConsultTarget is one recipient pinned to the orchestrator
// generation it was shown with.
type MasterChiefConsultTarget struct {
	ID                     string
	ConsultationID         string
	Position               int
	ProjectID              ProjectID
	ProjectName            string
	SessionID              SessionID
	Generation             string
	Harness                AgentHarness
	ProviderConversationID string
	AnchorTurnID           string
	Availability           OrchestratorAvailability
	AvailabilityReason     string
	State                  MasterChiefTargetState
	Reason                 string
	Attempt                int
	ReservationID          string
	AnswerMessageID        string
	Late                   bool
	ObservedAt             time.Time
	ClaimedAt              *time.Time
	SubmittedAt            *time.Time
	FinishedAt             *time.Time
	CreatedAt              time.Time
	UpdatedAt              time.Time
}
