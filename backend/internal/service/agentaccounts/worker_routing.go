package agentaccounts

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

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
	s.recheckUsedUp(ctx, accounts, p, s.now())
	// After the re-reads: a reading they took must not look newer than now.
	now := s.now()
	var available []smartrouting.RoutingAccount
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

// usedUpRecheckEvery is the least time between two re-reads of one account
// that routing found with a stale used-up reading.
const usedUpRecheckEvery = 2 * time.Minute

// usedUpRecheckWait bounds how long a start waits for those re-reads. A read
// still running then finishes in the background and is cached for the next.
const usedUpRecheckWait = 3 * time.Second

// recheckUsedUp re-reads each of provider's accounts whose cached reading is
// stale and shows a window used up, and waits up to usedUpRecheckWait for the
// reads. Usage can come back before that window's reset (a Codex reset
// credit, spent here, on another computer or on the provider's site), and a
// stale used-up reading would keep such an account out of routing until the
// old reset. A read that fails keeps it used up.
func (s *Service) recheckUsedUp(ctx context.Context, accounts []domain.AgentAccount, provider domain.AgentAccountProvider, now time.Time) {
	done := s.startUsedUpRechecks(ctx, s.claimUsedUpRechecks(accounts, provider, now))
	if done == nil {
		return
	}
	wait := time.NewTimer(usedUpRecheckWait)
	defer wait.Stop()
	select {
	case <-done:
	case <-wait.C:
	case <-ctx.Done():
	}
}

// claimUsedUpRechecks picks the accounts due a re-read for a stale used-up
// reading, at most once every usedUpRecheckEvery each.
func (s *Service) claimUsedUpRechecks(accounts []domain.AgentAccount, provider domain.AgentAccountProvider, now time.Time) []domain.AgentAccount {
	var due []domain.AgentAccount
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, account := range accounts {
		if account.Provider != provider || account.PerToken() || s.removing[account.ID] {
			continue
		}
		snapshot := routingLimitSnapshot(s.readings[account.ID], account.ID, now)
		if !snapshot.RoutingStale || !smartrouting.HasUsedUpWindow(snapshot, now) {
			continue
		}
		if last, ok := s.usedUpRechecks[account.ID]; ok && now.Sub(last) < usedUpRecheckEvery {
			continue
		}
		s.usedUpRechecks[account.ID] = now
		due = append(due, account)
	}
	return due
}

// startUsedUpRechecks reads due in the background; the channel closes when
// every read is done. Nil when there is nothing to read.
func (s *Service) startUsedUpRechecks(ctx context.Context, due []domain.AgentAccount) <-chan struct{} {
	if len(due) == 0 {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for _, account := range due {
			// Not the caller's context: one that stops waiting must not cancel
			// the read, or its result would not be cached.
			wg.Go(func() { s.read(context.WithoutCancel(ctx), account) })
		}
		wg.Wait()
	}()
	return done
}
