package agentaccounts

import (
	"context"
	"runtime"
	"slices"
	"strings"

	codexagent "github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/codex"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/harnessendpoint"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// SavedWorkerRoutingAccounts lists eligible worker accounts without refreshing their readings.
func (s *Service) SavedWorkerRoutingAccounts(ctx context.Context, harness domain.AgentHarness, projectEnv map[string]string, dataDir string) ([]smartrouting.RoutingAccount, string, error) {
	p, _ := domain.AgentAccountProviderFor(harness)
	if (p != domain.AgentAccountProviderClaude && p != domain.AgentAccountProviderCodex) || s.providers[p] == nil {
		return []smartrouting.RoutingAccount{{}}, "", nil
	}
	if s.usesCustomEndpoint(p) || p == domain.AgentAccountProviderCodex && codexagent.UsesCustomModelProvider() {
		return nil, "custom endpoints and model providers are not subscription choices", nil
	}
	keys := routingCredentialKeys(p)
	projectKeys := slices.Concat(keys, routingProjectOverrides(p), []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME"})
	spec, _ := harnessendpoint.Lookup(string(harness))
	postAccountEnv := spec.WithProjectEnv(nil, projectEnv, runtime.GOOS == "windows")
	if routingEnvSet(postAccountEnv, projectKeys...) || p == domain.AgentAccountProviderCodex && routingEnvSet(projectEnv, "OPENAI_BASE_URL") {
		return nil, "project configuration overrides the subscription login or endpoint", nil
	}
	accounts, err := s.accounts(ctx)
	if err != nil {
		return nil, "", err
	}
	defaultID, _, err := s.store.GetAgentAccountDefault(ctx, p)
	if err != nil {
		return nil, "", err
	}
	if i := slices.IndexFunc(accounts, func(a domain.AgentAccount) bool { return a.ID == defaultID }); i > 0 {
		account := accounts[i]
		copy(accounts[1:i+1], accounts[:i])
		accounts[0] = account
	}
	var available []smartrouting.RoutingAccount
	now := s.now()
	for _, account := range accounts {
		if account.Provider != p || account.PerToken() || s.beingRemoved(account.ID) {
			continue
		}
		if account.Device() {
			if routingEnvSet(projectEnv, projectKeys...) {
				continue
			}
			if override, known := routingDeviceOverride(dataDir, harness, keys); override || !known {
				continue
			}
		}
		candidate := smartrouting.RoutingAccount{ID: account.ID, Name: account.Name}
		if candidate.Name == "" && account.Device() {
			candidate.Name = "Computer login"
		}
		r := s.cachedReading(account.ID)
		if r != nil && freshRoutingReading(r.at, now) && (r.knownUnusable() || r.identityErr == "" && r.identity.LoggedIn && !r.identity.SignedIn) {
			continue
		}
		candidate.Plan = account.Plan
		if r != nil && r.identityErr == "" && strings.TrimSpace(r.identity.Plan) != "" {
			candidate.Plan = r.identity.Plan
		}
		// A usage-based plan bills by use: never pick it automatically.
		if smartrouting.MeteredPlan(candidate.Plan) {
			continue
		}
		candidate.Limits = routingLimitSnapshot(r, account.ID, now)
		available = append(available, candidate)
	}
	if len(available) == 0 {
		return nil, "no usable subscription account is configured", nil
	}
	return available, "", nil
}
