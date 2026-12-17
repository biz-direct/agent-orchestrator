package domain

// ChainIssue holds tracker evidence about a ticket’s closure and dependencies.
type ChainIssue struct {
	Closed     bool
	Cancelled  bool
	ClosingPR  string
	ClosingSHA string
	BlockedBy  []ChainIssueLink
	Dependents []ChainIssueLink
}

// ChainIssueLink identifies one dependency and its latest closure state.
type ChainIssueLink struct {
	Repository string
	Number     int
	Closed     bool
}

// IssueChain holds the durable state of an opted-in ticket chain.
type IssueChain struct {
	ID         SessionID          `json:"id"`
	ProjectID  ProjectID          `json:"projectId"`
	WorkerID   SessionID          `json:"workerId"`
	Repository string             `json:"repository"`
	Issue      int                `json:"issue"`
	Ordered    bool               `json:"ordered"`
	Fresh      bool               `json:"freshWorker"`
	Paused     bool               `json:"paused"`
	Finished   bool               `json:"finished"`
	Reason     string             `json:"reason"`
	Remaining  []int              `json:"remaining,omitempty"`
	Completed  []int              `json:"completed,omitempty"`
	PriorPRs   []string           `json:"priorPrs,omitempty"`
	Handoff    *IssueChainHandoff `json:"handoff,omitempty"`
	Notice     *IssueChainNotice  `json:"notice,omitempty"`
	Sequence   int                `json:"sequence"`
}

// IssueChainHandoff reserves the next issue and records a possibly attempted delivery.
type IssueChainHandoff struct {
	Issue     int         `json:"issue"`
	Attempted bool        `json:"attempted"`
	LaunchID  string      `json:"launchId,omitempty"`
	Mode      SessionMode `json:"mode,omitempty"`
	Context   string      `json:"context,omitempty"`
}

// IssueChainNotice holds the pending report for a chain transition.
type IssueChainNotice struct {
	WorkerID SessionID `json:"workerId"`
	Note     string    `json:"note"`
}
