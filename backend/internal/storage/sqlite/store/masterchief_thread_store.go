package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// AppendMasterChiefMessage stores msg at the thread's next sequence. When its
// author already used msg.ClientKey in the thread, it stores nothing and returns
// that message with false.
func (s *Store) AppendMasterChiefMessage(ctx context.Context, msg domain.MasterChiefMessage) (domain.MasterChiefMessage, bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return domain.MasterChiefMessage{}, false, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.MasterChiefMessage{}, false, errors.Errorf("append masterchief message: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	existing, err := q.GetMasterChiefMessageByClientKey(ctx, gen.GetMasterChiefMessageByClientKeyParams{
		ThreadID: msg.ThreadID, AuthorKind: string(msg.AuthorKind), AuthorID: msg.AuthorID, ClientKey: msg.ClientKey,
	})
	if err == nil {
		return masterChiefMessageFromGen(existing), false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefMessage{}, false, errors.Errorf("read masterchief message key: %w", err)
	}
	head, err := q.MaxMasterChiefMessageSequence(ctx, msg.ThreadID)
	if err != nil {
		return domain.MasterChiefMessage{}, false, errors.Errorf("read masterchief thread head: %w", err)
	}
	msg.Sequence = head + 1
	msg.CreatedAt = msg.CreatedAt.UTC()
	if err := q.InsertMasterChiefMessage(ctx, gen.InsertMasterChiefMessageParams{
		ID: msg.ID, ThreadID: msg.ThreadID, Sequence: msg.Sequence, AuthorKind: string(msg.AuthorKind), AuthorID: msg.AuthorID,
		AuthorLabel: msg.AuthorLabel, ClientKey: msg.ClientKey, ReplyToID: nullString(msg.ReplyToID), Channel: msg.Channel,
		Text: msg.Text, ClaimsJson: nullString(msg.ClaimsJSON), ProvenanceJson: nullString(msg.ProvenanceJSON), CreatedAt: msg.CreatedAt,
	}); err != nil {
		return domain.MasterChiefMessage{}, false, errors.Errorf("insert masterchief message: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.MasterChiefMessage{}, false, errors.Errorf("commit masterchief message: %w", err)
	}
	return msg, true, nil
}

