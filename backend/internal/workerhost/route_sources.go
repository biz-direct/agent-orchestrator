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
	case err != nil:
		s.log.Debug("worker hosts: cannot read the server's model catalog", "host", host, "agent", harness, "error", err)
		entry.err = smartrouting.CatalogUnavailable("the model list on " + host + " could not be read; update " + host + " to route its workers")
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
			if !ok || readErr != nil || (provider != domain.AgentAccountProviderClaude && provider != domain.AgentAccountProviderCodex) {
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
			loads := s.serverAccountLoads(ctx, c, host.Name, provider, candidates, picks, now)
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
			if !ok || readErr != nil {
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
			if readErr != nil || id == "" {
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
