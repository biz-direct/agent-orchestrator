package workerhost

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

const serverCatalogTTL = 5 * time.Minute

// ServerRoute routes a worker against one server's accounts, usage and
// models. It returns nil to start with the request as it is.
type ServerRoute func(ctx context.Context, server string, sources smartrouting.PreviewSources) (*domain.RoutePreviewResult, error)

type serverCatalogs struct {
	mu      sync.Mutex
	entries map[string]serverCatalogEntry
}

type serverCatalogEntry struct {
	at      time.Time
	catalog ports.AgentModelCatalog
	found   bool
	err     error
}

func (s *Service) serverCatalog(ctx context.Context, c *client, host string, harness domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
	if reason := s.agentUnusableOn(host, harness); reason != "" {
		return ports.AgentModelCatalog{}, false, smartrouting.CatalogUnavailable(reason)
	}
	key := host + "\x00" + string(harness)
	now := s.now()
	s.catalogs.mu.Lock()
	cached, ok := s.catalogs.entries[key]
	s.catalogs.mu.Unlock()
	if ok && now.Sub(cached.at) < serverCatalogTTL {
		return cached.catalog, cached.found, cached.err
	}
	var catalog ports.AgentModelCatalog
	err := c.do(ctx, http.MethodGet, "/api/v1/agents/"+url.PathEscape(string(harness))+"/models", nil, nil, &catalog)
	if ctx.Err() != nil {
		return ports.AgentModelCatalog{}, false, ctx.Err()
	}
	entry := serverCatalogEntry{at: now, catalog: catalog, found: err == nil}
	var remote *RemoteError
	switch {
	case errors.As(err, &remote) && remote.Status == http.StatusNotFound && remote.Code == "AGENT_NOT_FOUND":
		entry.err = smartrouting.CatalogUnavailable(string(harness) + " is not available on " + host)
	case errors.As(err, &remote) && remote.Status == http.StatusNotFound:
		entry.err = smartrouting.CatalogUnavailable("the model list on " + host + " could not be read; update " + host + " to route its workers")
	case err != nil:
		s.log.Debug("worker hosts: cannot read the server's model catalog", "host", host, "agent", harness, "error", err)
		return ports.AgentModelCatalog{}, false, smartrouting.CatalogUnavailable("the model list on " + host + " could not be read just now")
	}
	s.catalogs.mu.Lock()
	if s.catalogs.entries == nil {
		s.catalogs.entries = map[string]serverCatalogEntry{}
	}
	s.catalogs.entries[key] = entry
	s.catalogs.mu.Unlock()
	return entry.catalog, entry.found, entry.err
}

func (s *Service) agentUnusableOn(host string, harness domain.AgentHarness) string {
	signIns := s.signInsOf(host)
	if len(signIns) == 0 {
		return ""
	}
	for _, signIn := range signIns {
		if signIn.ID != string(harness) {
			continue
		}
		if signIn.State == "signed_out" {
			return string(harness) + " is not signed in on " + host
		}
		return ""
	}
	if _, ok := domain.AgentAccountProviderFor(harness); ok {
		return string(harness) + " is not installed on " + host
	}
	return ""
}

func (s *Service) routeSources(c *client, host domain.WorkerHost, accounts []remoteCodexAccount, clock serverClock, readErr error, picks *hostAccountPicks) smartrouting.PreviewSources {
	unread := readErr != nil
	now := s.now()
	signedIn := func(harness domain.AgentHarness) []remoteCodexAccount {
		provider, ok := domain.AgentAccountProviderFor(harness)
		if !ok {
			return nil
		}
		var out []remoteCodexAccount
		for _, a := range accounts {
			if serverSubscription(a, provider) && a.SignedIn {
				out = append(out, a)
			}
		}
		return out
	}
	return smartrouting.PreviewSources{
		Now: now, Clock: s.now,
		Catalog: func(ctx context.Context, harness domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
			return s.serverCatalog(ctx, c, host.Name, harness)
		},
		Accounts: func(ctx context.Context, harness domain.AgentHarness) ([]smartrouting.RoutingAccount, string, error) {
			provider, ok := domain.AgentAccountProviderFor(harness)
			if !ok || unread || (provider != domain.AgentAccountProviderClaude && provider != domain.AgentAccountProviderCodex) {
				return []smartrouting.RoutingAccount{{}}, "", nil
			}
			eligible := signedIn(harness)
			if len(eligible) == 0 {
				return nil, "no signed-in " + providerLabel(provider) + " subscription on " + host.Name, nil
			}
			candidates := make([]accountusage.Candidate, 0, len(eligible))
			for _, a := range eligible {
				candidates = append(candidates, accountusage.Candidate{ID: a.ID, Limits: serverLimits(provider, a.Limits, clock)})
			}
			loads := s.serverAccountLoads(ctx, c, host.Name, harness, provider, accounts, candidates, picks, now)
			out := make([]smartrouting.RoutingAccount, 0, len(eligible))
			for i, a := range eligible {
				out = append(out, smartrouting.RoutingAccount{
					ID: a.ID, Name: serverAccountName(a), Limits: candidates[i].Limits, LiveWorkers: loads[a.ID], Plan: a.Plan,
				})
			}
			return out, "", ctx.Err()
		},
		Quota: func(_ context.Context, harness domain.AgentHarness) (*domain.AgentAccountLimits, string) {
			provider, ok := domain.AgentAccountProviderFor(harness)
			if !ok || unread {
				return nil, ""
			}
			eligible := signedIn(harness)
			if len(eligible) == 0 {
				return nil, "no signed-in " + providerLabel(provider) + " subscription on " + host.Name
			}
			chosen := eligible[0]
			for _, a := range eligible {
				if a.Default {
					chosen = a
				}
			}
			return serverLimits(provider, chosen.Limits, clock), ""
		},
		ValidateAccount: func(_ context.Context, _ domain.AgentHarness, id string) error {
			if unread || id == "" {
				return nil
			}
			for _, a := range accounts {
				if a.ID == id {
					if !a.SignedIn {
						return ports.ErrAgentAccountSignedOut
					}
					return nil
				}
			}
			return ports.ErrAgentAccountUnknown
		},
	}
}

