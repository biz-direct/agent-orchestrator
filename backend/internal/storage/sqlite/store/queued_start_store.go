package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// InsertQueuedStart stores a new queued start and the request it replays.
func (s *Store) InsertQueuedStart(ctx context.Context, q domain.QueuedStart, request []byte, maxActive int) (bool, error) {
	state, err := json.Marshal(q)
	if err != nil {
		return false, errors.Errorf("encode queued start %s: %w", q.ID, err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.InsertQueuedStartWithinCap(ctx, gen.InsertQueuedStartWithinCapParams{
		ID: q.ID, ProjectID: string(q.ProjectID), ClientRequestID: q.ClientRequestID,
		StateJson: string(state), RequestJson: string(request), MaxActive: int64(maxActive),
	})
	if err != nil {
		return false, errors.Errorf("insert queued start %s: %w", q.ID, err)
	}
	return n == 1, nil
}

// UpdateQueuedStart stores q only while its row is still at revision, the one
// q was read at, in one statement. False means the row changed (a cancel, or
// another writer) and nothing was written. A start that ended drops the
// request it replayed, and one that started or a person cancelled leaves the
// list of visible ones.
func (s *Store) UpdateQueuedStart(ctx context.Context, q domain.QueuedStart, revision int64) (bool, error) {
	state, err := json.Marshal(q)
	if err != nil {
		return false, errors.Errorf("encode queued start %s: %w", q.ID, err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.UpdateQueuedStartAtRevision(ctx, gen.UpdateQueuedStartAtRevisionParams{
		Active: q.State.Active(), Dismissed: q.Dismissed(),
		StateJson: string(state), ID: q.ID, Revision: revision,
	})
	if err != nil {
		return false, errors.Errorf("update queued start %s: %w", q.ID, err)
	}
	if n != 1 {
		return false, nil
	}
	if !q.State.Active() {
		if err := s.qw.ClearQueuedStartRequest(ctx, q.ID); err != nil {
			return true, errors.Errorf("clear queued start request %s: %w", q.ID, err)
		}
	}
	return true, nil
}

// DismissQueuedStart hides a queued start that ended. False when it is still
// active or unknown.
func (s *Store) DismissQueuedStart(ctx context.Context, id string) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.DismissQueuedStart(ctx, id)
	if err != nil {
		return false, errors.Errorf("dismiss queued start %s: %w", id, err)
	}
	return n == 1, nil
}

// GetQueuedStart returns a queued start, if there is one.
func (s *Store) GetQueuedStart(ctx context.Context, id string) (domain.QueuedStart, bool, error) {
	row, err := s.qr.GetQueuedStart(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.QueuedStart{}, false, nil
	}
	if err != nil {
		return domain.QueuedStart{}, false, errors.Errorf("get queued start %s: %w", id, err)
	}
	q, err := decodeQueuedStart(row.StateJson, row.Revision)
	return q, err == nil, err
}

// GetQueuedStartByClientRequest returns the queued start a client asked for
// under clientRequestID, if any.
func (s *Store) GetQueuedStartByClientRequest(ctx context.Context, clientRequestID string) (domain.QueuedStart, bool, error) {
	if clientRequestID == "" {
		return domain.QueuedStart{}, false, nil
	}
	row, err := s.qr.GetQueuedStartByClientRequest(ctx, clientRequestID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.QueuedStart{}, false, nil
	}
	if err != nil {
		return domain.QueuedStart{}, false, errors.Errorf("get queued start by request: %w", err)
	}
	q, err := decodeQueuedStart(row.StateJson, row.Revision)
	return q, err == nil, err
}

// GetQueuedStartRequest returns the request a queued start replays; empty
// once it ended.
func (s *Store) GetQueuedStartRequest(ctx context.Context, id string) ([]byte, error) {
	request, err := s.qr.GetQueuedStartRequest(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.Errorf("get queued start request %s: %w", id, err)
	}
	return []byte(request), nil
}

// ListActiveQueuedStarts returns the queued starts the sweep still acts on.
func (s *Store) ListActiveQueuedStarts(ctx context.Context) ([]domain.QueuedStart, error) {
	rows, err := s.qr.ListActiveQueuedStarts(ctx)
	if err != nil {
		return nil, errors.Errorf("list active queued starts: %w", err)
	}
	out := make([]domain.QueuedStart, 0, len(rows))
	for _, row := range rows {
		q, err := decodeQueuedStart(row.StateJson, row.Revision)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, nil
}

// ListVisibleQueuedStarts returns the queued starts people see: waiting ones,
// and ended ones not yet dismissed.
func (s *Store) ListVisibleQueuedStarts(ctx context.Context) ([]domain.QueuedStart, error) {
	rows, err := s.qr.ListVisibleQueuedStarts(ctx)
	if err != nil {
		return nil, errors.Errorf("list queued starts: %w", err)
	}
	out := make([]domain.QueuedStart, 0, len(rows))
	for _, row := range rows {
		q, err := decodeQueuedStart(row.StateJson, row.Revision)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, nil
}

// CountActiveQueuedStarts counts the starts project keeps waiting.
func (s *Store) CountActiveQueuedStarts(ctx context.Context, project domain.ProjectID) (int, error) {
	n, err := s.qr.CountActiveQueuedStartsForProject(ctx, string(project))
	if err != nil {
		return 0, errors.Errorf("count queued starts: %w", err)
	}
	return int(n), nil
}

func decodeQueuedStart(state string, revision int64) (domain.QueuedStart, error) {
	var q domain.QueuedStart
	if err := json.Unmarshal([]byte(state), &q); err != nil {
		return domain.QueuedStart{}, errors.Errorf("decode queued start: %w", err)
	}
	q.Revision = revision
	return q, nil
}
