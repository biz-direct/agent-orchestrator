package smartrouting

import (
	"math"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// planSizes are ESTIMATES of a plan's usage as a multiple of the provider's
// base plan (Claude Pro, ChatGPT Plus), keyed by the plan name the provider's
// CLI reports. A plan is listed only when a published source gives a number;
// every other plan, and an unknown one, counts as 1, which is how routing
// behaved before plan size counted.
//
// Sources, read 2026-12-21:
//   - Claude Max: "five times the Pro plan's usage every five hours and every
//     week" (support.claude.com, "What is the Max plan?"). The CLI reports
//     "max" for every Max tier, so a larger tier still counts as 5.
//   - ChatGPT (Codex): the Codex pricing page publishes message ranges for
//     Plus and Business but no ratio for Pro, so no Codex plan is listed.
var planSizes = map[domain.AgentAccountProvider]map[string]float64{
	domain.AgentAccountProviderClaude: {"max": 5},
}

// planSize is the estimated size of plan for provider, 1 when unknown.
func planSize(provider domain.AgentAccountProvider, plan string) float64 {
	if size, ok := planSizes[provider][strings.ToLower(strings.TrimSpace(plan))]; ok && size > 0 {
		return size
	}
	return 1
}

// planFactor damps plan size with a square root: sizes are estimates, and a
// percentage of one provider's window is not the same amount of work as
// another's. A larger plan still wins at equal or somewhat lower room, but a
// nearly empty large plan does not beat a healthy small one.
func planFactor(size float64) float64 { return math.Sqrt(size) }

// MeteredPlan reports a plan the provider bills by use rather than a fixed
// subscription allowance, such as ChatGPT's usage-based Business and
// Enterprise plans. Routing never picks such an account by itself.
func MeteredPlan(plan string) bool {
	return strings.Contains(strings.ToLower(plan), "usage_based")
}
