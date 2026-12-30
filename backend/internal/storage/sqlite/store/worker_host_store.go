package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

func workerHostFromRow(row gen.WorkerHost) (domain.WorkerHost, error) {
	host := domain.WorkerHost{
		Name: row.Name, URL: row.URL, HostID: row.HostID, AddedAt: row.AddedAt,
		Settings: domain.WorkerHostSettings{
			WorkerLimit: int(row.WorkerLimit), RetentionDays: int(row.RetentionDays), IdleNoticeMinutes: int(row.IdleNoticeMinutes),
		},
		Health: domain.WorkerHostHealth{
			State: domain.WorkerHostState(row.State), Reason: row.StateReason, LiveWorkers: int(row.LiveWorkers),
			ProtocolVersion: int(row.ProtocolVersion),
		},
	}
	if row.CheckedAt.Valid {
		checked := row.CheckedAt.Time
		host.Health.CheckedAt = &checked
	}
	if row.AutoUpdate.Valid {
		on := row.AutoUpdate.Int64 == 1
		host.AutoUpdate = &on
	}
	if row.LastUpdatedAt.Valid {
		updated := row.LastUpdatedAt.Time
		host.LastUpdatedAt = &updated
	}
	host.LastUpdatedTo = row.LastUpdatedTo
	if err := json.Unmarshal([]byte(row.AutoLimit), &host.Settings.AutoLimit); err != nil {
		return domain.WorkerHost{}, errors.Errorf("read worker host %s auto limit: %w", row.Name, err)
	}
	return host, nil
}

// SetWorkerHostAutoUpdate saves a host's own choice to be kept updated; nil
// makes it follow the global default.
func (s *Store) SetWorkerHostAutoUpdate(ctx context.Context, name string, on *bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var value sql.NullInt64
	if on != nil {
		value = sql.NullInt64{Int64: boolInt(*on), Valid: true}
	}
	if err := s.qw.UpdateWorkerHostAutoUpdate(ctx, gen.UpdateWorkerHostAutoUpdateParams{Name: name, AutoUpdate: value}); err != nil {
		return errors.Errorf("update worker host %s auto update: %w", name, err)
	}
	return nil
}

// RecordWorkerHostUpdated stores a host's last successful update.
func (s *Store) RecordWorkerHostUpdated(ctx context.Context, name, version string, at time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := s.qw.RecordWorkerHostUpdated(ctx, gen.RecordWorkerHostUpdatedParams{
		Name: name, LastUpdatedTo: version, LastUpdatedAt: sql.NullTime{Time: at.UTC(), Valid: true},
	})
	if err != nil {
		return errors.Errorf("record worker host %s update: %w", name, err)
	}
	return nil
}

// WorkerHostAutoUpdateDefault reports whether servers are kept updated by
// default.
func (s *Store) WorkerHostAutoUpdateDefault(ctx context.Context) (bool, error) {
	row, err := s.qr.GetWorkerHostDefaults(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errors.Errorf("get worker host defaults: %w", err)
	}
	return row.AutoUpdate == 1, nil
}

// SetWorkerHostAutoUpdateDefault saves whether servers are kept updated by
// default.
func (s *Store) SetWorkerHostAutoUpdateDefault(ctx context.Context, on bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.UpdateWorkerHostDefaults(ctx, boolInt(on)); err != nil {
		return errors.Errorf("update worker host defaults: %w", err)
	}
	return nil
}

// ListWorkerHosts returns every paired worker host by name.
func (s *Store) ListWorkerHosts(ctx context.Context) ([]domain.WorkerHost, error) {
	rows, err := s.qr.ListWorkerHosts(ctx)
	if err != nil {
		return nil, errors.Errorf("list worker hosts: %w", err)
	}
	out := make([]domain.WorkerHost, 0, len(rows))
	for _, row := range rows {
		host, err := workerHostFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, host)
	}
	return out, nil
}

// GetWorkerHost returns one worker host, and false when none has that name.
func (s *Store) GetWorkerHost(ctx context.Context, name string) (domain.WorkerHost, bool, error) {
	row, err := s.qr.GetWorkerHost(ctx, name)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.WorkerHost{}, false, nil
	}
	if err != nil {
		return domain.WorkerHost{}, false, errors.Errorf("get worker host %s: %w", name, err)
	}
	host, err := workerHostFromRow(row)
	return host, err == nil, err
}

