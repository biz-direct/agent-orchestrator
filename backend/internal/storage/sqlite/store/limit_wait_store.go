package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// PutLimitWait stores the session's usage-limit wait, replacing any earlier one.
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

// GetLimitWait returns the session's usage-limit wait, if it has one.
func (s *Store) GetLimitWait(ctx context.Context, id domain.SessionID) (domain.LimitWait, bool, error) {
	state, err := s.qr.GetLimitWait(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.LimitWait{}, false, nil
	}
	if err != nil {
		return domain.LimitWait{}, false, errors.Errorf("get limit wait %s: %w", id, err)
	}
	var w domain.LimitWait
	if err := json.Unmarshal([]byte(state), &w); err != nil {
		return domain.LimitWait{}, false, errors.Errorf("decode limit wait %s: %w", id, err)
	}
	return w, true, nil
}

// ListActiveLimitWaits returns the waits the recovery sweep still acts on.
func (s *Store) ListActiveLimitWaits(ctx context.Context) ([]domain.LimitWait, error) {
	states, err := s.qr.ListActiveLimitWaits(ctx)
	if err != nil {
		return nil, errors.Errorf("list active limit waits: %w", err)
	}
	return decodeLimitWaits(states)
}

// ListLimitWaits returns every stored wait, for the session read model.
func (s *Store) ListLimitWaits(ctx context.Context) ([]domain.LimitWait, error) {
	states, err := s.qr.ListLimitWaits(ctx)
	if err != nil {
		return nil, errors.Errorf("list limit waits: %w", err)
	}
	return decodeLimitWaits(states)
}

func decodeLimitWaits(states []string) ([]domain.LimitWait, error) {
	out := make([]domain.LimitWait, 0, len(states))
	for _, state := range states {
		var w domain.LimitWait
		if err := json.Unmarshal([]byte(state), &w); err != nil {
			return nil, errors.Errorf("decode limit wait: %w", err)
		}
		out = append(out, w)
	}
	return out, nil
}
