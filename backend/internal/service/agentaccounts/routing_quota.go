package agentaccounts

import (
	"context"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	codexagent "github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/codex"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/harnessendpoint"
	"github.com/aoagents/agent-orchestrator/backend/internal/providerkeys"
)

// SavedRoutingQuota returns only the configured local subscription's cached
// limits. A nonempty reason rules out a launch that cannot use that subscription.
func (s *Service) SavedRoutingQuota(ctx context.Context, harness domain.AgentHarness, projectEnv map[string]string, dataDir string) (*domain.AgentAccountLimits, string) {
	p, _ := domain.AgentAccountProviderFor(harness)
	if (p != domain.AgentAccountProviderClaude && p != domain.AgentAccountProviderCodex) || s.providers[p] == nil {
		return nil, ""
	}
	if s.usesCustomEndpoint(p) || p == domain.AgentAccountProviderCodex && codexagent.UsesCustomModelProvider() {
		return nil, "custom endpoints and model providers are not subscription choices"
	}
	keys := routingCredentialKeys(p)
	projectKeys := slices.Concat(keys, routingProjectOverrides(p))
	spec, _ := harnessendpoint.Lookup(string(harness))
	postAccountEnv := spec.WithProjectEnv(nil, projectEnv, runtime.GOOS == "windows")
	if routingEnvSet(postAccountEnv, projectKeys...) || p == domain.AgentAccountProviderCodex && routingEnvSet(projectEnv, "OPENAI_BASE_URL") {
		return nil, "project configuration overrides the subscription login or endpoint"
	}
	id, err := s.defaultID(ctx, p)
	if err != nil {
		return nil, ""
	}
	account, err := s.find(ctx, id)
	if err != nil || account.Provider != p {
		return nil, ""
	}
	if account.PerToken() {
		return nil, "the configured default account bills per token"
	}
	if account.Device() {
		if routingEnvSet(projectEnv, projectKeys...) {
			return nil, "project configuration overrides the subscription login or endpoint"
		}
		override, known := routingDeviceOverride(dataDir, harness, keys)
		if !known {
			return nil, ""
		}
		if override {
			return nil, "device credentials or endpoint override the subscription login"
		}
	}
	// The reading and now are taken before the background re-read starts, so a
	// read that finishes at once cannot look newer than now.
	r := s.cachedReading(id)
	now := s.now()
	// Ordered routing does not wait: a stale used-up reading is re-read in the
	// background for the next start.
	s.startUsedUpRechecks(ctx, s.claimUsedUpRechecks([]domain.AgentAccount{account}, p, now))
	if r == nil || !freshRoutingReading(r.at, now) {
		return routingLimitSnapshot(r, id, now), ""
	}
	if r.identityErr == "" && r.identity.LoggedIn && !r.identity.SignedIn {
		return nil, "the device login is not a subscription"
	}
	if r.knownUnusable() {
		return nil, "the configured subscription login is unavailable"
	}
	return routingLimitSnapshot(r, id, now), ""
}

// SavedReviewerRoutingQuota reads the subscription used by the native review adapters.
func (s *Service) SavedReviewerRoutingQuota(ctx context.Context, harness domain.AgentHarness, projectEnv map[string]string, dataDir string) (*domain.AgentAccountLimits, string) {
	if ctx.Err() != nil {
		return nil, ctx.Err().Error()
	}
	p, _ := domain.AgentAccountProviderFor(harness)
	if (p != domain.AgentAccountProviderClaude && p != domain.AgentAccountProviderCodex) || s.providers[p] == nil {
		return nil, "subscription accounting is unavailable for this reviewer"
	}
	if s.usesCustomEndpoint(p) || p == domain.AgentAccountProviderCodex && codexagent.UsesCustomModelProvider() {
		return nil, "custom endpoints and model providers are not subscription choices"
	}
	keys := slices.Concat(routingCredentialKeys(p), routingProjectOverrides(p), []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME"})
	if routingEnvSet(projectEnv, keys...) {
		return nil, "project configuration overrides the reviewer's subscription login or endpoint"
	}
	override, known := routingDeviceOverride(dataDir, harness, routingCredentialKeys(p))
	if !known || override {
		return nil, "the reviewer's device credentials could not be verified as a subscription"
	}
	// The reading and now are taken before the background re-read starts, so a
	// read that finishes at once cannot look newer than now.
	r := s.cachedReading(domain.DeviceAgentAccountID(p))
	now := s.now()
	if device, err := s.find(ctx, domain.DeviceAgentAccountID(p)); err == nil {
		// Reviewer routing does not wait: a stale used-up reading is re-read in
		// the background for the next review.
		s.startUsedUpRechecks(ctx, s.claimUsedUpRechecks([]domain.AgentAccount{device}, p, now))
	}
	if r == nil {
		return nil, ""
	}
	identity := r.confirmed
	if r.identityErr == "" {
		identity = &r.identity
	}
	if r.mismatch || (identity != nil && !identity.SignedIn) {
		return nil, "the reviewer's device login is unavailable or is not a subscription"
	}
	return routingLimitSnapshot(r, domain.DeviceAgentAccountID(p), now), ""
}

func routingLimitSnapshot(r *reading, accountID string, now time.Time) *domain.AgentAccountLimits {
	if r == nil || r.mismatch || !r.identity.SignedIn || r.limits == nil ||
		r.at.IsZero() || r.at.After(now) || r.limits.FetchedAt.IsZero() || r.limits.FetchedAt.After(now) {
		return &domain.AgentAccountLimits{RoutingAccountID: accountID}
	}
	limits := *r.limits
	limits.RoutingAccountID = accountID
	// A failed check keeps the last good limits. Routing reads them as stale:
	// they show no room, only a window that stays used up until its reset.
	limits.RoutingStale = r.identityErr != "" || r.limitsErr != "" ||
		!freshRoutingReading(r.at, now) || !freshRoutingReading(limits.FetchedAt, now)
	return &limits
}

func routingEnvSet(env map[string]string, keys ...string) bool {
	for _, key := range keys {
		for name, value := range env {
			if (name == key || runtime.GOOS == "windows" && strings.EqualFold(name, key)) && strings.TrimSpace(value) != "" {
				return true
			}
		}
	}
	return false
}

func freshRoutingReading(at, now time.Time) bool {
	age := now.Sub(at)
	return !at.IsZero() && age >= 0 && age <= freshFor
}

func routingCredentialKeys(p domain.AgentAccountProvider) []string {
	if p == domain.AgentAccountProviderCodex {
		return []string{"OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL", harnessendpoint.CodexBaseURLEnv, harnessendpoint.CodexAPIKeyEnv}
	}
	return []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"}
}

func routingProjectOverrides(p domain.AgentAccountProvider) []string {
	if p == domain.AgentAccountProviderCodex {
		return []string{"CODEX_HOME", "CODEX_ACCESS_TOKEN"}
	}
	return []string{"CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN"}
}

func routingDeviceOverride(dataDir string, harness domain.AgentHarness, names []string) (present, known bool) {
	var stored, withheld map[string]string
	if dataDir != "" {
		var err error
		stored, _, err = providerkeys.ForSession(dataDir, string(harness))
		if err != nil {
			return false, false
		}
		withheld = providerkeys.Withheld(dataDir, string(harness))
	}
	for _, name := range names {
		value, exists := withheld[name]
		if !exists {
			value, exists = stored[name]
		}
		if !exists {
			value = os.Getenv(name)
		}
		if strings.TrimSpace(value) != "" {
			return true, true
		}
	}
	return false, true
}