// InsertWorkerHost saves a newly paired worker host.
func (s *Store) InsertWorkerHost(ctx context.Context, host domain.WorkerHost) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	autoLimit, err := json.Marshal(host.Settings.AutoLimit)
	if err != nil {
		return err
	}
	err = s.qw.InsertWorkerHost(ctx, gen.InsertWorkerHostParams{
		Name: host.Name, URL: host.URL, HostID: host.HostID, AddedAt: host.AddedAt, AutoLimit: string(autoLimit),
		WorkerLimit:       int64(host.Settings.WorkerLimit),
		RetentionDays:     int64(host.Settings.RetentionDays),
		IdleNoticeMinutes: int64(host.Settings.IdleNoticeMinutes),
	})
	if err != nil {
		return errors.Errorf("insert worker host %s: %w", host.Name, err)
	}
	return nil
}

// UpdateWorkerHostAddress records a new address for a paired worker host.
func (s *Store) UpdateWorkerHostAddress(ctx context.Context, name, url string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.UpdateWorkerHostAddress(ctx, gen.UpdateWorkerHostAddressParams{Name: name, URL: url}); err != nil {
		return errors.Errorf("update worker host %s address: %w", name, err)
	}
	return nil
}

// UpdateWorkerHostSettings replaces a worker host's settings.
func (s *Store) UpdateWorkerHostSettings(ctx context.Context, name string, settings domain.WorkerHostSettings) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	autoLimit, err := json.Marshal(settings.AutoLimit)
	if err != nil {
		return err
	}
	err = s.qw.UpdateWorkerHostSettings(ctx, gen.UpdateWorkerHostSettingsParams{
		Name:              name,
		WorkerLimit:       int64(settings.WorkerLimit),
		RetentionDays:     int64(settings.RetentionDays),
		IdleNoticeMinutes: int64(settings.IdleNoticeMinutes),
		AutoLimit:         string(autoLimit),
	})
	if err != nil {
		return errors.Errorf("update worker host %s settings: %w", name, err)
	}
	return nil
}

// RecordWorkerHostHealth stores the latest health check of a worker host.
func (s *Store) RecordWorkerHostHealth(ctx context.Context, name string, health domain.WorkerHostHealth) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var checked sql.NullTime
	if health.CheckedAt != nil {
		checked = sql.NullTime{Time: health.CheckedAt.UTC(), Valid: true}
	}
	err := s.qw.UpdateWorkerHostHealth(ctx, gen.UpdateWorkerHostHealthParams{
		Name: name, State: string(health.State), StateReason: health.Reason,
		LiveWorkers: int64(health.LiveWorkers), CheckedAt: checked,
		ProtocolVersion: int64(health.ProtocolVersion),
	})
	if err != nil {
		return errors.Errorf("record worker host %s health: %w", name, err)
	}
	return nil
}

// DeleteWorkerHost forgets a worker host with its project links, remote
// workers and relayed reports. It reports false when none had that name.
func (s *Store) DeleteWorkerHost(ctx context.Context, name string) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var rows int64
	err := s.inTx(ctx, "delete worker host "+name, func(q *gen.Queries) error {
		if err := q.RecordRemovedWorkerHostSessions(ctx, gen.RecordRemovedWorkerHostSessionsParams{RemovedAt: time.Now().UTC(), HostName: name}); err != nil {
			return err
		}
		var err error
		rows, err = q.DeleteWorkerHost(ctx, name)
		return err
	})
	if err != nil {
		return false, err
	}
	return rows > 0, nil
}

// GetRemovedRemoteWorker returns the worker of a removed host with a session id.
func (s *Store) GetRemovedRemoteWorker(ctx context.Context, sessionID string) (domain.RemovedRemoteWorker, bool, error) {
	row, err := s.qr.GetRemovedWorkerHostSession(ctx, sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.RemovedRemoteWorker{}, false, nil
	}
	if err != nil {
		return domain.RemovedRemoteWorker{}, false, errors.Errorf("get removed remote worker %s: %w", sessionID, err)
	}
	return domain.RemovedRemoteWorker{SessionID: row.SessionID, Host: row.HostName, RemovedAt: row.RemovedAt}, true, nil
}

