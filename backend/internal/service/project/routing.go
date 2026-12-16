package project

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// PreviewRoute evaluates the policy at the registered project path.
func (m *Service) PreviewRoute(ctx context.Context, id domain.ProjectID, input smartrouting.PreviewInput) (smartrouting.PreviewResult, error) {
	row, err := m.activeProject(ctx, id)
	if err != nil {
		return smartrouting.PreviewResult{}, err
	}
	switch input.EffortHint {
	case "", "normal", "higher":
	default:
		return smartrouting.PreviewResult{}, apierr.Invalid("INVALID_ROUTING_EFFORT_HINT", "effortHint must be normal or higher", nil)
	}
	result, err := smartrouting.Preview(ctx, row.Path, input, m.routingCatalog)
	if err != nil {
		if ctx.Err() != nil {
			return smartrouting.PreviewResult{}, ctx.Err()
		}
		if errors.Is(err, smartrouting.ErrCatalogLookup) {
			return smartrouting.PreviewResult{}, apierr.InternalCause("ROUTING_CATALOG_READ_FAILED", "Failed to read the saved model catalog", err)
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
	result, err := smartrouting.Edit(ctx, row.Path, in)
	if err != nil {
		return smartrouting.EditResult{}, routingPolicyError(ctx, err)
	}
	return result, nil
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
