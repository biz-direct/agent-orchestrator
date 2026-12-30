package domain

import "time"

// SmartRoutingMode controls whether new local workers use route decisions.
type SmartRoutingMode string

// SmartRoutingOff, SmartRoutingPreview, and SmartRoutingOn are the supported modes.
const (
	SmartRoutingOff     SmartRoutingMode = "off"
	SmartRoutingPreview SmartRoutingMode = "preview"
	SmartRoutingOn      SmartRoutingMode = "on"
)

// SmartRoutingConfig is the project's opt-in setting.
type SmartRoutingConfig struct {
	Mode SmartRoutingMode `json:"mode" enum:"off,preview,on"`
}

// RoutingCategoryReason explains how the selected category resolved.
type RoutingCategoryReason string

// RoutePreviewResult is the decision shared by project preview and task state.
type RoutePreviewResult struct {
	LogSelection    string                 `json:"-"`
	LogCandidates   []RoutingLogCandidate  `json:"-"`
	LogAccountID    string                 `json:"-"`
	Category        string                 `json:"category,omitempty"`
	CategoryReason  RoutingCategoryReason  `json:"categoryReason,omitempty" enum:"category_selected,general_default,unknown_suggestion,unconfigured_fast,unknown_explicit_category"`
	Candidate       *RoutePreviewCandidate `json:"candidate,omitempty"`
	Candidates      []RouteCandidateUsage  `json:"candidates,omitempty"`
	EffectiveEffort string                 `json:"effectiveEffort,omitempty"`
	Reason          string                 `json:"reason" enum:"manual_override,unknown_explicit_category,project_defaults,no_eligible_choice,approved_choice,subscription_headroom,balanced_choice,server_placement"`
	Detail          string                 `json:"detail"`
	// EarliestResetAt is when the first used-up approved account has room
	// again; set only when no choice was picked because every one is used up.
	EarliestResetAt *time.Time `json:"earliestResetAt,omitempty"`
	// RoomInCategories names the policy's other categories that would pick a
	// choice now; set only when this one picked none. Routing suggests them
	// and never switches category by itself.
	RoomInCategories []string `json:"roomInCategories,omitempty"`
	Pins             []string `json:"pins,omitempty"`
	Applied          bool     `json:"applied,omitempty"`
}

// RoutePreviewCandidate names an approved harness and model.
type RoutePreviewCandidate struct {
	Harness     AgentHarness `json:"harness"`
	Model       string       `json:"model"`
	AccountID   string       `json:"accountId,omitempty"`
	AccountName string       `json:"accountName,omitempty"`
}

// RouteCandidateUsage records the subscription and live load used to score a choice.
type RouteCandidateUsage struct {
	RoutePreviewCandidate
	Window           string     `json:"window,omitempty"`
	ResetsAt         *time.Time `json:"resetsAt,omitempty"`
	RemainingPercent *float64   `json:"remainingPercent,omitempty"`
	LiveWorkers      int        `json:"liveWorkers"`
	Weight           float64    `json:"weight"`
	// Reserve marks an account with under a tenth of a window left. It is
	// picked only when no account with more room, or unknown usage, remains.
	Reserve bool `json:"reserve,omitempty"`
	// PlanSize is the account's plan as a multiple of the provider's base
	// plan, an estimate; set only when it differs from 1 and so changed the
	// weight.
	PlanSize float64 `json:"planSize,omitempty" minimum:"0"`
}

// AllUsedUp reports a decision that picked no choice only because every
// eligible account is used up: such a start may wait until one has room. A
// category with no choices, or a policy that could not be read, is not.
func (r RoutePreviewResult) AllUsedUp() bool {
	if r.Candidate != nil || r.Reason != "no_eligible_choice" || r.CategoryReason == "unconfigured_fast" || len(r.Candidates) == 0 {
		return false
	}
	for _, c := range r.Candidates {
		if c.Weight > 0 {
			return false
		}
	}
	return true
}
