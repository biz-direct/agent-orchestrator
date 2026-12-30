package project

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// PreviewRoute evaluates the policy at the registered project path.
func (m *Service) PreviewRoute(ctx context.Context, id domain.ProjectID, input smartrouting.PreviewInput) (smartrouting.PreviewResult, error) {
	row, err := m.activeProject(ctx, id)
	if err != nil {
		return smartrouting.PreviewResult{}, err
	}
	return m.PreviewProjectRoute(ctx, row, input)
}

// PreviewRouteOn evaluates the policy at the registered project path against
// a server's sources.
func (m *Service) PreviewRouteOn(ctx context.Context, id domain.ProjectID, input smartrouting.PreviewInput, server *smartrouting.PreviewSources) (smartrouting.PreviewResult, error) {
	row, err := m.activeProject(ctx, id)
	if err != nil {
		return smartrouting.PreviewResult{}, err
	}
	return m.PreviewProjectRouteOn(ctx, row, input, server)
}

// PreviewProjectRoute evaluates the registered project snapshot supplied by the caller.
func (m *Service) PreviewProjectRoute(ctx context.Context, row domain.ProjectRecord, input smartrouting.PreviewInput) (smartrouting.PreviewResult, error) {
	return m.PreviewProjectRouteOn(ctx, row, input, nil)
}

// PreviewProjectRouteOn evaluates the policy against a server's accounts,
// usage and models when server is set, and this computer's otherwise.
func (m *Service) PreviewProjectRouteOn(ctx context.Context, row domain.ProjectRecord, input smartrouting.PreviewInput, server *smartrouting.PreviewSources) (smartrouting.PreviewResult, error) {
	switch input.EffortHint {
	case "", "normal", "higher":
	default:
		return smartrouting.PreviewResult{}, apierr.Invalid("INVALID_ROUTING_EFFORT_HINT", "effortHint must be normal or higher", nil)
	}
	sources := smartrouting.PreviewSources{Catalog: m.routingCatalog, Now: m.clock(), Clock: m.clock}
	if input.VerifyLaunchAccount {
		sources.ValidateAccount = m.routingAccountValidator
	}
	if m.routingAccounts != nil {
		sources.Accounts = func(ctx context.Context, harness domain.AgentHarness) ([]smartrouting.RoutingAccount, string, error) {
			return m.routingAccounts(ctx, harness, row.Config.Env)
		}
	}
	if m.routingQuota != nil {
		sources.Quota = func(ctx context.Context, harness domain.AgentHarness) (*domain.AgentAccountLimits, string) {
			return m.routingQuota(ctx, harness, row.Config.Env)
		}
		sources.WorkerDefault = func(ctx context.Context) smartrouting.Choice {
			harness := row.Config.Worker.Harness
			if harness == "" {
				pick := input.WorkerDefaultHarness
				if pick == nil {
					pick = m.PreferredAgent
				}
				harness = pick(ctx)
			}
			config := row.Config
			config.Worker.Harness = harness
			tuning := sessionmanager.EffectiveSpawnAgentConfig(ports.SpawnConfig{Kind: domain.KindWorker, Harness: harness}, config)
			return smartrouting.Choice{Harness: harness, Model: tuning.Model}
		}
	}
	if server != nil {
		workerDefault := sources.WorkerDefault
		sources = *server
		sources.WorkerDefault = workerDefault
		if !input.VerifyLaunchAccount {
			sources.ValidateAccount = nil
		}
	}
	result, err := smartrouting.Preview(ctx, row.Path, input, sources)
	if err != nil {
		if ctx.Err() != nil {
			return smartrouting.PreviewResult{}, ctx.Err()
		}
		return smartrouting.PreviewResult{}, apierr.Invalid("ROUTING_POLICY_UNREADABLE", err.Error(), nil)
	}
	return result, nil
}

// RoutingPolicy reads the registered project's policy with the revision an edit must name.
func (m *Service) RoutingPolicy(ctx context.Context, id domain.ProjectID) (smartrouting.PolicyState, error) {
	row, err := m.activeProject(ctx, id)
	if err != nil {
		return smartrouting.PolicyState{}, err
	}
	state, err := smartrouting.ReadState(ctx, row.Path)
	if err != nil {
		return smartrouting.PolicyState{}, routingPolicyError(ctx, err)
	}
	return state, nil
}

// EditRoutingPolicy applies one user-directed category change to the registered project's policy.
func (m *Service) EditRoutingPolicy(ctx context.Context, id domain.ProjectID, in smartrouting.EditInput) (smartrouting.EditResult, error) {
	row, err := m.activeProject(ctx, id)
	if err != nil {
		return smartrouting.EditResult{}, err
	}
	if err := m.authorizeRoutingEdit(ctx, id); err != nil {
		return smartrouting.EditResult{}, err
	}
	result, err := smartrouting.Edit(ctx, row.Path, in)
	if err != nil {
		return smartrouting.EditResult{}, routingPolicyError(ctx, err)
	}
	return result, nil
}

type sessionGetter interface {
	GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error)
}

// authorizeRoutingEdit is a guard against agents acting alone, not authentication: the session header is self-asserted.
func (m *Service) authorizeRoutingEdit(ctx context.Context, project domain.ProjectID) error {
	who := access.CallerFrom(ctx)
	if who.Kind != access.CallerSession {
		return nil
	}
	refused := apierr.Forbidden("ROUTING_EDIT_REQUIRES_USER",
		"Only the user, or this project's orchestrator at the user's direction, can change Smart Routing categories")
	getter, ok := m.store.(sessionGetter)
	if !ok {
		return refused
	}
	session, found, err := getter.GetSession(ctx, domain.SessionID(who.ID))
	if err != nil {
		return apierr.InternalCause("SESSION_LOAD_FAILED", "Failed to load the calling session", err)
	}
	if !found || session.Kind != domain.KindOrchestrator || session.ProjectID != project {
		return refused
	}
	return nil
}

func routingPolicyError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, smartrouting.ErrStaleRevision):
		return apierr.Conflict("ROUTING_POLICY_STALE", err.Error(), nil)
	case errors.Is(err, smartrouting.ErrInvalidEdit):
		return apierr.Invalid("ROUTING_POLICY_EDIT_INVALID", err.Error(), nil)
	case errors.Is(err, smartrouting.ErrUnreadablePolicy):
		return apierr.Invalid("ROUTING_POLICY_UNREADABLE", err.Error(), nil)
	default:
		return apierr.InternalCause("ROUTING_POLICY_WRITE_FAILED", "Failed to update the routing policy", err)
	}
}
