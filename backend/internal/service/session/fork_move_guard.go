package session

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

type delegationReader interface {
	IsSessionDelegated(ctx context.Context, id domain.SessionID) (bool, error)
}

// refuseDelegatedMove keeps a session another computer placed on this server
// from moving away: that computer tracks it here (fork decision 7).
func (s *Service) refuseDelegatedMove(ctx context.Context, id domain.SessionID) error {
	reader, ok := s.store.(delegationReader)
	if !ok {
		return nil
	}
	delegated, err := reader.IsSessionDelegated(ctx, id)
	if err != nil {
		return err
	}
	if delegated {
		return apierr.Conflict("MOVE_DELEGATED_SESSION", "Another computer placed this session on this server, so it cannot move.", nil)
	}
	return nil
}
