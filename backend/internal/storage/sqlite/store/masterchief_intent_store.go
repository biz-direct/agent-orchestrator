package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// CreateMasterChiefIntent stores a prepared intent once per client key. A key
// already used returns that intent with false.
func (s *Store) CreateMasterChiefIntent(ctx context.Context, in domain.MasterChiefIntent) (domain.MasterChiefIntent, bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return domain.MasterChiefIntent{}, false, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.MasterChiefIntent{}, false, errors.Errorf("create masterchief intent: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	existing, err := q.GetMasterChiefIntentByClientKey(ctx, in.ClientKey)
	if err == nil {
		return masterChiefIntentFromGen(existing), false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefIntent{}, false, errors.Errorf("read masterchief intent key: %w", err)
	}
	at := in.CreatedAt.UTC()
	if err := q.InsertMasterChiefIntent(ctx, gen.InsertMasterChiefIntentParams{
		ID: in.ID, ClientKey: in.ClientKey, Kind: string(in.Kind), ProjectID: string(in.ProjectID), ProjectName: in.ProjectName,
		SessionID: string(in.SessionID), Generation: in.Generation, Permissions: string(in.Permissions),
		MessageID: in.MessageID, RequestID: in.RequestID, Text: in.Text, PayloadHash: in.PayloadHash, WakeKind: string(in.WakeKind),
		Epoch: in.Epoch, ExpiresAt: in.ExpiresAt.UTC(), CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		return domain.MasterChiefIntent{}, false, errors.Errorf("insert masterchief intent: %w", err)
	}
	row, err := q.GetMasterChiefIntent(ctx, in.ID)
	if err != nil {
		return domain.MasterChiefIntent{}, false, errors.Errorf("read masterchief intent: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.MasterChiefIntent{}, false, errors.Errorf("commit masterchief intent: %w", err)
	}
	return masterChiefIntentFromGen(row), true, nil
}

// MasterChiefIntent reads one intent; false when none.
func (s *Store) MasterChiefIntent(ctx context.Context, id string) (domain.MasterChiefIntent, bool, error) {
	row, err := s.qr.GetMasterChiefIntent(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefIntent{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefIntent{}, false, errors.Errorf("read masterchief intent: %w", err)
	}
	return masterChiefIntentFromGen(row), true, nil
}

// MasterChiefIntentByClientKey reads the intent a client key prepared; false when none.
func (s *Store) MasterChiefIntentByClientKey(ctx context.Context, clientKey string) (domain.MasterChiefIntent, bool, error) {
	row, err := s.qr.GetMasterChiefIntentByClientKey(ctx, clientKey)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefIntent{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefIntent{}, false, errors.Errorf("read masterchief intent key: %w", err)
	}
	return masterChiefIntentFromGen(row), true, nil
}

// ConfirmMasterChiefIntent claims a prepared intent's one handoff at the shown
// version and payload before it expires; false when another decision won or
// anything it was shown with changed.
func (s *Store) ConfirmMasterChiefIntent(ctx context.Context, id string, expectedVersion int64, payloadHash string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	rows, err := s.qw.ConfirmMasterChiefIntent(ctx, gen.ConfirmMasterChiefIntentParams{
		At: at.UTC(), DecidedAt: nullTime(at.UTC()), ID: id, ExpectedVersion: expectedVersion, PayloadHash: payloadHash, Now: at.UTC(),
	})
	if err != nil {
		return false, errors.Errorf("confirm masterchief intent: %w", err)
	}
	return rows == 1, nil
}

// CloseMasterChiefIntent ends a prepared intent without a handoff; false when it was no longer prepared.
func (s *Store) CloseMasterChiefIntent(ctx context.Context, id string, state domain.MasterChiefIntentState, reason string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	rows, err := s.qw.CloseMasterChiefIntent(ctx, gen.CloseMasterChiefIntentParams{
		State: string(state), Reason: reason, At: at.UTC(), DecidedAt: nullTime(at.UTC()), FinishedAt: nullTime(at.UTC()), ID: id,
	})
	if err != nil {
		return false, errors.Errorf("close masterchief intent: %w", err)
	}
	return rows == 1, nil
}

// FinishMasterChiefIntent records how a confirmed or uncertain handoff ended; false when it already ended.
func (s *Store) FinishMasterChiefIntent(ctx context.Context, id string, state domain.MasterChiefIntentState, reason, receipt string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	finished := nullTime(at.UTC())
	if state == domain.IntentUncertain {
		finished = sql.NullTime{}
	}
	rows, err := s.qw.FinishMasterChiefIntent(ctx, gen.FinishMasterChiefIntentParams{
		State: string(state), Reason: reason, Receipt: receipt, At: at.UTC(), FinishedAt: finished, ID: id,
	})
	if err != nil {
		return false, errors.Errorf("finish masterchief intent: %w", err)
	}
	return rows == 1, nil
}

// MasterChiefIntentsInState lists the oldest intents in one state first.
func (s *Store) MasterChiefIntentsInState(ctx context.Context, state domain.MasterChiefIntentState, limit int) ([]domain.MasterChiefIntent, error) {
	rows, err := s.qr.ListMasterChiefIntentsInState(ctx, gen.ListMasterChiefIntentsInStateParams{State: string(state), RowLimit: int64(limit)})
	if err != nil {
		return nil, errors.Errorf("list masterchief intents: %w", err)
	}
	return masterChiefIntentsFromGen(rows), nil
}

// MasterChiefIntents lists the newest intents first.
func (s *Store) MasterChiefIntents(ctx context.Context, limit int) ([]domain.MasterChiefIntent, error) {
	rows, err := s.qr.ListMasterChiefIntents(ctx, int64(limit))
	if err != nil {
		return nil, errors.Errorf("list masterchief intents: %w", err)
	}
	return masterChiefIntentsFromGen(rows), nil
}

func masterChiefIntentsFromGen(rows []gen.MasterchiefIntent) []domain.MasterChiefIntent {
	out := make([]domain.MasterChiefIntent, 0, len(rows))
	for _, r := range rows {
		out = append(out, masterChiefIntentFromGen(r))
	}
	return out
}

func masterChiefIntentFromGen(r gen.MasterchiefIntent) domain.MasterChiefIntent {
	return domain.MasterChiefIntent{
		ID: r.ID, ClientKey: r.ClientKey, Kind: domain.MasterChiefIntentKind(r.Kind), State: domain.MasterChiefIntentState(r.State),
		Reason: r.Reason, ProjectID: domain.ProjectID(r.ProjectID), ProjectName: r.ProjectName, SessionID: domain.SessionID(r.SessionID),
		Generation: r.Generation, Permissions: domain.PermissionMode(r.Permissions), MessageID: r.MessageID, RequestID: r.RequestID,
		Text: r.Text, PayloadHash: r.PayloadHash, WakeKind: domain.MasterChiefWakeKind(r.WakeKind), Epoch: r.Epoch, Version: r.Version,
		Receipt: r.Receipt, ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		DecidedAt: nullTimeToTimePtr(r.DecidedAt), FinishedAt: nullTimeToTimePtr(r.FinishedAt),
	}
}
