package smartrouting

import (
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// AccountScore is Smart Routing's weight for starting harness and model on
// account, as balanced routing ranks local accounts: the room left in the
// fullest window that applies, boosted as that window nears its reset, divided
// by the account's live workers plus one. Unknown or stale usage weighs
// 0.5/(live+1); a used-up window weighs 0, so Weight 0 means the account has
// no usage left for the model.
//
// With no model named, only account-wide windows count: which model-scoped
// meters the agent's own default draws on is not known.
func AccountScore(harness domain.AgentHarness, model string, account RoutingAccount, now time.Time) domain.RouteCandidateUsage {
	model = strings.TrimSpace(model)
	if model == "" && account.Limits != nil {
		limits := *account.Limits
		limits.Windows = slices.DeleteFunc(slices.Clone(limits.Windows), func(w domain.AgentAccountLimitWindow) bool {
			return strings.TrimSpace(w.Scope) != ""
		})
		limits.ReachedScopes = slices.DeleteFunc(slices.Clone(limits.ReachedScopes), func(scope string) bool {
			return strings.TrimSpace(scope) != ""
		})
		account.Limits = &limits
	}
	return balanceUsage(Choice{Harness: harness, Model: model}, account, now)
}
