package smartrouting

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// RoutingAccount supplies a candidate account's saved limits and current load.
type RoutingAccount struct {
	ID          string
	Name        string
	Limits      *domain.AgentAccountLimits
	LiveWorkers int
}

func balanceChoices(ctx context.Context, out PreviewResult, choices []Choice, higher bool, sources PreviewSources) (PreviewResult, error) {
	accounts := make(map[domain.AgentHarness][]RoutingAccount)
	catalogs := make(map[domain.AgentHarness]previewCatalog)
	unavailable := make(map[domain.AgentHarness]string)
	var rejected []string
	bestWeight := 0.0
	for _, choice := range choices {
		catalog, checked := catalogs[choice.Harness]
		if !checked {
			catalog = assessCatalog(ctx, choice.Harness, sources.Catalog)
			catalogs[choice.Harness] = catalog
		}
		effort, reason := "", catalog.unavailable
		if reason == "" {
			effort, reason = previewChoice(catalog.snapshot, choice, higher)
		}
		if reason == "" {
			if _, checked := accounts[choice.Harness]; !checked {
				rows, reason, err := balanceAccounts(ctx, choice.Harness, sources)
				if err != nil {
					return PreviewResult{}, err
				}
				accounts[choice.Harness], unavailable[choice.Harness] = rows, reason
			}
			reason = unavailable[choice.Harness]
		}
		if err := ctx.Err(); err != nil {
			return PreviewResult{}, err
		}
		if reason != "" {
			rejected = append(rejected, fmt.Sprintf("%s / %s: %s", choice.Harness, choice.Model, reason))
			continue
		}
		for _, account := range accounts[choice.Harness] {
			usage := balanceUsage(choice, account, sources.Now)
			out.Candidates = append(out.Candidates, usage)
			if usage.Weight > bestWeight {
				bestWeight = usage.Weight
				out.Candidate = &usage.RoutePreviewCandidate
				out.EffectiveEffort = effort
			}
		}
	}
	out.Reason, out.Detail = "balanced_choice", "Picked the highest weight using subscription headroom, reset time, and live routed workers."
	if out.Candidate == nil {
		out.Reason, out.Detail = "no_eligible_choice", "No approved choice could be evaluated as available."
		if len(out.Candidates) > 0 {
			out.Detail = "The available approved choices have exhausted their subscriptions."
		}
	}
	if len(rejected) > 0 {
		out.Detail += " Skipped: " + strings.Join(rejected, "; ") + "."
	}
	return out, nil
}

func balanceAccounts(ctx context.Context, harness domain.AgentHarness, sources PreviewSources) ([]RoutingAccount, string, error) {
	if sources.Accounts != nil {
		return sources.Accounts(ctx, harness)
	}
	var account RoutingAccount
	if sources.Quota != nil {
		limits, reason := sources.Quota(ctx, harness)
		if reason != "" {
			return nil, reason, ctx.Err()
		}
		account.Limits = limits
	}
	return []RoutingAccount{account}, "", ctx.Err()
}

func balanceUsage(choice Choice, account RoutingAccount, now time.Time) domain.RouteCandidateUsage {
	divisor := float64(account.LiveWorkers + 1)
	usage := domain.RouteCandidateUsage{
		RoutePreviewCandidate: PreviewCandidate{Harness: choice.Harness, Model: choice.Model, AccountID: account.ID, AccountName: account.Name},
		LiveWorkers:           account.LiveWorkers, Weight: 0.5 / divisor,
	}
	provider, _ := domain.AgentAccountProviderFor(choice.Harness)
	limits := account.Limits
	if limits == nil || limits.FetchedAt.IsZero() || limits.FetchedAt.After(now) || now.Sub(limits.FetchedAt) > domain.AgentAccountReadingTTL {
		return usage
	}
	var fullest *domain.AgentAccountLimitWindow
	accountWide, incomplete := false, limits.Incomplete
	for i := range limits.Windows {
		window := &limits.Windows[i]
		if !window.AppliesToModel(provider, choice.Model) {
			continue
		}
		if window.ResetsAt == nil || !window.ResetsAt.After(now) || math.IsNaN(window.UsedPercent) || window.UsedPercent < 0 || window.UsedPercent > 100 {
			incomplete = true
			continue
		}
		accountWide = accountWide || strings.TrimSpace(window.Scope) == ""
		if fullest == nil || window.UsedPercent > fullest.UsedPercent {
			fullest = window
		}
	}
	if fullest == nil || fullest.UsedPercent < 100 {
		if reached := reachedQuotaWindow(limits, provider, choice.Model, now); reached != "" {
			remaining := 0.0
			usage.Window, usage.RemainingPercent, usage.Weight = reached, &remaining, 0
			return usage
		}
		if fullest == nil || incomplete || !accountWide {
			return usage
		}
	}
	remaining := 100 - fullest.UsedPercent
	resetBoost := 1.0
	if fullest.DurationMinutes > 0 {
		resetBoost = 2 - min(1, fullest.ResetsAt.Sub(now).Minutes()/float64(fullest.DurationMinutes))
	}
	usage.Window, usage.ResetsAt, usage.RemainingPercent = quotaWindowName(*fullest), fullest.ResetsAt, &remaining
	usage.Weight = (remaining / 100) * resetBoost / divisor
	return usage
}
