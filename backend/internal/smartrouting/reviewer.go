package smartrouting

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// SelectReviewer chooses one eligible native reviewer using saved subscription
// headroom. clock is read after each quota read, so a reading taken on the way
// is never newer than the time it is assessed at.
func SelectReviewer(ctx context.Context, choices []domain.ReviewerRoutingChoice, firstPosition int, catalog CatalogLookup, quota QuotaLookup, clock func() time.Time, preflight func(domain.ReviewerHarness) string) (decision PreviewResult) {
	now := clock()
	var rows []domain.RoutingLogCandidate
	defer func() {
		decision.LogSelection = SelectionOrdered
		decision.LogCandidates = rows
	}()
	rejected := make([]string, 0, len(choices))
	var primary PreviewResult
	for i, reviewer := range choices {
		alternative := firstPosition+i > 0
		choice := Choice{Harness: domain.AgentHarness(reviewer.Harness), Model: reviewer.Model, Effort: reviewer.Effort}
		label := fmt.Sprintf("%s / %s", reviewer.Harness, reviewer.Model)
		snapshot := assessCatalog(ctx, choice.Harness, catalog)
		if snapshot.unavailable != "" {
			row := logCandidate(choice, reviewer.Effort, RoutingAccount{}, now)
			row.Skipped = snapshot.unavailable
			rows = append(rows, row)
			rejected = append(rejected, label+": "+snapshot.unavailable)
			continue
		}
		effort, why := previewChoice(snapshot.snapshot, choice, false)
		if why != "" {
			row := logCandidate(choice, reviewer.Effort, RoutingAccount{}, now)
			row.Skipped = why
			rows = append(rows, row)
			rejected = append(rejected, label+": "+why)
			continue
		}
		limits, why := quota(ctx, choice.Harness)
		if after := clock(); after.After(now) {
			now = after
		}
		pressure := assessQuota(limits, choice, now)
		if why == "" {
			switch {
			case pressure.exhausted:
				why = "its " + pressure.window + " is exhausted"
			case alternative && pressure.state != quotaHealthy:
				why = pressure.detail()
			}
		}
		if why == "" {
			why = preflight(reviewer.Harness)
		}
		var accountID string
		if provider, ok := domain.AgentAccountProviderFor(choice.Harness); ok {
			accountID = domain.DeviceAgentAccountID(provider)
		}
		row := logCandidate(choice, effort, RoutingAccount{ID: accountID, Limits: limits}, now)
		row.Skipped = why
		rows = append(rows, row)
		if why != "" {
			rejected = append(rejected, label+": "+why)
			continue
		}
		out := PreviewResult{
			Candidate: &PreviewCandidate{Harness: choice.Harness, Model: choice.Model}, EffectiveEffort: effort,
			LogAccountID: accountID, Reason: "approved_choice", Detail: "Selected the primary reviewer: " + pressure.detail() + ".",
		}
		if alternative {
			for i := range rows[:len(rows)-1] {
				if rows[i].Skipped == "" {
					rows[i].Skipped = "the primary subscription is constrained"
				}
			}
			out.Reason = "subscription_headroom"
			out.Detail = "Selected the approved alternative with verified subscription headroom."
			if len(rejected) > 0 {
				out.Detail += " Primary: " + strings.Join(rejected, "; ") + "."
			}
		} else if pressure.state == quotaConstrained {
			primary = out
			rejected = append(rejected, label+": "+pressure.detail())
			continue
		}
		return out
	}
	if primary.Candidate != nil {
		primary.Detail += " No approved alternative has verified subscription headroom."
		return primary
	}
	return PreviewResult{Reason: "no_eligible_choice", Detail: "No approved reviewer is available. " + strings.Join(rejected, "; ") + "."}
}
