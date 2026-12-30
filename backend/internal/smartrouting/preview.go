package smartrouting

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// CatalogLookup reads a saved local model discovery result without refreshing it.
type CatalogLookup func(context.Context, domain.AgentHarness) (ports.AgentModelCatalog, bool, error)

// CatalogUnavailable is a CatalogLookup error whose text is shown as the reason the harness cannot be used.
type CatalogUnavailable string

func (c CatalogUnavailable) Error() string { return string(c) }

// QuotaLookup returns saved subscription limits or a reason the harness is ineligible.
type QuotaLookup func(context.Context, domain.AgentHarness) (limits *domain.AgentAccountLimits, unavailable string)

// PreviewSources supplies saved observations and an optional account check for launches.
type PreviewSources struct {
	captureLog      bool
	Catalog         CatalogLookup
	Quota           QuotaLookup
	Accounts        func(context.Context, domain.AgentHarness) ([]RoutingAccount, string, error)
	ValidateAccount func(context.Context, domain.AgentHarness, string) error
	Now             time.Time
	// Clock, when set, is read again after Accounts returns: a reading the
	// account source took on the way (a re-read of a used-up account) must not
	// look newer than the time it is scored at. Scoring itself never reads it.
	Clock         func() time.Time
	WorkerDefault func(context.Context) Choice
}

// afterRead is the time to score readings at once an account source returned.
func (s PreviewSources) afterRead() time.Time {
	if s.Clock != nil {
		if now := s.Clock(); now.After(s.Now) {
			return now
		}
	}
	return s.Now
}

// PreviewInput separates manual pins from category and effort recommendations.
type PreviewInput struct {
	Category             string
	SuggestedCategory    string
	EffortHint           string
	Harness              string
	Model                string
	Effort               string
	EffortPinned         bool
	StartSettingsPinned  bool
	AccountID            string
	CaptureLog           bool
	VerifyLaunchAccount  bool
	WorkerDefaultHarness func(context.Context) domain.AgentHarness
}

// PreviewResult is the read-only selector's decision.
type PreviewResult = domain.RoutePreviewResult

// PreviewCandidate identifies the chosen harness and model.
type PreviewCandidate = domain.RoutePreviewCandidate

// Preview evaluates a project policy against saved model discovery results.
func Preview(ctx context.Context, projectRoot string, input PreviewInput, sources PreviewSources) (PreviewResult, error) {
	if input.Harness != "" || input.Model != "" || input.Effort != "" || input.EffortPinned || input.AccountID != "" || input.StartSettingsPinned {
		return PreviewResult{Reason: "manual_override", Detail: "Manual pins take precedence; no routing candidate was selected."}, nil
	}
	sources.captureLog = input.CaptureLog
	policy, err := Load(ctx, projectRoot)
	if err != nil {
		return PreviewResult{}, err
	}
	plan := policy.Plan(input.Category, input.SuggestedCategory)
	out := PreviewResult{Category: plan.Category.ID, CategoryReason: plan.Reason, LogSelection: plan.Category.selectionMode()}
	switch {
	case plan.Reason == UnknownExplicit:
		out.Reason = string(UnknownExplicit)
		out.Detail = "The requested category is not defined in the project policy."
	case len(plan.Category.Choices) == 0:
		out.Reason = "project_defaults"
		out.Detail = "General has no approved choices; keep the existing worker defaults."
	default:
		if plan.Category.Selection == SelectionOrdered {
			out, err = previewChoices(ctx, out, plan.Category.Choices, input.EffortHint == "higher", sources)
		} else {
			out, err = balanceChoices(ctx, out, plan.Category.Choices, input.EffortHint == "higher", sources)
		}
		if err != nil {
			return PreviewResult{}, err
		}
		if out.Category == General && out.Reason == "no_eligible_choice" && sources.Quota != nil && sources.WorkerDefault != nil {
			worker := sources.WorkerDefault(ctx)
			if ctx.Err() != nil {
				return PreviewResult{}, ctx.Err()
			}
			if worker.Harness == "" {
				return out, nil
			}
			limits, unavailable := sources.Quota(ctx, worker.Harness)
			if ctx.Err() != nil {
				return PreviewResult{}, ctx.Err()
			}
			now := sources.afterRead()
			pressure := assessQuota(limits, worker, now)
			if sources.captureLog {
				row := logCandidate(worker, worker.Effort, (savedQuota{limits: limits}).logAccount(), now)
				row.Skipped = unavailable
				if row.Skipped == "" && pressure.state != quotaHealthy {
					row.Skipped = pressure.detail()
				}
				out.LogCandidates = append(out.LogCandidates, row)
			}
			if unavailable == "" && pressure.state == quotaHealthy {
				out.Reason = "project_defaults"
				out.Detail += " Keep the existing worker defaults; the default subscription has verified room."
			}
		}
		if out.Candidate == nil && out.Reason == "no_eligible_choice" {
			if out.RoomInCategories, err = categoriesWithRoom(ctx, policy, plan.Category.ID, input.EffortHint == "higher", sources); err != nil {
				return PreviewResult{}, err
			}
		}
	}
	return out, nil
}