func (s *Service) dryRoute(ctx context.Context, in SpawnInput, c *client, host domain.WorkerHost) (*domain.RoutePreviewResult, error) {
	accounts, clock, listErr := s.listServerAccountsTimed(ctx, c, host.Name)
	return in.Route(ctx, host.Name, s.routeSources(c, host, accounts, clock, listErr, s.accountPicks.host(host.Name)))
}

func (s *Service) routePool(ctx context.Context, in SpawnInput, candidates []*poolCandidate, skip func(string, error)) ([]*poolCandidate, map[string]*domain.RoutePreviewResult, error) {
	decisions := make([]*domain.RoutePreviewResult, len(candidates))
	errs := make([]error, len(candidates))
	var wg sync.WaitGroup
	for i, candidate := range candidates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			decisions[i], errs[i] = s.dryRoute(ctx, in, candidate.client, candidate.host)
		}()
	}
	wg.Wait()
	routes := map[string]*domain.RoutePreviewResult{}
	var kept []*poolCandidate
	var refusal error
	for i, candidate := range candidates {
		if err := errs[i]; err != nil && (routingRefused(err) || accountUsedUp(err)) {
			skip(candidate.host.Name, err)
			if refusal == nil {
				refusal = err
			}
			continue
		}
		if errs[i] == nil && decisions[i] != nil && decisions[i].Applied && decisions[i].Candidate != nil {
			routes[candidate.host.Name] = decisions[i]
		}
		kept = append(kept, candidate)
	}
	if len(kept) == 0 {
		return nil, nil, refusal
	}
	return kept, routes, nil
}

func bestRouted(candidates []*poolCandidate, routes map[string]*domain.RoutePreviewResult) []*poolCandidate {
	compare := func(a, b *poolCandidate) int {
		ra, rb := routes[a.host.Name], routes[b.host.Name]
		switch {
		case ra == nil && rb == nil:
			return 0
		case ra == nil:
			return 1
		case rb == nil:
			return -1
		}
		if fa, fb := ra.Reason == "subscription_headroom", rb.Reason == "subscription_headroom"; fa != fb {
			if fa {
				return 1
			}
			return -1
		}
		return smartrouting.CompareUsage(routeUsage(ra), routeUsage(rb))
	}
	best := make([]*poolCandidate, 1, len(candidates))
	best[0] = candidates[0]
	for _, candidate := range candidates[1:] {
		switch order := compare(candidate, best[0]); {
		case order < 0:
			best = append(best[:0], candidate)
		case order == 0:
			best = append(best, candidate)
		}
	}
	return best
}

func routeUsage(d *domain.RoutePreviewResult) domain.RouteCandidateUsage {
	for _, usage := range d.Candidates {
		if usage.Harness == d.Candidate.Harness && usage.Model == d.Candidate.Model && usage.AccountID == d.Candidate.AccountID {
			return usage
		}
	}
	return domain.RouteCandidateUsage{RoutePreviewCandidate: *d.Candidate}
}

// RouteOn runs route against server's accounts, usage and models, as a start
// placed there would be routed.
func (s *Service) RouteOn(ctx context.Context, server string, route ServerRoute) (*domain.RoutePreviewResult, error) {
	c, host, err := s.clientFor(ctx, server)
	if err != nil {
		return nil, err
	}
	if err := s.requireProtocol(ctx, c, host.Name); err != nil {
		return nil, err
	}
	return s.dryRoute(ctx, SpawnInput{Route: route}, c, host)
}
