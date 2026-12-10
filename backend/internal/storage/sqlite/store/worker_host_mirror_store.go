package store

import (
	"context"
	"database/sql"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

func mirroredRemoteWorkerFromRow(row gen.WorkerHostSession) domain.MirroredRemoteWorker {
	worker := domain.MirroredRemoteWorker{
		RemoteWorker: domain.RemoteWorker{
			Host: row.HostName, SessionID: row.SessionID, RemoteProjectID: row.RemoteProjectID,
			LocalProjectID: row.LocalProjectID, DisplayName: row.DisplayName, CreatedAt: row.CreatedAt,
		},
		Mirror: domain.RemoteWorkerMirror{Gone: row.Gone != 0},
	}
	if row.Snapshot != "" {
		worker.Mirror.Snapshot = []byte(row.Snapshot)
	}
	if row.SyncedAt.Valid {
		synced := row.SyncedAt.Time
		worker.Mirror.SyncedAt = &synced
	}
	return worker
}

// ListMirroredRemoteWorkers returns every remote worker with its mirror.
func (s *Store) ListMirroredRemoteWorkers(ctx context.Context) ([]domain.MirroredRemoteWorker, error) {
	rows, err := s.qr.ListWorkerHostSessions(ctx)
	if err != nil {
		return nil, errors.Errorf("list mirrored remote workers: %w", err)
	}
	out := make([]domain.MirroredRemoteWorker, 0, len(rows))
	for _, row := range rows {
		out = append(out, mirroredRemoteWorkerFromRow(row))
	}
	return out, nil
}

// GetMirroredRemoteWorker returns the remote worker with a session id, and
// false when this daemon did not place that session on a worker host.
func (s *Store) GetMirroredRemoteWorker(ctx context.Context, sessionID string) (domain.MirroredRemoteWorker, bool, error) {
	row, err := s.qr.GetWorkerHostSessionByID(ctx, sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MirroredRemoteWorker{}, false, nil
	}
	if err != nil {
		return domain.MirroredRemoteWorker{}, false, errors.Errorf("get remote worker %s: %w", sessionID, err)
	}
	return mirroredRemoteWorkerFromRow(row), true, nil
}

// UpdateRemoteWorkerMirror records what a worker host last reported about a
// remote worker.
func (s *Store) UpdateRemoteWorkerMirror(ctx context.Context, host, sessionID string, mirror domain.RemoteWorkerMirror) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	params := gen.UpdateWorkerHostSessionMirrorParams{HostName: host, SessionID: sessionID, Snapshot: string(mirror.Snapshot)}
	if mirror.SyncedAt != nil {
		params.SyncedAt = sql.NullTime{Time: *mirror.SyncedAt, Valid: true}
	}
	if mirror.Gone {
		params.Gone = 1
	}
	if err := s.qw.UpdateWorkerHostSessionMirror(ctx, params); err != nil {
		return errors.Errorf("update remote worker %s mirror: %w", sessionID, err)
	}
	return nil
}
