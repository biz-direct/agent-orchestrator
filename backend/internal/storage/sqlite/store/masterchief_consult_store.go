package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// CreateMasterChiefConsultation stores a prepared consultation and its targets
// once per client key. A key already used returns that consultation with false.
func (s *Store) CreateMasterChiefConsultation(ctx context.Context, c domain.MasterChiefConsultation) (domain.MasterChiefConsultation, bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return domain.MasterChiefConsultation{}, false, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.MasterChiefConsultation{}, false, errors.Errorf("create masterchief consultation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	if existing, err := q.GetMasterChiefConsultationByClientKey(ctx, c.ClientKey); err == nil {
		out, err := consultationWithTargets(ctx, q, existing)
		return out, false, err
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefConsultation{}, false, errors.Errorf("read masterchief consultation key: %w", err)
	}
	at := c.CreatedAt.UTC()
	if err := q.InsertMasterChiefConsultation(ctx, gen.InsertMasterChiefConsultationParams{
		ID: c.ID, ClientKey: c.ClientKey, QuestionMessageID: c.QuestionMessageID, Recorded: boolInt(c.Recorded), Epoch: c.Epoch,
		PayloadHash: c.PayloadHash, ExpiresAt: c.ExpiresAt.UTC(), CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		return domain.MasterChiefConsultation{}, false, errors.Errorf("insert masterchief consultation: %w", err)
	}
	for i, t := range c.Targets {
		if err := q.InsertMasterChiefConsultTarget(ctx, gen.InsertMasterChiefConsultTargetParams{
			ID: t.ID, ConsultationID: c.ID, Position: int64(i), ProjectID: string(t.ProjectID), ProjectName: t.ProjectName,
			SessionID: string(t.SessionID), Generation: t.Generation, Harness: string(t.Harness),
			ProviderConversationID: t.ProviderConversationID, AnchorTurnID: t.AnchorTurnID, Availability: string(t.Availability),
			AvailabilityReason: t.AvailabilityReason, State: string(t.State), Reason: t.Reason, ObservedAt: t.ObservedAt.UTC(),
			CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			return domain.MasterChiefConsultation{}, false, errors.Errorf("insert masterchief consultation target: %w", err)
		}
	}
	row, err := q.GetMasterChiefConsultation(ctx, c.ID)
	if err != nil {
		return domain.MasterChiefConsultation{}, false, errors.Errorf("read masterchief consultation: %w", err)
	}
	out, err := consultationWithTargets(ctx, q, row)
	if err != nil {
		return domain.MasterChiefConsultation{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return domain.MasterChiefConsultation{}, false, errors.Errorf("commit masterchief consultation: %w", err)
	}
	return out, true, nil
}

// MasterChiefConsultation reads one consultation with its targets; false when none.
func (s *Store) MasterChiefConsultation(ctx context.Context, id string) (domain.MasterChiefConsultation, bool, error) {
	row, err := s.qr.GetMasterChiefConsultation(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefConsultation{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefConsultation{}, false, errors.Errorf("read masterchief consultation: %w", err)
	}
	out, err := consultationWithTargets(ctx, s.qr, row)
	return out, err == nil, err
}

// MasterChiefConsultationByClientKey reads the consultation a client key prepared; false when none.
func (s *Store) MasterChiefConsultationByClientKey(ctx context.Context, clientKey string) (domain.MasterChiefConsultation, bool, error) {
	row, err := s.qr.GetMasterChiefConsultationByClientKey(ctx, clientKey)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefConsultation{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefConsultation{}, false, errors.Errorf("read masterchief consultation key: %w", err)
	}
	out, err := consultationWithTargets(ctx, s.qr, row)
	return out, err == nil, err
}

// MasterChiefConsultations lists the newest consultations first, with targets.
func (s *Store) MasterChiefConsultations(ctx context.Context, limit int) ([]domain.MasterChiefConsultation, error) {
	rows, err := s.qr.ListMasterChiefConsultations(ctx, int64(limit))
	if err != nil {
		return nil, errors.Errorf("list masterchief consultations: %w", err)
	}
	return s.consultationsWithTargets(ctx, rows)
}

// MasterChiefConsultationsInState lists the oldest consultations in one state first.
func (s *Store) MasterChiefConsultationsInState(ctx context.Context, state domain.MasterChiefConsultationState) ([]domain.MasterChiefConsultation, error) {
	rows, err := s.qr.ListMasterChiefConsultationsInState(ctx, string(state))
	if err != nil {
		return nil, errors.Errorf("list masterchief consultations: %w", err)
	}
	return s.consultationsWithTargets(ctx, rows)
}

// UnsummarizedMasterChiefConsultations lists ended consultations whose summary was never saved.
func (s *Store) UnsummarizedMasterChiefConsultations(ctx context.Context) ([]domain.MasterChiefConsultation, error) {
	rows, err := s.qr.ListUnsummarizedMasterChiefConsultations(ctx)
	if err != nil {
		return nil, errors.Errorf("list masterchief consultations: %w", err)
	}
	return s.consultationsWithTargets(ctx, rows)
}

// ConfirmMasterChiefConsultation opens a prepared consultation at the shown
// version and payload before it expires. recorded only narrows it: every
// waiting target becomes recorded and no project is contacted.
func (s *Store) ConfirmMasterChiefConsultation(ctx context.Context, id string, expectedVersion int64, payloadHash string, recorded bool, deadline, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return false, errors.Errorf("confirm masterchief consultation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	at = at.UTC()
	rows, err := q.ConfirmMasterChiefConsultation(ctx, gen.ConfirmMasterChiefConsultationParams{
		Recorded: boolInt(recorded), DeadlineAt: nullTime(deadline.UTC()), ConfirmedAt: nullTime(at), At: at,
		ID: id, ExpectedVersion: expectedVersion, PayloadHash: payloadHash, Now: at,
	})
	if err != nil {
		return false, errors.Errorf("confirm masterchief consultation: %w", err)
	}
	if rows != 1 {
		return false, nil
	}
	row, err := q.GetMasterChiefConsultation(ctx, id)
	if err != nil {
		return false, errors.Errorf("read masterchief consultation: %w", err)
	}
	if row.Recorded == 1 {
		if err := q.RecordOnlyMasterChiefConsultTargets(ctx, gen.RecordOnlyMasterChiefConsultTargetsParams{
			FinishedAt: nullTime(at), At: at, ConsultationID: id,
		}); err != nil {
			return false, errors.Errorf("record masterchief consultation targets: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, errors.Errorf("commit masterchief consultation: %w", err)
	}
	return true, nil
}

// ClosePreparedMasterChiefConsultation ends a consultation nobody confirmed; false when it was no longer prepared.
func (s *Store) ClosePreparedMasterChiefConsultation(ctx context.Context, id string, state domain.MasterChiefConsultationState, reason string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	rows, err := s.qw.ClosePreparedMasterChiefConsultation(ctx, gen.ClosePreparedMasterChiefConsultationParams{
		State: string(state), Reason: reason, ClosedAt: nullTime(at.UTC()), At: at.UTC(), ID: id,
	})
	if err != nil {
		return false, errors.Errorf("close masterchief consultation: %w", err)
	}
	return rows == 1, nil
}

// CancelMasterChiefConsultation ends an open consultation and, in the same
// write, every target not yet handed off; false when it was not open.
func (s *Store) CancelMasterChiefConsultation(ctx context.Context, id, reason string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return false, errors.Errorf("cancel masterchief consultation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	at = at.UTC()
	rows, err := q.EndOpenMasterChiefConsultation(ctx, gen.EndOpenMasterChiefConsultationParams{
		State: string(domain.ConsultationCancelled), Reason: reason, At: at, ID: id,
	})
	if err != nil {
		return false, errors.Errorf("cancel masterchief consultation: %w", err)
	}
	if rows != 1 {
		return false, nil
	}
	if err := q.CancelPendingMasterChiefConsultTargets(ctx, gen.CancelPendingMasterChiefConsultTargetsParams{
		Reason: reason, FinishedAt: nullTime(at), At: at, ConsultationID: id,
	}); err != nil {
		return false, errors.Errorf("cancel masterchief consultation targets: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, errors.Errorf("commit masterchief consultation cancel: %w", err)
	}
	return true, nil
}

// SummarizeMasterChiefConsultation records the one summary message and closes
// an open consultation; false when a summary was already recorded.
func (s *Store) SummarizeMasterChiefConsultation(ctx context.Context, id, messageID string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	rows, err := s.qw.SummarizeMasterChiefConsultation(ctx, gen.SummarizeMasterChiefConsultationParams{
		SummaryMessageID: messageID, ClosedAt: nullTime(at.UTC()), At: at.UTC(), ID: id,
	})
	if err != nil {
		return false, errors.Errorf("summarize masterchief consultation: %w", err)
	}
	return rows == 1, nil
}

// MasterChiefConsultTarget reads one target; false when none.
func (s *Store) MasterChiefConsultTarget(ctx context.Context, id string) (domain.MasterChiefConsultTarget, bool, error) {
	row, err := s.qr.GetMasterChiefConsultTarget(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefConsultTarget{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefConsultTarget{}, false, errors.Errorf("read masterchief consultation target: %w", err)
	}
	return consultTargetFromGen(row), true, nil
}

// MasterChiefConsultTargetsInState lists the oldest targets in one state first.
func (s *Store) MasterChiefConsultTargetsInState(ctx context.Context, state domain.MasterChiefTargetState) ([]domain.MasterChiefConsultTarget, error) {
	rows, err := s.qr.ListMasterChiefConsultTargetsInState(ctx, string(state))
	if err != nil {
		return nil, errors.Errorf("list masterchief consultation targets: %w", err)
	}
	out := make([]domain.MasterChiefConsultTarget, 0, len(rows))
	for _, r := range rows {
		out = append(out, consultTargetFromGen(r))
	}
	return out, nil
}

// HoldMasterChiefConsultTarget keeps a target waiting, with why; false when it had moved on.
func (s *Store) HoldMasterChiefConsultTarget(ctx context.Context, id, reason string, at time.Time) (bool, error) {
	return s.targetWrite(ctx, "hold", func(q *gen.Queries) (int64, error) {
		return q.HoldMasterChiefConsultTarget(ctx, gen.HoldMasterChiefConsultTargetParams{Reason: reason, At: at.UTC(), ID: id})
	})
}

// ClaimMasterChiefConsultTarget takes a waiting target's next attempt while its
// consultation is open; false when it was taken, ended or out of attempts.
func (s *Store) ClaimMasterChiefConsultTarget(ctx context.Context, id, anchorTurnID string, maxAttempts int, at time.Time) (bool, error) {
	return s.targetWrite(ctx, "claim", func(q *gen.Queries) (int64, error) {
		return q.ClaimMasterChiefConsultTarget(ctx, gen.ClaimMasterChiefConsultTargetParams{
			AnchorTurnID: anchorTurnID, ClaimedAt: nullTime(at.UTC()), At: at.UTC(), ID: id, MaxAttempts: int64(maxAttempts),
		})
	})
}

// ReleaseMasterChiefConsultTarget returns a claim that never reached a provider to waiting.
func (s *Store) ReleaseMasterChiefConsultTarget(ctx context.Context, id, reason string, at time.Time) (bool, error) {
	return s.targetWrite(ctx, "release", func(q *gen.Queries) (int64, error) {
		return q.ReleaseMasterChiefConsultTarget(ctx, gen.ReleaseMasterChiefConsultTargetParams{Reason: reason, At: at.UTC(), ID: id})
	})
}

// SubmitMasterChiefConsultTarget records the handoff to a provider while the
// consultation is still open; false when it was cancelled first.
func (s *Store) SubmitMasterChiefConsultTarget(ctx context.Context, id, reservationID string, at time.Time) (bool, error) {
	return s.targetWrite(ctx, "submit", func(q *gen.Queries) (int64, error) {
		return q.SubmitMasterChiefConsultTarget(ctx, gen.SubmitMasterChiefConsultTargetParams{
			ReservationID: reservationID, SubmittedAt: nullTime(at.UTC()), At: at.UTC(), ID: id,
		})
	})
}

// ReopenMasterChiefConsultTarget returns a handoff the adapter refused before
// copying anything to waiting.
func (s *Store) ReopenMasterChiefConsultTarget(ctx context.Context, id, reason string, at time.Time) (bool, error) {
	return s.targetWrite(ctx, "reopen", func(q *gen.Queries) (int64, error) {
		return q.ReopenMasterChiefConsultTarget(ctx, gen.ReopenMasterChiefConsultTargetParams{Reason: reason, At: at.UTC(), ID: id})
	})
}

// TimeOutMasterChiefConsultTarget marks a handed-off target past its deadline;
// its answer may still arrive once, marked late.
func (s *Store) TimeOutMasterChiefConsultTarget(ctx context.Context, id, reason string, at time.Time) (bool, error) {
	return s.targetWrite(ctx, "time out", func(q *gen.Queries) (int64, error) {
		return q.TimeOutMasterChiefConsultTarget(ctx, gen.TimeOutMasterChiefConsultTargetParams{Reason: reason, At: at.UTC(), ID: id})
	})
}

// AnswerMasterChiefConsultTarget binds the saved answer to its handed-off target once.
func (s *Store) AnswerMasterChiefConsultTarget(ctx context.Context, id, messageID string, at time.Time) (bool, error) {
	return s.targetWrite(ctx, "answer", func(q *gen.Queries) (int64, error) {
		return q.AnswerMasterChiefConsultTarget(ctx, gen.AnswerMasterChiefConsultTargetParams{
			AnswerMessageID: messageID, FinishedAt: nullTime(at.UTC()), At: at.UTC(), ID: id,
		})
	})
}

// EndMasterChiefConsultTarget ends a target that has not ended; false when it had.
func (s *Store) EndMasterChiefConsultTarget(ctx context.Context, id string, state domain.MasterChiefTargetState, reason string, at time.Time) (bool, error) {
	return s.targetWrite(ctx, "end", func(q *gen.Queries) (int64, error) {
		return q.EndMasterChiefConsultTarget(ctx, gen.EndMasterChiefConsultTargetParams{
			State: string(state), Reason: reason, FinishedAt: nullTime(at.UTC()), At: at.UTC(), ID: id,
		})
	})
}

// RecoverUnsentMasterChiefConsultTargets runs after a restart: a claim that
// never reached a provider waits for one more attempt, or ends unanswered when
// it has none left.
func (s *Store) RecoverUnsentMasterChiefConsultTargets(ctx context.Context, reason string, maxAttempts int, at time.Time) (retried, exhausted int64, err error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return 0, 0, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, errors.Errorf("recover masterchief consultation targets: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	at = at.UTC()
	exhausted, err = q.ExhaustUnsentMasterChiefConsultTargets(ctx, gen.ExhaustUnsentMasterChiefConsultTargetsParams{
		Reason: reason, FinishedAt: nullTime(at), At: at, MaxAttempts: int64(maxAttempts),
	})
	if err != nil {
		return 0, 0, errors.Errorf("end exhausted masterchief consultation targets: %w", err)
	}
	retried, err = q.RetryUnsentMasterChiefConsultTargets(ctx, gen.RetryUnsentMasterChiefConsultTargetsParams{Reason: reason, At: at})
	if err != nil {
		return 0, 0, errors.Errorf("retry unsent masterchief consultation targets: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, errors.Errorf("commit masterchief consultation recovery: %w", err)
	}
	return retried, exhausted, nil
}

func (s *Store) targetWrite(ctx context.Context, verb string, write func(*gen.Queries) (int64, error)) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	rows, err := write(s.qw)
	if err != nil {
		return false, errors.Errorf("%s masterchief consultation target: %w", verb, err)
	}
	return rows == 1, nil
}

func (s *Store) consultationsWithTargets(ctx context.Context, rows []gen.MasterchiefConsultation) ([]domain.MasterChiefConsultation, error) {
	out := make([]domain.MasterChiefConsultation, 0, len(rows))
	for _, r := range rows {
		c, err := consultationWithTargets(ctx, s.qr, r)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func consultationWithTargets(ctx context.Context, q *gen.Queries, r gen.MasterchiefConsultation) (domain.MasterChiefConsultation, error) {
	c := domain.MasterChiefConsultation{
		ID: r.ID, ClientKey: r.ClientKey, QuestionMessageID: r.QuestionMessageID, Recorded: r.Recorded == 1,
		State: domain.MasterChiefConsultationState(r.State), Reason: r.Reason, Epoch: r.Epoch, Version: r.Version,
		PayloadHash: r.PayloadHash, ExpiresAt: r.ExpiresAt, DeadlineAt: nullTimeToTimePtr(r.DeadlineAt),
		SummaryMessageID: r.SummaryMessageID, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		ConfirmedAt: nullTimeToTimePtr(r.ConfirmedAt), ClosedAt: nullTimeToTimePtr(r.ClosedAt),
	}
	targets, err := q.ListMasterChiefConsultTargets(ctx, r.ID)
	if err != nil {
		return domain.MasterChiefConsultation{}, errors.Errorf("list masterchief consultation targets: %w", err)
	}
	for _, t := range targets {
		c.Targets = append(c.Targets, consultTargetFromGen(t))
	}
	return c, nil
}

func consultTargetFromGen(r gen.MasterchiefConsultTarget) domain.MasterChiefConsultTarget {
	return domain.MasterChiefConsultTarget{
		ID: r.ID, ConsultationID: r.ConsultationID, Position: int(r.Position), ProjectID: domain.ProjectID(r.ProjectID),
		ProjectName: r.ProjectName, SessionID: domain.SessionID(r.SessionID), Generation: r.Generation,
		Harness: domain.AgentHarness(r.Harness), ProviderConversationID: r.ProviderConversationID, AnchorTurnID: r.AnchorTurnID,
		Availability: domain.OrchestratorAvailability(r.Availability), AvailabilityReason: r.AvailabilityReason,
		State: domain.MasterChiefTargetState(r.State), Reason: r.Reason, Attempt: int(r.Attempt), ReservationID: r.ReservationID,
		AnswerMessageID: r.AnswerMessageID, Late: r.Late == 1, ObservedAt: r.ObservedAt,
		ClaimedAt: nullTimeToTimePtr(r.ClaimedAt), SubmittedAt: nullTimeToTimePtr(r.SubmittedAt), FinishedAt: nullTimeToTimePtr(r.FinishedAt),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}
