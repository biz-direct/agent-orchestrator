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
			PoolChoice: fromJSONColumn[domain.WorkerPoolChoice](row.PoolChoice), RoutingDecision: fromJSONColumn[domain.RoutePreviewResult](row.RoutingDecision), AccountKey: row.AccountKey,
		},
		Mirror: domain.RemoteWorkerMirror{Gone: row.Gone != 0, GoneReason: row.GoneReason},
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
// false when this daemon did not place that session on a worker host. Workers
// recorded before host projects carried the host's name can share an id across
// hosts; such an id names no single worker and is refused.
func (s *Store) GetMirroredRemoteWorker(ctx context.Context, sessionID string) (domain.MirroredRemoteWorker, bool, error) {
	rows, err := s.qr.ListWorkerHostSessionsByID(ctx, sessionID)
	if err != nil {
		return domain.MirroredRemoteWorker{}, false, errors.Errorf("get remote worker %s: %w", sessionID, err)
	}
	switch len(rows) {
	case 0:
		return domain.MirroredRemoteWorker{}, false, nil
	case 1:
		return mirroredRemoteWorkerFromRow(rows[0]), true, nil
	default:
		return domain.MirroredRemoteWorker{}, false, domain.ErrRemoteWorkerAmbiguous
	}
}

// RelinkWorkerHostProject points a local project at another project on a
// worker host, replacing the link it had.
func (s *Store) RelinkWorkerHostProject(ctx context.Context, link domain.WorkerHostProject) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := s.qw.SetWorkerHostProjectRemoteID(ctx, gen.SetWorkerHostProjectRemoteIDParams{
		HostName: link.Host, LocalProjectID: link.LocalProjectID, RemoteProjectID: link.RemoteProjectID,
	})
	if err != nil {
		return errors.Errorf("relink worker host project %s/%s: %w", link.Host, link.LocalProjectID, err)
	}
	return nil
}

// UpdateRemoteWorkerMirror records what a worker host last reported about a
// remote worker.
func (s *Store) UpdateRemoteWorkerMirror(ctx context.Context, host, sessionID string, mirror domain.RemoteWorkerMirror) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	params := gen.UpdateWorkerHostSessionMirrorParams{HostName: host, SessionID: sessionID, Snapshot: string(mirror.Snapshot), GoneReason: mirror.GoneReason}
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