// categoriesWithRoom names the policy's categories other than skip that
// would pick a choice now, so a refusal can suggest one. It only reads.
func categoriesWithRoom(ctx context.Context, policy Policy, skip string, higher bool, sources PreviewSources) ([]string, error) {
	sources.captureLog = false
	var out []string
	for _, category := range policy.Categories() {
		if category.ID == skip || len(category.Choices) == 0 {
			continue
		}
		var got PreviewResult
		var err error
		if category.Selection == SelectionOrdered {
			got, err = previewChoices(ctx, PreviewResult{}, category.Choices, higher, sources)
		} else {
			got, err = balanceChoices(ctx, PreviewResult{}, category.Choices, higher, sources)
		}
		if err != nil {
			return nil, err
		}
		if got.Candidate != nil {
			out = append(out, category.ID)
		}
	}
	return out, nil
}

type previewCatalog struct {
	snapshot    ports.AgentModelCatalog
	unavailable string
}

func previewChoices(ctx context.Context, out PreviewResult, choices []Choice, higher bool, sources PreviewSources) (PreviewResult, error) {
	catalogs := make(map[domain.AgentHarness]previewCatalog)
	quotas := make(map[domain.AgentHarness]savedQuota)
	rejected := make([]string, 0, len(choices))
	var preferred quotaAssessment
	preferredLog := -1
	for _, choice := range choices {
		label := fmt.Sprintf("%s / %s", choice.Harness, choice.Model)
		catalog, checked := catalogs[choice.Harness]
		if !checked {
			catalog = assessCatalog(ctx, choice.Harness, sources.Catalog)
			if ctx.Err() != nil {
				return PreviewResult{}, ctx.Err()
			}
			catalogs[choice.Harness] = catalog
		}
		effort, reason := "", catalog.unavailable
		if reason == "" {
			effort, reason = previewChoice(catalog.snapshot, choice, higher)
		}
		record := func(quota savedQuota, skipped string) int {
			if !sources.captureLog {
				return -1
			}
			row := logCandidate(choice, effort, quota.logAccount(), cmp.Or(quota.at, sources.Now))
			row.Skipped = skipped
			out.LogCandidates = append(out.LogCandidates, row)
			return len(out.LogCandidates) - 1
		}
		if reason != "" {
			record(savedQuota{}, reason)
			rejected = append(rejected, label+": "+reason)
			continue
		}
		quota, checked := quotas[choice.Harness]
		if !checked && sources.Quota != nil {
			quota.limits, quota.unavailable = sources.Quota(ctx, choice.Harness)
			if ctx.Err() != nil {
				return PreviewResult{}, ctx.Err()
			}
			quota.at = sources.afterRead()
			quotas[choice.Harness] = quota
		}
		if quota.unavailable != "" {
			record(quota, quota.unavailable)
			rejected = append(rejected, label+": "+quota.unavailable)
			continue
		}
		pressure := assessQuota(quota.limits, choice, cmp.Or(quota.at, sources.Now))
		if out.Candidate == nil {
			out.Candidate = &PreviewCandidate{Harness: choice.Harness, Model: choice.Model}
			out.EffectiveEffort = effort
			preferredLog = record(quota, "")
			out.LogAccountID = quota.logAccount().ID
			preferred = pressure
			if pressure.state != quotaConstrained {
				break
			}
			continue
		}
		if pressure.state != quotaHealthy {
			record(quota, pressure.detail())
			rejected = append(rejected, label+": "+pressure.detail())
			continue
		}
		record(quota, "")
		if preferredLog >= 0 {
			out.LogCandidates[preferredLog].Skipped = preferred.detail()
		}
		out.LogAccountID = quota.logAccount().ID
		out.Detail = fmt.Sprintf("Preferred %s / %s: %s. Selected the first approved subscription choice with verified room.",
			out.Candidate.Harness, out.Candidate.Model, preferred.detail())
		out.Candidate = &PreviewCandidate{Harness: choice.Harness, Model: choice.Model}
		out.EffectiveEffort = effort
		out.Reason = "subscription_headroom"
		break
	}
	switch {
	case out.Reason == "subscription_headroom":
	case out.Candidate == nil:
		out.Reason = "no_eligible_choice"
		out.Detail = "No approved choice could be evaluated as available."
	case preferred.paidOverage:
		if preferredLog >= 0 {
			out.LogCandidates[preferredLog].Skipped = "paid overage is enabled for the exhausted subscription"
		}
		out.Candidate, out.EffectiveEffort = nil, ""
		out.Reason = "no_eligible_choice"
		out.Detail = "Preferred choice may use paid overage: the " + preferred.window + " is exhausted and no approved alternative has verified room."
	default:
		out.Reason = "approved_choice"
		out.Detail = "First approved choice supported by saved local discovery: " + preferred.detail() + "."
		if preferred.state == quotaConstrained {
			out.Detail += " No approved alternative has verified subscription headroom."
		}
	}
	if len(rejected) > 0 {
		out.Detail += " Skipped: " + strings.Join(rejected, "; ") + "."
	}
	return out, nil
}

func assessCatalog(ctx context.Context, harness domain.AgentHarness, lookup CatalogLookup) previewCatalog {
	if lookup == nil {
		return previewCatalog{unavailable: "no saved model catalog available"}
	}
	snapshot, found, err := lookup(ctx, harness)
	var reason CatalogUnavailable
	if errors.As(err, &reason) {
		return previewCatalog{unavailable: string(reason)}
	}
	if err != nil {
		return previewCatalog{unavailable: "saved model catalog could not be read"}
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
	return status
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
