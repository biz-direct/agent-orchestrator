package smartrouting

import "github.com/aoagents/agent-orchestrator/backend/internal/domain"

// Reason explains how a category request resolved.
type Reason = domain.RoutingCategoryReason

// CategorySelected and the other reason codes describe category resolution.
const (
	CategorySelected  Reason = "category_selected"
	GeneralDefault    Reason = "general_default"
	UnknownSuggestion Reason = "unknown_suggestion"
	UnconfiguredFast  Reason = "unconfigured_fast"
	UnknownExplicit   Reason = "unknown_explicit_category"
)

// Plan contains category choices, not a live model or account selection.
type Plan struct {
	Category Category
	Reason   Reason
}

// Plan resolves an explicit request before a suggestion, without launching anything.
func (p Policy) Plan(explicit, suggestion string) Plan {
	general, _ := p.category(General)
	id := suggestion
	if explicit != "" {
		id = explicit
	}
	if id == "" {
		return Plan{Category: general, Reason: GeneralDefault}
	}
	category, ok := p.category(id)
	if !ok {
		if explicit != "" {
			return Plan{Reason: UnknownExplicit}
		}
		return Plan{Category: general, Reason: UnknownSuggestion}
	}
	if id == Fast && len(category.Choices) == 0 {
		return Plan{Category: general, Reason: UnconfiguredFast}
	}
	return Plan{Category: category, Reason: CategorySelected}
}
