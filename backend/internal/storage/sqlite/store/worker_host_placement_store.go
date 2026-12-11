package store

import (
	"context"
	"database/sql"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// ListWorkerHostPlacements returns the global placement (project "") and every
// project that has a placement of its own.
func (s *Store) ListWorkerHostPlacements(ctx context.Context) ([]domain.WorkerHostPlacement, error) {
	rows, err := s.qr.ListWorkerHostPlacements(ctx)
	if err != nil {
		return nil, errors.Errorf("list worker host placements: %w", err)
	}
	out := make([]domain.WorkerHostPlacement, 0, len(rows))
	for _, row := range rows {
		out = append(out, domain.WorkerHostPlacement{ProjectID: row.ProjectID, Host: row.HostName.String})
	}
	return out, nil
}

// SetWorkerHostPlacement saves where work runs for a project, or globally for
// project "". An empty host means this computer.
func (s *Store) SetWorkerHostPlacement(ctx context.Context, placement domain.WorkerHostPlacement) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := s.qw.UpsertWorkerHostPlacement(ctx, gen.UpsertWorkerHostPlacementParams{
		ProjectID: placement.ProjectID,
		HostName:  sql.NullString{String: placement.Host, Valid: placement.Host != ""},
	})
	if err != nil {
		return errors.Errorf("set worker host placement %q: %w", placement.ProjectID, err)
	}
	return nil
}

// ClearWorkerHostPlacement makes a project follow the global placement again.
func (s *Store) ClearWorkerHostPlacement(ctx context.Context, projectID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.DeleteWorkerHostPlacement(ctx, projectID); err != nil {
		return errors.Errorf("clear worker host placement %q: %w", projectID, err)
	}
	return nil
}
