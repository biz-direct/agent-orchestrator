package smartrouting

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// ErrCatalogLookup distinguishes storage failures from missing or unusable catalogs.
var ErrCatalogLookup = errors.New("read saved model catalog")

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

type previewCatalog struct {
	snapshot    ports.AgentModelCatalog
	unavailable string
}

func previewChoices(ctx context.Context, out PreviewResult, choices []Choice, higher bool, lookup CatalogLookup) (PreviewResult, error) {
	catalogs := make(map[domain.AgentHarness]previewCatalog)
	rejected := make([]string, 0, len(choices))
	for _, choice := range choices {
		catalog, checked := catalogs[choice.Harness]
		if !checked {
			var err error
			catalog, err = assessCatalog(ctx, choice.Harness, lookup)
			if err != nil {
				return PreviewResult{}, err
			}
			catalogs[choice.Harness] = catalog
		}
		effort, reason := "", catalog.unavailable
		if reason == "" {
			effort, reason = previewChoice(catalog.snapshot, choice, higher)
		}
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

func assessCatalog(ctx context.Context, harness domain.AgentHarness, lookup CatalogLookup) (previewCatalog, error) {
	if lookup == nil {
		return previewCatalog{unavailable: "no saved model catalog available"}, nil
	}
	snapshot, found, err := lookup(ctx, harness)
	if ctx.Err() != nil {
		return previewCatalog{}, ctx.Err()
	}
	if err != nil {
		return previewCatalog{}, errors.Errorf("%w for %s: %w", ErrCatalogLookup, harness, err)
	}
	status := previewCatalog{snapshot: snapshot}
	switch {
	case !found:
		status.unavailable = "no saved model catalog available"
	case snapshot.AgentID != string(harness):
		status.unavailable = "saved model catalog does not match this harness"
	case snapshot.WarningCode == ports.ModelCatalogWarningAuthRequired:
		status.unavailable = "sign-in is required to use the saved model catalog"
	case snapshot.WarningCode == ports.ModelCatalogWarningAuthExpired:
		status.unavailable = "saved model catalog reports expired authentication"
	case snapshot.RefreshState == "error":
		status.unavailable = "saved model catalog failed its last refresh"
	case snapshot.Stale:
		status.unavailable = "saved model catalog is stale"
	case (snapshot.RefreshState == "queued" || snapshot.RefreshState == "refreshing") &&
		(snapshot.LastSuccessAt == nil || snapshot.LastSuccessAt.IsZero()):
		status.unavailable = "no successful saved model discovery yet"
	}
	return status, nil
}

func previewChoice(catalog ports.AgentModelCatalog, choice Choice, higher bool) (effort, reason string) {
	i := slices.IndexFunc(catalog.Models, func(model ports.AgentModelInfo) bool { return model.ID == choice.Model })
	if i < 0 {
		return "", "model is not in the discovered catalog"
	}
	model := catalog.Models[i]
	if model.RequiresVersion != "" {
		return "", "requires CLI version " + model.RequiresVersion + " or newer"
	}
	if model.UnavailableReason != "" ||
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
