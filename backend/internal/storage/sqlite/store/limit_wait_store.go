package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// PutLimitWait stores the session's usage-limit wait, replacing any earlier
// one whatever its revision: a newly recorded limit always wins.
func (s *Store) PutLimitWait(ctx context.Context, w domain.LimitWait) error {
	state, err := json.Marshal(w)
	if err != nil {
		return errors.Errorf("encode limit wait %s: %w", w.SessionID, err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.UpsertLimitWait(ctx, gen.UpsertLimitWaitParams{
		SessionID: string(w.SessionID), Active: w.Phase.Active(), StateJson: string(state),
	}); err != nil {
		return errors.Errorf("put limit wait %s: %w", w.SessionID, err)
	}
	return nil
}

// UpdateLimitWait stores w only while the session's row is still at revision,
// the one w was read at, in one statement. False means the row changed (a new
// limit was recorded) and nothing was written.
func (s *Store) UpdateLimitWait(ctx context.Context, w domain.LimitWait, revision int64) (bool, error) {
	state, err := json.Marshal(w)
	if err != nil {
		return false, errors.Errorf("encode limit wait %s: %w", w.SessionID, err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.UpdateLimitWaitAtRevision(ctx, gen.UpdateLimitWaitAtRevisionParams{
		Active: w.Phase.Active(), StateJson: string(state), SessionID: string(w.SessionID), Revision: revision,
	})
	if err != nil {
		return false, errors.Errorf("update limit wait %s: %w", w.SessionID, err)
	}
	return n == 1, nil
}

// GetLimitWait returns the session's usage-limit wait, if it has one.
func (s *Store) GetLimitWait(ctx context.Context, id domain.SessionID) (domain.LimitWait, bool, error) {
	row, err := s.qr.GetLimitWait(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.LimitWait{}, false, nil
	}
	if err != nil {
		return domain.LimitWait{}, false, errors.Errorf("get limit wait %s: %w", id, err)
	}
	w, err := decodeLimitWait(row.StateJson, row.Revision)
	if err != nil {
		return domain.LimitWait{}, false, errors.Errorf("decode limit wait %s: %w", id, err)
	}
	return w, true, nil
}

// ListActiveLimitWaits returns the waits the recovery sweep still acts on.
func (s *Store) ListActiveLimitWaits(ctx context.Context) ([]domain.LimitWait, error) {
	rows, err := s.qr.ListActiveLimitWaits(ctx)
	if err != nil {
		return nil, errors.Errorf("list active limit waits: %w", err)
	}
	out := make([]domain.LimitWait, 0, len(rows))
	for _, row := range rows {
		w, err := decodeLimitWait(row.StateJson, row.Revision)
		if err != nil {
			return nil, errors.Errorf("decode limit wait: %w", err)
		}
		out = append(out, w)
	}
	return out, nil
}

// ListLimitWaits returns every stored wait, for the session read model.
func (s *Store) ListLimitWaits(ctx context.Context) ([]domain.LimitWait, error) {
	rows, err := s.qr.ListLimitWaits(ctx)
	if err != nil {
		return nil, errors.Errorf("list limit waits: %w", err)
	}
	out := make([]domain.LimitWait, 0, len(rows))
	for _, row := range rows {
		w, err := decodeLimitWait(row.StateJson, row.Revision)
		if err != nil {
			return nil, errors.Errorf("decode limit wait: %w", err)
		}
		out = append(out, w)
	}
	return out, nil
}

func decodeLimitWait(state string, revision int64) (domain.LimitWait, error) {
	var w domain.LimitWait
	if err := json.Unmarshal([]byte(state), &w); err != nil {
		return domain.LimitWait{}, err
	}
	w.Revision = revision
	return w, nil
}
