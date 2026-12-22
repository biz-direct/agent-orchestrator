package agentaccounts

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// startUsageRefreshWait bounds how long a start waits for a stale usage
// reading to refresh. A reading that takes longer finishes in the background
// and the start goes ahead on what is known: unknown usage never blocks.
var startUsageRefreshWait = 3 * time.Second

// StartUsageInput is a session start whose account usage is checked.
type StartUsageInput struct {
	Harness domain.AgentHarness
	// AccountID is the account the start names; empty is the account a new
	// session gets (the default, or another signed-in one).
	AccountID string
	Model     string
	// ProjectEnv and DataDir decide, as Smart Routing does, whether the
	// session runs on a subscription account at all.
	ProjectEnv map[string]string
	DataDir    string
	// LiveWorkers counts the live workers on each account, for ranking the
	// alternatives as Smart Routing ranks them. Nil counts none.
	LiveWorkers func(context.Context, domain.AgentHarness) (map[string]int, error)
}

// StartUsage reports a start on an account with no usage left in a window
// that applies to the model, with the accounts of the agent that have usage
// left, best first. It returns nil when the account has usage, its usage is
// unknown or stale after a short refresh, or the session does not run on a
// subscription account. It reads only the CLIs' usage reports, never a token.
func (s *Service) StartUsage(ctx context.Context, in StartUsageInput) (*accountusage.Exhausted, error) {
	p, ok := domain.AgentAccountProviderFor(in.Harness)
	if !ok || s.providers[p] == nil {
		return nil, nil
	}
	routing, reason, err := s.SavedWorkerRoutingAccounts(ctx, in.Harness, in.ProjectEnv, in.DataDir)
	if err != nil || reason != "" || len(routing) == 0 || routing[0].ID == "" {
		return nil, err
	}
	chosenID := in.AccountID
	if chosenID == "" {
		chosen, err := s.newSessionAccount(ctx, p)
		if err != nil {
			// The start is refused for that reason when it binds the account.
			return nil, nil //nolint:nilerr // not a usage refusal: binding reports it
		}
		chosenID = chosen.ID
	}
	if !slices.ContainsFunc(routing, func(a smartrouting.RoutingAccount) bool { return a.ID == chosenID }) {
		// An API key, or a login the project's settings override.
		return nil, nil
	}
	s.refreshStale(ctx, []string{chosenID})
	now := s.now()
	plans := make(map[string]string, len(routing))
	for _, a := range routing {
		plans[a.ID] = a.Plan
	}
	alone := []accountusage.Candidate{{ID: chosenID, Plan: plans[chosenID], Limits: routingLimitSnapshot(s.cachedReading(chosenID), chosenID, now)}}
	if accountusage.Check(in.Harness, in.Model, "", chosenID, alone, now) == nil {
		return nil, nil
	}
	others := make([]string, 0, len(routing))
	for _, a := range routing {
		if a.ID != chosenID {
			others = append(others, a.ID)
		}
	}
	s.refreshStale(ctx, others)
	defaultID, _ := s.defaultID(ctx, p)
	var loads map[string]int
	if in.LiveWorkers != nil {
		loads, _ = in.LiveWorkers(ctx, in.Harness)
	}
	emails := map[string]string{}
	if accounts, err := s.accounts(ctx); err == nil {
		for _, a := range accounts {
			emails[a.ID] = a.Email
		}
	}
	now = s.now()
	candidates := make([]accountusage.Candidate, 0, len(routing))
	for _, a := range routing {
		r := s.cachedReading(a.ID)
		// An alternative last read as signed out is no alternative.
		if a.ID != chosenID && r != nil && (r.knownUnusable() || r.identityErr == "" && !r.identity.SignedIn) {
			continue
		}
		name := a.Name
		if name == "" {
			name = emails[a.ID]
		}
		candidates = append(candidates, accountusage.Candidate{
			ID: a.ID, Name: name, Default: a.ID == defaultID, LiveWorkers: loads[a.ID],
			Limits: routingLimitSnapshot(r, a.ID, now), Plan: a.Plan,
		})
	}
	return accountusage.Check(in.Harness, in.Model, "", chosenID, candidates, now), nil
}

// refreshStale reads again the accounts whose reading is missing or stale,
// waiting at most startUsageRefreshWait. The reads run to their end in the
// background, so a slow CLI is never cut short into a failed reading.
func (s *Service) refreshStale(ctx context.Context, ids []string) {
	now := s.now()
	var stale []domain.AgentAccount
	for _, id := range ids {
		if r := s.cachedReading(id); r != nil && freshRoutingReading(r.at, now) {
			continue
		}
		account, err := s.find(ctx, id)
		if err != nil {
			continue
		}
		stale = append(stale, account)
	}
	if len(stale) == 0 {
		return
	}
	done := make(chan struct{})
	background := context.WithoutCancel(ctx)
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for _, account := range stale {
			wg.Go(func() { s.read(background, account) })
		}
		wg.Wait()
	}()
	timer := time.NewTimer(startUsageRefreshWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
}
