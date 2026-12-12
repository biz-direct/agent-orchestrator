package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// ListWorkerHostPlacements returns the global placement (project "") and every
// project that has a placement of its own, each with its pool if it has one.
func (s *Store) ListWorkerHostPlacements(ctx context.Context) ([]domain.WorkerHostPlacement, error) {
	rows, err := s.qr.ListWorkerHostPlacements(ctx)
	if err != nil {
		return nil, errors.Errorf("list worker host placements: %w", err)
	}
	pools, err := s.qr.ListWorkerHostPlacementPools(ctx)
	if err != nil {
		return nil, errors.Errorf("list worker host placement pools: %w", err)
	}
	members := map[string][]string{}
	for _, member := range pools {
		members[member.ProjectID] = append(members[member.ProjectID], member.HostName)
	}
	out := make([]domain.WorkerHostPlacement, 0, len(rows))
	for _, row := range rows {
		placement := domain.WorkerHostPlacement{ProjectID: row.ProjectID, Host: row.HostName.String}
		if placement.Host == "" {
			placement.Pool = members[row.ProjectID]
		}
		out = append(out, placement)
	}
	return out, nil
}

// SetWorkerHostPlacement saves where work runs for a project, or globally for
// project "": a pool of hosts, one host, or this computer for neither.
func (s *Store) SetWorkerHostPlacement(ctx context.Context, placement domain.WorkerHostPlacement) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return errors.Errorf("set worker host placement %q: %w", placement.ProjectID, err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	host := placement.Host
	if len(placement.Pool) > 0 {
		host = ""
	}
	if err := q.UpsertWorkerHostPlacement(ctx, gen.UpsertWorkerHostPlacementParams{
		ProjectID: placement.ProjectID,
		HostName:  sql.NullString{String: host, Valid: host != ""},
	}); err != nil {
		return errors.Errorf("set worker host placement %q: %w", placement.ProjectID, err)
	}
	if err := q.DeleteWorkerHostPlacementPool(ctx, placement.ProjectID); err != nil {
		return errors.Errorf("clear worker host placement pool %q: %w", placement.ProjectID, err)
	}
	for _, member := range placement.Pool {
		if err := q.InsertWorkerHostPlacementPoolHost(ctx, gen.InsertWorkerHostPlacementPoolHostParams{ProjectID: placement.ProjectID, HostName: member}); err != nil {
			return errors.Errorf("add %s to worker host placement pool %q: %w", member, placement.ProjectID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.Errorf("set worker host placement %q: %w", placement.ProjectID, err)
	}
	return nil
}

// ClearWorkerHostPlacement makes a project follow the global placement again.
// Its pool goes with it.
func (s *Store) ClearWorkerHostPlacement(ctx context.Context, projectID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.DeleteWorkerHostPlacement(ctx, projectID); err != nil {
		return errors.Errorf("clear worker host placement %q: %w", projectID, err)
	}
	return nil
}

func poolChoiceColumn(choice *domain.WorkerPoolChoice) string {
	if choice == nil {
		return ""
	}
	encoded, err := json.Marshal(choice)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func poolChoiceFromRow(column string) *domain.WorkerPoolChoice {
	if column == "" {
		return nil
	}
	var choice domain.WorkerPoolChoice
	if err := json.Unmarshal([]byte(column), &choice); err != nil {
		return nil
	}
	return &choice
}
