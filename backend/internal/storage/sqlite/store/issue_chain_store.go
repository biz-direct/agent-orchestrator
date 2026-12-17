package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// InsertIssueChain persists the starting point for a new opted-in chain.
func (s *Store) InsertIssueChain(ctx context.Context, c domain.IssueChain) (bool, error) {
	state, err := json.Marshal(c)
	if err != nil {
		return false, err
	}
	rows, err := s.qw.InsertIssueChain(ctx, gen.InsertIssueChainParams{
		ID: string(c.ID), ProjectID: string(c.ProjectID), WorkerID: string(c.WorkerID),
		RetainWorker: !c.Fresh && !c.Finished, Pending: true, StateJson: string(state),
	})
	return rows != 0, err
}

// GetIssueChain reads the durable cursor for a starting session.
func (s *Store) GetIssueChain(ctx context.Context, id domain.SessionID) (domain.IssueChain, bool, error) {
	state, err := s.qr.GetIssueChain(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.IssueChain{}, false, nil
	}
	var c domain.IssueChain
	if err != nil {
		return c, false, err
	}
	err = json.Unmarshal([]byte(state), &c)
	return c, err == nil, err
}

// ListPendingIssueChains lists runnable chains and chains with unsent reports.
func (s *Store) ListPendingIssueChains(ctx context.Context) ([]domain.IssueChain, error) {
	states, err := s.qr.ListPendingIssueChains(ctx)
	if err != nil {
		return nil, err
	}
	chains := make([]domain.IssueChain, 0, len(states))
	for _, state := range states {
		var c domain.IssueChain
		if err := json.Unmarshal([]byte(state), &c); err != nil {
			return nil, err
		}
		chains = append(chains, c)
	}
	return chains, nil
}

// UpdateIssueChain saves a chain and any pending ticket reservation.
func (s *Store) UpdateIssueChain(ctx context.Context, c domain.IssueChain) error {
	return updateIssueChain(ctx, s.qw, c)
}

func updateIssueChain(ctx context.Context, q *gen.Queries, c domain.IssueChain) error {
	state, err := json.Marshal(c)
	if err != nil {
		return err
	}
	var reserved int64
	if c.Handoff != nil && c.Handoff.Attempted && !c.Finished {
		reserved = int64(c.Handoff.Issue)
	}
	return q.UpdateIssueChain(ctx, gen.UpdateIssueChainParams{
		ReservedIssue: reserved,
		ID:            string(c.ID), WorkerID: string(c.WorkerID), RetainWorker: !c.Fresh && !c.Finished,
		Pending: (!c.Paused && !c.Finished) || c.Notice != nil, StateJson: string(state),
	})
}

// AdvanceIssueChain commits the handoff and a reused worker’s new issue together.
func (s *Store) AdvanceIssueChain(ctx context.Context, c domain.IssueChain) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "advance issue chain", func(q *gen.Queries) error {
		if !c.Fresh {
			issue := domain.IssueID(strconv.Itoa(c.Issue))
			if err := q.AssignIssueChainTicket(ctx, gen.AssignIssueChainTicketParams{ID: c.WorkerID, IssueID: issue, UpdatedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return updateIssueChain(ctx, q, c)
	})
}

// RetainedIssueChainWorker reports whether a reuse chain still needs this worker.
func (s *Store) RetainedIssueChainWorker(ctx context.Context, id domain.SessionID) (bool, error) {
	return s.qr.RetainedIssueChainWorker(ctx, string(id))
}

// IssueChainReservation finds another chain’s reservation for the pending ticket.
func (s *Store) IssueChainReservation(ctx context.Context, c domain.IssueChain) (domain.SessionID, error) {
	id, err := s.qr.GetIssueChainReservation(ctx, gen.GetIssueChainReservationParams{
		ProjectID: string(c.ProjectID), ReservedIssue: int64(c.Handoff.Issue), ID: string(c.ID),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return domain.SessionID(id), err
}