// ListWorkerHostProjects returns every link from a local project to its
// clone on a worker host.
func (s *Store) ListWorkerHostProjects(ctx context.Context) ([]domain.WorkerHostProject, error) {
	rows, err := s.qr.ListWorkerHostProjects(ctx)
	if err != nil {
		return nil, errors.Errorf("list worker host projects: %w", err)
	}
	out := make([]domain.WorkerHostProject, 0, len(rows))
	for _, row := range rows {
		out = append(out, domain.WorkerHostProject{Host: row.HostName, LocalProjectID: row.LocalProjectID, RemoteProjectID: row.RemoteProjectID})
	}
	return out, nil
}

// AddWorkerHostProject records a project link; an existing link is kept.
func (s *Store) AddWorkerHostProject(ctx context.Context, link domain.WorkerHostProject) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := s.qw.InsertWorkerHostProject(ctx, gen.InsertWorkerHostProjectParams{
		HostName: link.Host, LocalProjectID: link.LocalProjectID, RemoteProjectID: link.RemoteProjectID,
	})
	if err != nil {
		return errors.Errorf("add worker host project %s/%s: %w", link.Host, link.LocalProjectID, err)
	}
	return nil
}

// ListRemoteWorkers returns every worker this daemon placed on a worker host.
func (s *Store) ListRemoteWorkers(ctx context.Context) ([]domain.RemoteWorker, error) {
	rows, err := s.qr.ListWorkerHostSessions(ctx)
	if err != nil {
		return nil, errors.Errorf("list remote workers: %w", err)
	}
	out := make([]domain.RemoteWorker, 0, len(rows))
	for _, row := range rows {
		out = append(out, domain.RemoteWorker{
			Host: row.HostName, SessionID: row.SessionID, RemoteProjectID: row.RemoteProjectID,
			LocalProjectID: row.LocalProjectID, DisplayName: row.DisplayName, CreatedAt: row.CreatedAt,
			PoolChoice: fromJSONColumn[domain.WorkerPoolChoice](row.PoolChoice), RoutingDecision: fromJSONColumn[domain.RoutePreviewResult](row.RoutingDecision), AccountKey: row.AccountKey,
		})
	}
	return out, nil
}

// AddRemoteWorker records a worker placed on a worker host.
func (s *Store) AddRemoteWorker(ctx context.Context, worker domain.RemoteWorker) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	createdAt := worker.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	err := s.qw.InsertWorkerHostSession(ctx, gen.InsertWorkerHostSessionParams{
		HostName: worker.Host, SessionID: worker.SessionID, RemoteProjectID: worker.RemoteProjectID,
		LocalProjectID: worker.LocalProjectID, DisplayName: worker.DisplayName, CreatedAt: createdAt,
		PoolChoice: jsonColumn(worker.PoolChoice), RoutingDecision: jsonColumn(worker.RoutingDecision), AccountKey: worker.AccountKey,
	})
	if err != nil {
		return errors.Errorf("add remote worker %s/%s: %w", worker.Host, worker.SessionID, err)
	}
	if err := s.qw.ForgetRemovedWorkerHostSession(ctx, worker.SessionID); err != nil {
		return errors.Errorf("add remote worker %s/%s: %w", worker.Host, worker.SessionID, err)
	}
	return nil
}

// ListRelayedWorkerHostReports returns the host's report ids already
// delivered to a local orchestrator.
func (s *Store) ListRelayedWorkerHostReports(ctx context.Context, host string) ([]string, error) {
	ids, err := s.qr.ListWorkerHostRelayedReports(ctx, host)
	if err != nil {
		return nil, errors.Errorf("list relayed reports of %s: %w", host, err)
	}
	return ids, nil
}

// MarkWorkerHostReportRelayed records a host report as delivered.
func (s *Store) MarkWorkerHostReportRelayed(ctx context.Context, host, reportID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.InsertWorkerHostRelayedReport(ctx, gen.InsertWorkerHostRelayedReportParams{HostName: host, ReportID: reportID}); err != nil {
		return errors.Errorf("mark report %s of %s relayed: %w", reportID, host, err)
	}
	return nil
}

// ForgetWorkerHostRelayedReports drops delivered-report ids the host no
// longer lists.
func (s *Store) ForgetWorkerHostRelayedReports(ctx context.Context, host string, reportIDs []string) error {
	if len(reportIDs) == 0 {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "forget relayed worker host reports", func(q *gen.Queries) error {
		for _, id := range reportIDs {
			if err := q.DeleteWorkerHostRelayedReport(ctx, gen.DeleteWorkerHostRelayedReportParams{HostName: host, ReportID: id}); err != nil {
				return err
			}
		}
		return nil
	})
}
