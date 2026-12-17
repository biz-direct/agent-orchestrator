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
	Reason          string                 `json:"reason" enum:"manual_override,unknown_explicit_category,project_defaults,no_eligible_choice,approved_choice,subscription_headroom,balanced_choice"`
	Detail          string                 `json:"detail"`
	Pins            []string               `json:"pins,omitempty"`
	Applied         bool                   `json:"applied,omitempty"`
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
}