// MasterChiefMessageByClientKey reads the message one author saved under a client key; false when none.
func (s *Store) MasterChiefMessageByClientKey(ctx context.Context, threadID string, kind domain.MasterChiefAuthorKind, authorID, clientKey string) (domain.MasterChiefMessage, bool, error) {
	row, err := s.qr.GetMasterChiefMessageByClientKey(ctx, gen.GetMasterChiefMessageByClientKeyParams{
		ThreadID: threadID, AuthorKind: string(kind), AuthorID: authorID, ClientKey: clientKey,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefMessage{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefMessage{}, false, errors.Errorf("read masterchief message key: %w", err)
	}
	return masterChiefMessageFromGen(row), true, nil
}

// MasterChiefMessage reads one message; false when none.
func (s *Store) MasterChiefMessage(ctx context.Context, id string) (domain.MasterChiefMessage, bool, error) {
	row, err := s.qr.GetMasterChiefMessage(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefMessage{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefMessage{}, false, errors.Errorf("read masterchief message %s: %w", id, err)
	}
	return masterChiefMessageFromGen(row), true, nil
}

// MasterChiefThreadHead is the thread's newest sequence, 0 when it is empty.
func (s *Store) MasterChiefThreadHead(ctx context.Context, threadID string) (int64, error) {
	head, err := s.qr.MaxMasterChiefMessageSequence(ctx, threadID)
	if err != nil {
		return 0, errors.Errorf("read masterchief thread head: %w", err)
	}
	return head, nil
}

// MasterChiefMessagesAfter lists messages after a sequence, oldest first.
func (s *Store) MasterChiefMessagesAfter(ctx context.Context, threadID string, after int64, limit int) ([]domain.MasterChiefMessage, error) {
	rows, err := s.qr.ListMasterChiefMessagesAfter(ctx, gen.ListMasterChiefMessagesAfterParams{ThreadID: threadID, AfterSequence: after, RowLimit: int64(limit)})
	if err != nil {
		return nil, errors.Errorf("list masterchief messages: %w", err)
	}
	out := make([]domain.MasterChiefMessage, len(rows))
	for i, r := range rows {
		out[i] = masterChiefMessageFromGen(r)
	}
	return out, nil
}

// MasterChiefMessagesBefore lists messages before a sequence, newest first.
func (s *Store) MasterChiefMessagesBefore(ctx context.Context, threadID string, before int64, limit int) ([]domain.MasterChiefMessage, error) {
	rows, err := s.qr.ListMasterChiefMessagesBefore(ctx, gen.ListMasterChiefMessagesBeforeParams{ThreadID: threadID, BeforeSequence: before, RowLimit: int64(limit)})
	if err != nil {
		return nil, errors.Errorf("list masterchief messages: %w", err)
	}
	out := make([]domain.MasterChiefMessage, len(rows))
	for i, r := range rows {
		out[i] = masterChiefMessageFromGen(r)
	}
	return out, nil
}

func masterChiefMessageFromGen(r gen.MasterchiefMessage) domain.MasterChiefMessage {
	return domain.MasterChiefMessage{
		ID: r.ID, ThreadID: r.ThreadID, Sequence: r.Sequence, AuthorKind: domain.MasterChiefAuthorKind(r.AuthorKind),
		AuthorID: r.AuthorID, AuthorLabel: r.AuthorLabel, ClientKey: r.ClientKey, ReplyToID: r.ReplyToID.String,
		Channel: r.Channel, Text: r.Text, ClaimsJSON: r.ClaimsJson.String, ProvenanceJSON: r.ProvenanceJson.String, CreatedAt: r.CreatedAt,
	}
}

// MasterChiefCapacity reads the stored limits; false when none were saved.
func (s *Store) MasterChiefCapacity(ctx context.Context) (domain.MasterChiefCapacity, bool, error) {
	row, err := s.qr.GetMasterChiefCapacity(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefCapacity{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefCapacity{}, false, errors.Errorf("read masterchief capacity: %w", err)
	}
	return masterChiefCapacityFromGen(row), true, nil
}

// SetMasterChiefCapacity saves limits at expectedVersion (0 before the first
// save); false when the stored limits are at another version.
func (s *Store) SetMasterChiefCapacity(ctx context.Context, c domain.MasterChiefCapacity, expectedVersion int64, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	var n int64
	var err error
	if expectedVersion == 0 {
		n, err = s.qw.InsertMasterChiefCapacity(ctx, gen.InsertMasterChiefCapacityParams{
			MaxConcurrent: int64(c.MaxConcurrent), WindowUnits: int64(c.WindowUnits), WindowSeconds: int64(c.Window / time.Second),
			SpendCeilingCents: ptrInt64ToNull(c.SpendCeilingCents), UpdatedAt: at.UTC(),
		})
	} else {
		n, err = s.qw.UpdateMasterChiefCapacity(ctx, gen.UpdateMasterChiefCapacityParams{
			MaxConcurrent: int64(c.MaxConcurrent), WindowUnits: int64(c.WindowUnits), WindowSeconds: int64(c.Window / time.Second),
			SpendCeilingCents: ptrInt64ToNull(c.SpendCeilingCents), UpdatedAt: at.UTC(), ExpectedVersion: expectedVersion,
		})
	}
	if err != nil {
		return false, errors.Errorf("save masterchief capacity: %w", err)
	}
	return n == 1, nil
}

// AdmitMasterChiefReservation decides r against every cap in one transaction:
// a request key already admitted returns its reservation, a spend ceiling or a
// full cap holds, and otherwise r is stored held in the window that contains
// at. fallback is used when no limits were saved.
func (s *Store) AdmitMasterChiefReservation(ctx context.Context, r domain.MasterChiefReservation, fallback domain.MasterChiefCapacity, at time.Time) (domain.MasterChiefAdmission, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return domain.MasterChiefAdmission{}, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.MasterChiefAdmission{}, errors.Errorf("admit masterchief work: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	existing, err := q.GetMasterChiefReservationByKey(ctx, r.RequestKey)
	if err == nil {
		res := masterChiefReservationFromGen(existing)
		return domain.MasterChiefAdmission{Reservation: res, Admitted: res.State != domain.ReservationReleased, Deduplicated: true}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefAdmission{}, errors.Errorf("read masterchief reservation key: %w", err)
	}
	capacity := fallback
	if row, err := q.GetMasterChiefCapacity(ctx); err == nil {
		capacity = masterChiefCapacityFromGen(row)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefAdmission{}, errors.Errorf("read masterchief capacity: %w", err)
	}
	at = at.UTC()
	r.WindowStart = at.Truncate(capacity.Window)
	out := domain.MasterChiefAdmission{Capacity: capacity}
	active, err := q.CountMasterChiefActiveReservations(ctx)
	if err != nil {
		return domain.MasterChiefAdmission{}, errors.Errorf("count masterchief work: %w", err)
	}
	used, err := q.SumMasterChiefWindowUnits(ctx, r.WindowStart)
	if err != nil {
		return domain.MasterChiefAdmission{}, errors.Errorf("sum masterchief window: %w", err)
	}
	out.Active, out.WindowUsed = int(active), int(used)
	out.Reservation = r
	switch {
	case capacity.SpendCeilingCents != nil:
		out.Hold = domain.HoldNoEnforceableCost
	case out.Active >= capacity.MaxConcurrent:
		out.Hold = domain.HoldConcurrencyFull
	case out.WindowUsed+r.Units > capacity.WindowUnits:
		out.Hold = domain.HoldWindowExhausted
	}
	if out.Hold != domain.HoldNone {
		return out, nil
	}
	r.State, r.CreatedAt, r.UpdatedAt = domain.ReservationHeld, at, at
	if err := q.InsertMasterChiefReservation(ctx, gen.InsertMasterChiefReservationParams{
		ID: r.ID, RequestKey: r.RequestKey, Purpose: r.Purpose, Units: int64(r.Units), Epoch: r.Epoch,
		WindowStart: r.WindowStart, CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		return domain.MasterChiefAdmission{}, errors.Errorf("insert masterchief reservation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.MasterChiefAdmission{}, errors.Errorf("commit masterchief reservation: %w", err)
	}
	out.Reservation, out.Admitted = r, true
	out.Active++
	out.WindowUsed += r.Units
	return out, nil
}

// MasterChiefReservation reads one reservation; false when none.
func (s *Store) MasterChiefReservation(ctx context.Context, id string) (domain.MasterChiefReservation, bool, error) {
	row, err := s.qr.GetMasterChiefReservation(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefReservation{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefReservation{}, false, errors.Errorf("read masterchief reservation %s: %w", id, err)
	}
	return masterChiefReservationFromGen(row), true, nil
}

// StartMasterChiefReservation moves a held reservation to running while its
// epoch is still the active installation's; false otherwise.
func (s *Store) StartMasterChiefReservation(ctx context.Context, id string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	n, err := s.qw.StartMasterChiefReservation(ctx, gen.StartMasterChiefReservationParams{At: nullTime(at.UTC()), ID: id})
	if err != nil {
		return false, errors.Errorf("start masterchief reservation %s: %w", id, err)
	}
	return n == 1, nil
}

// SettleMasterChiefReservation records how a running or uncertain reservation
// ended. Nil token counts are unknown usage. False when it was already settled.
func (s *Store) SettleMasterChiefReservation(ctx context.Context, id string, input, output *int64, reason string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	known := int64(0)
	if input != nil && output != nil {
		known = 1
	}
	n, err := s.qw.SettleMasterChiefReservation(ctx, gen.SettleMasterChiefReservationParams{
		UsageKnown: known, InputTokens: ptrInt64ToNull(input), OutputTokens: ptrInt64ToNull(output), Reason: reason,
		At: nullTime(at.UTC()), ID: id,
	})
	if err != nil {
		return false, errors.Errorf("settle masterchief reservation %s: %w", id, err)
	}
	return n == 1, nil
}

// ReleaseMasterChiefReservation gives back a reservation that never started;
// false when it is no longer held.
func (s *Store) ReleaseMasterChiefReservation(ctx context.Context, id, reason string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	n, err := s.qw.ReleaseMasterChiefReservation(ctx, gen.ReleaseMasterChiefReservationParams{Reason: reason, At: nullTime(at.UTC()), ID: id})
	if err != nil {
		return false, errors.Errorf("release masterchief reservation %s: %w", id, err)
	}
	return n == 1, nil
}

// ReturnUnsentMasterChiefReservation releases running work that was refused
// before any provider call; false when it is no longer running.
func (s *Store) ReturnUnsentMasterChiefReservation(ctx context.Context, id, reason string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	n, err := s.qw.ReturnUnsentMasterChiefReservation(ctx, gen.ReturnUnsentMasterChiefReservationParams{Reason: reason, At: nullTime(at.UTC()), ID: id})
	if err != nil {
		return false, errors.Errorf("return masterchief reservation %s: %w", id, err)
	}
	return n == 1, nil
}

// RecoverMasterChiefReservations runs once at start, when no work of this
// process exists: held work never started, so it is released; running work may
// have reached a provider, so it becomes uncertain and keeps its units.
func (s *Store) RecoverMasterChiefReservations(ctx context.Context, at time.Time) (released, uncertain int64, err error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return 0, 0, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, errors.Errorf("recover masterchief work: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	at = at.UTC()
	if released, err = q.ReleaseHeldMasterChiefReservations(ctx, gen.ReleaseHeldMasterChiefReservationsParams{Reason: "restarted", At: nullTime(at)}); err != nil {
		return 0, 0, errors.Errorf("release held masterchief work: %w", err)
	}
	if uncertain, err = q.MarkRunningMasterChiefReservationsUncertain(ctx, gen.MarkRunningMasterChiefReservationsUncertainParams{Reason: "interrupted", At: at}); err != nil {
		return 0, 0, errors.Errorf("mark masterchief work uncertain: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, errors.Errorf("commit masterchief recovery: %w", err)
	}
	return released, uncertain, nil
}

// MasterChiefReservations lists open work and the given window's, newest first.
func (s *Store) MasterChiefReservations(ctx context.Context, windowStart time.Time, limit int) ([]domain.MasterChiefReservation, error) {
	rows, err := s.qr.ListMasterChiefReservations(ctx, gen.ListMasterChiefReservationsParams{WindowStart: windowStart.UTC(), RowLimit: int64(limit)})
	if err != nil {
		return nil, errors.Errorf("list masterchief reservations: %w", err)
	}
	out := make([]domain.MasterChiefReservation, len(rows))
	for i, r := range rows {
		out[i] = masterChiefReservationFromGen(r)
	}
	return out, nil
}

// MasterChiefWindowUsage counts the units already reserved in a window.
func (s *Store) MasterChiefWindowUsage(ctx context.Context, windowStart time.Time) (active, used int, err error) {
	n, err := s.qr.CountMasterChiefActiveReservations(ctx)
	if err != nil {
		return 0, 0, errors.Errorf("count masterchief work: %w", err)
	}
	units, err := s.qr.SumMasterChiefWindowUnits(ctx, windowStart.UTC())
	if err != nil {
		return 0, 0, errors.Errorf("sum masterchief window: %w", err)
	}
	return int(n), int(units), nil
}

func masterChiefCapacityFromGen(r gen.MasterchiefCapacity) domain.MasterChiefCapacity {
	return domain.MasterChiefCapacity{
		MaxConcurrent: int(r.MaxConcurrent), WindowUnits: int(r.WindowUnits), Window: time.Duration(r.WindowSeconds) * time.Second,
		SpendCeilingCents: nullInt64Ptr(r.SpendCeilingCents), Version: r.Version, UpdatedAt: &r.UpdatedAt,
	}
}

func masterChiefReservationFromGen(r gen.MasterchiefReservation) domain.MasterChiefReservation {
	return domain.MasterChiefReservation{
		ID: r.ID, RequestKey: r.RequestKey, Purpose: r.Purpose, Units: int(r.Units), State: domain.ReservationState(r.State),
		Epoch: r.Epoch, WindowStart: r.WindowStart, UsageKnown: r.UsageKnown == 1, Reason: r.Reason, CreatedAt: r.CreatedAt,
		StartedAt: nullTimeToTimePtr(r.StartedAt), FinishedAt: nullTimeToTimePtr(r.FinishedAt), UpdatedAt: r.UpdatedAt,
		InputTokens: nullInt64Ptr(r.InputTokens), OutputTokens: nullInt64Ptr(r.OutputTokens),
	}
}
