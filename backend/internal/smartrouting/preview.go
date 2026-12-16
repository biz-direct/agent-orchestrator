package smartrouting

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// CatalogLookup reads a saved local model discovery result without refreshing it.
type CatalogLookup func(context.Context, domain.AgentHarness) (ports.AgentModelCatalog, bool, error)

// PreviewInput separates manual pins from category and effort recommendations.
type PreviewInput struct {
	Category          string
	SuggestedCategory string
	EffortHint        string
	Harness           string
	Model             string
	Effort            string
	AccountID         string
}

// PreviewResult explains a recommendation or why no candidate was selected.
type PreviewResult struct {
	Category        string            `json:"category,omitempty"`
	CategoryReason  Reason            `json:"categoryReason,omitempty" enum:"category_selected,general_default,unknown_suggestion,unconfigured_fast,unknown_explicit_category"`
	Candidate       *PreviewCandidate `json:"candidate,omitempty"`
	EffectiveEffort string            `json:"effectiveEffort,omitempty"`
	Reason          string            `json:"reason" enum:"manual_override,unknown_explicit_category,project_defaults,no_eligible_choice,approved_choice"`
	Detail          string            `json:"detail"`
}

// PreviewCandidate identifies an approved harness and model.
type PreviewCandidate struct {
	Harness domain.AgentHarness `json:"harness"`
	Model   string              `json:"model"`
}

// Preview evaluates a project policy against saved model discovery results.
func Preview(ctx context.Context, projectRoot string, input PreviewInput, lookup CatalogLookup) (PreviewResult, error) {
	if input.Harness != "" || input.Model != "" || input.Effort != "" || input.AccountID != "" {
		return PreviewResult{Reason: "manual_override", Detail: "Manual pins take precedence; no routing candidate was selected."}, nil
	}
	policy, err := Load(ctx, projectRoot)
	if err != nil {
		return PreviewResult{}, err
	}
	plan := policy.Plan(input.Category, input.SuggestedCategory)
	out := PreviewResult{Category: plan.Category.ID, CategoryReason: plan.Reason}
	switch {
	case plan.Reason == UnknownExplicit:
		out.Reason = string(UnknownExplicit)
		out.Detail = "The requested category is not defined in the project policy."
	case len(plan.Category.Choices) == 0:
		out.Reason = "project_defaults"
		out.Detail = "General has no approved choices; keep the existing worker defaults."
	default:
		return previewChoices(ctx, out, plan.Category.Choices, input.EffortHint == "higher", lookup)
	}
	return out, nil
}

func previewChoices(ctx context.Context, out PreviewResult, choices []Choice, higher bool, lookup CatalogLookup) (PreviewResult, error) {
	catalogs := make(map[domain.AgentHarness]ports.AgentModelCatalog)
	rejected := make([]string, 0, len(choices))
	for _, choice := range choices {
		catalog, checked := catalogs[choice.Harness]
		if !checked && lookup != nil {
			snapshot, found, err := lookup(ctx, choice.Harness)
			if ctx.Err() != nil {
				return PreviewResult{}, ctx.Err()
			}
			if err == nil && found && !snapshot.Stale && snapshot.WarningCode == "" &&
				(snapshot.RefreshState == "" || snapshot.RefreshState == "idle") {
				catalog = snapshot
			}
			catalogs[choice.Harness] = catalog
		}
		effort, reason := previewChoice(catalog, choice, higher)
		if reason != "" {
			rejected = append(rejected, fmt.Sprintf("%s / %s: %s", choice.Harness, choice.Model, reason))
			continue
		}
		out.Candidate = &PreviewCandidate{Harness: choice.Harness, Model: choice.Model}
		out.EffectiveEffort = effort
		out.Reason = "approved_choice"
		out.Detail = "First approved choice supported by saved local discovery."
		if len(rejected) > 0 {
			out.Detail += " Skipped: " + strings.Join(rejected, "; ") + "."
		}
		return out, nil
	}
	out.Reason = "no_eligible_choice"
	out.Detail = "No approved choice could be evaluated as available: " + strings.Join(rejected, "; ") + "."
	return out, nil
}

func previewChoice(catalog ports.AgentModelCatalog, choice Choice, higher bool) (effort, reason string) {
	if catalog.AgentID != string(choice.Harness) {
		return "", "no usable saved model catalog"
	}
	i := slices.IndexFunc(catalog.Models, func(model ports.AgentModelInfo) bool { return model.ID == choice.Model })
	if i < 0 {
		return "", "model is not in the discovered catalog"
	}
	model := catalog.Models[i]
	if model.RequiresVersion != "" || model.UnavailableReason != "" ||
		(len(catalog.RunnableModels) > 0 && !slices.Contains(catalog.RunnableModels, choice.Model)) {
		return "", "model is not currently selectable in the saved catalog"
	}
	effort = choice.Effort
	if higher && choice.HigherEffort != "" {
		effort = choice.HigherEffort
	}
	if effort == "" {
		return model.DefaultEffort, ""
	}
	if !slices.Contains(model.Efforts, effort) {
		return "", fmt.Sprintf("model does not support effort %q", effort)
	}
	return effort, ""
}
