package domain

import "time"

// MasterChief is the one optional command-center identity of a local data root.
// Epoch changes on every pause and resume so work started under an older epoch
// can be fenced; Version guards concurrent settings writes.
type MasterChief struct {
	ChiefID      string
	HomeThreadID string
	Active       bool
	Epoch        int64
	Version      int64
	ActivatedAt  *time.Time
	PausedAt     *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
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
)

// Mutates reports whether the action changes durable MasterChief state.
func (a MasterChiefAction) Mutates() bool {
	switch a {
	case MasterChiefActionActivate, MasterChiefActionPause, MasterChiefActionInboxUpdate:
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
