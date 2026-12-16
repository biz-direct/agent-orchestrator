package smartrouting

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// SelectReviewer chooses one eligible native reviewer using saved subscription headroom.
func SelectReviewer(ctx context.Context, choices []domain.ReviewerRoutingChoice, firstPosition int, catalog CatalogLookup, quota QuotaLookup, now time.Time, preflight func(domain.ReviewerHarness) string) PreviewResult {
	rejected := make([]string, 0, len(choices))
	var primary PreviewResult
	for i, reviewer := range choices {
		alternative := firstPosition+i > 0
		choice := Choice{Harness: domain.AgentHarness(reviewer.Harness), Model: reviewer.Model, Effort: reviewer.Effort}
		label := fmt.Sprintf("%s / %s", reviewer.Harness, reviewer.Model)
		snapshot := assessCatalog(ctx, choice.Harness, catalog)
		if snapshot.unavailable != "" {
			rejected = append(rejected, label+": "+snapshot.unavailable)
			continue
		}
		effort, why := previewChoice(snapshot.snapshot, choice, false)
		if why != "" {
			rejected = append(rejected, label+": "+why)
			continue
		}
		limits, why := quota(ctx, choice.Harness)
		pressure := assessQuota(limits, choice, now)
		if why == "" {
			switch {
			case pressure.exhausted:
				why = "its " + pressure.window + " is exhausted"
			case pressure.state == quotaUnknown && limits != nil && limits.ExtraUsage != nil && limits.ExtraUsage.Enabled:
				why = "included quota is unknown and paid overage is enabled"
			case alternative && pressure.state != quotaHealthy:
				why = pressure.detail()
			}
		}
		if why == "" {
			why = preflight(reviewer.Harness)
		}
		if why != "" {
			rejected = append(rejected, label+": "+why)
			continue
		}
		out := PreviewResult{
			Candidate: &PreviewCandidate{Harness: choice.Harness, Model: choice.Model}, EffectiveEffort: effort,
			Reason: "approved_choice", Detail: "Selected the primary reviewer: " + pressure.detail() + ".",
		}
		if alternative {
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
