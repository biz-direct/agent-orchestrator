package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// maxMasterChiefDecisions bounds the redacted decision record.
const maxMasterChiefDecisions = 1000

// MasterChief reads the identity; false when MasterChief was never activated.
func (s *Store) MasterChief(ctx context.Context) (domain.MasterChief, bool, error) {
	row, err := s.qr.GetMasterChief(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChief{}, false, nil
	}
	if err != nil {
		return domain.MasterChief{}, false, errors.Errorf("read masterchief: %w", err)
	}
	return masterChiefFromGen(row), true, nil
}

// CreateMasterChief inserts the identity active; false when one already exists.
func (s *Store) CreateMasterChief(ctx context.Context, chiefID, homeThreadID string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	at = at.UTC()
	n, err := s.qw.CreateMasterChief(ctx, gen.CreateMasterChiefParams{
		ChiefID: chiefID, HomeThreadID: homeThreadID, ActivatedAt: nullTime(at), CreatedAt: at, UpdatedAt: at,
	})
	if err != nil {
		return false, errors.Errorf("create masterchief: %w", err)
	}
	return n == 1, nil
}

// SetMasterChiefActive pauses or resumes the identity at expectedVersion; false when
// the row was not at that version or already in that state.
func (s *Store) SetMasterChiefActive(ctx context.Context, active bool, expectedVersion int64, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	var n int64
	var err error
	if active {
		n, err = s.qw.ResumeMasterChief(ctx, gen.ResumeMasterChiefParams{At: nullTime(at.UTC()), ExpectedVersion: expectedVersion})
	} else {
		n, err = s.qw.PauseMasterChief(ctx, gen.PauseMasterChiefParams{At: nullTime(at.UTC()), ExpectedVersion: expectedVersion})
	}
	if err != nil {
		return false, errors.Errorf("set masterchief active=%t: %w", active, err)
	}
	return n == 1, nil
}

// RecordMasterChiefDecision appends one redacted decision and drops the oldest past the bound.
func (s *Store) RecordMasterChiefDecision(ctx context.Context, d domain.MasterChiefDecision) error {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	allowed := int64(0)
	if d.Allowed {
		allowed = 1
	}
	if err := s.qw.InsertMasterChiefDecision(ctx, gen.InsertMasterChiefDecisionParams{
		ID: d.ID, RequestID: d.RequestID, Action: string(d.Action), Allowed: allowed, Reason: string(d.Reason),
		CallerKind: string(d.CallerKind), Epoch: d.Epoch, EgressProvider: d.EgressProvider,
		EgressEvidenceCount: int64(d.EgressEvidenceCount), CreatedAt: d.CreatedAt.UTC(),
	}); err != nil {
		return errors.Errorf("record masterchief decision: %w", err)
	}
	if err := s.qw.PruneMasterChiefDecisions(ctx, maxMasterChiefDecisions); err != nil {
		return errors.Errorf("prune masterchief decisions: %w", err)
	}
	return nil
}

// MasterChiefDecisions lists the newest decisions first.
func (s *Store) MasterChiefDecisions(ctx context.Context, limit int) ([]domain.MasterChiefDecision, error) {
	rows, err := s.qr.ListMasterChiefDecisions(ctx, int64(limit))
	if err != nil {
		return nil, errors.Errorf("list masterchief decisions: %w", err)
	}
	out := make([]domain.MasterChiefDecision, len(rows))
	for i, r := range rows {
		out[i] = domain.MasterChiefDecision{
			ID: r.ID, RequestID: r.RequestID, Action: domain.MasterChiefAction(r.Action), Allowed: r.Allowed == 1,
			Reason: domain.MasterChiefReason(r.Reason), CallerKind: domain.MasterChiefCallerKind(r.CallerKind),
			Epoch: r.Epoch, EgressProvider: r.EgressProvider, EgressEvidenceCount: int(r.EgressEvidenceCount), CreatedAt: r.CreatedAt,
		}
	}
	return out, nil
}

// LatestFinishedProviderTurn is the newest turn session completed on the conversation's
// active lineage with a provider turn id; false when it has none.
func (s *Store) LatestFinishedProviderTurn(ctx context.Context, conversationID string, session domain.SessionID) (providerTurnID string, completedAt *time.Time, found bool, err error) {
	row, err := s.qr.SelectLatestFinishedProviderTurn(ctx, gen.SelectLatestFinishedProviderTurnParams{ConversationID: conversationID, SessionID: session})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, false, errors.Errorf("latest finished provider turn of %s: %w", conversationID, err)
	}
	return row.ProviderTurnID, nullTimeToTimePtr(row.CompletedAt), true, nil
}

func masterChiefFromGen(r gen.MasterchiefIdentity) domain.MasterChief {
	return domain.MasterChief{
		ChiefID: r.ChiefID, HomeThreadID: r.HomeThreadID, Active: r.Active == 1, Epoch: r.Epoch, Version: r.Version,
		ActivatedAt: nullTimeToTimePtr(r.ActivatedAt), PausedAt: nullTimeToTimePtr(r.PausedAt),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}
