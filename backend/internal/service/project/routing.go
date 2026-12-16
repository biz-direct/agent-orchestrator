package project

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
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
		return smartrouting.PreviewResult{}, apierr.Invalid("ROUTING_POLICY_UNREADABLE", err.Error(), nil)
	}
	return result, nil
}
