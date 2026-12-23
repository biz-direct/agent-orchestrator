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

// GetSessionParking returns the session's parked fact, if it has one.
func (s *Store) GetSessionParking(ctx context.Context, id domain.SessionID) (domain.SessionParking, bool, error) {
	row, err := s.qr.GetSessionParking(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.SessionParking{}, false, nil
	}
	if err != nil {
		return domain.SessionParking{}, false, errors.Errorf("get session parking %s: %w", id, err)
	}
	return parkingFromRow(row), true, nil
}

// ListSessionParkings returns every stored parked fact by session.
func (s *Store) ListSessionParkings(ctx context.Context) (map[domain.SessionID]domain.SessionParking, error) {
	rows, err := s.qr.ListSessionParkings(ctx)
	if err != nil {
		return nil, errors.Errorf("list session parkings: %w", err)
	}
	out := make(map[domain.SessionID]domain.SessionParking, len(rows))
	for _, row := range rows {
		out[domain.SessionID(row.SessionID)] = parkingFromRow(row)
	}
	return out, nil
}

// ParkSession records that the session's launch was parked. It reports false
// when that launch is already parked.
func (s *Store) ParkSession(ctx context.Context, id domain.SessionID, parking domain.SessionParking) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	rows, err := s.qw.InsertSessionParking(ctx, gen.InsertSessionParkingParams{
		SessionID: string(id),
		ParkedAt:  parking.ParkedAt,
		Reason:    string(parking.Reason),
		Note:      parking.Note,
		Launch:    parking.Launch,
		WakeAt:    timePtrToNullTime(parking.WakeAt),
	})
	if err != nil {
		return false, errors.Errorf("park session %s: %w", id, err)
	}
	return rows > 0, nil
}

// SetSessionParkingWakeFailed marks a failed wake on the parked fact and
// moves it to the launch the session is on now, so it stays parked.
func (s *Store) SetSessionParkingWakeFailed(ctx context.Context, id domain.SessionID, at time.Time, reason, launch string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.qw.SetSessionParkingWakeFailed(ctx, gen.SetSessionParkingWakeFailedParams{
		FailedAt:  sql.NullTime{Time: at, Valid: true},
		WakeError: reason,
		Launch:    launch,
		SessionID: string(id),
	})
	if err != nil {
		return errors.Errorf("record failed wake of %s: %w", id, err)
	}
	return nil
}

// SetSessionParkingPendingMessages replaces the messages kept for the next wake.
func (s *Store) SetSessionParkingPendingMessages(ctx context.Context, id domain.SessionID, messages []string) error {
	if messages == nil {
		messages = []string{}
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return errors.Errorf("encode pending messages of %s: %w", id, err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.qw.SetSessionParkingPendingMessages(ctx, gen.SetSessionParkingPendingMessagesParams{
		PendingMessages: string(encoded),
		SessionID:       string(id),
	}); err != nil {
		return errors.Errorf("keep pending messages of %s: %w", id, err)
	}
	return nil
}

// SetSessionParkingWakeAt sets, or with a nil wakeAt clears, when a sweep
// wakes the parked session, and the note it delivers then.
func (s *Store) SetSessionParkingWakeAt(ctx context.Context, id domain.SessionID, wakeAt *time.Time, note string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.qw.SetSessionParkingWakeAt(ctx, gen.SetSessionParkingWakeAtParams{
		WakeAt:    timePtrToNullTime(wakeAt),
		Note:      note,
		SessionID: string(id),
	}); err != nil {
		return errors.Errorf("set wake time of %s: %w", id, err)
	}
	return nil
}

// SetSessionParkingLaunch moves the parked fact to the launch a wake started.
func (s *Store) SetSessionParkingLaunch(ctx context.Context, id domain.SessionID, launch string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.qw.SetSessionParkingLaunch(ctx, gen.SetSessionParkingLaunchParams{Launch: launch, SessionID: string(id)}); err != nil {
		return errors.Errorf("move parking of %s to launch %s: %w", id, launch, err)
	}
	return nil
}

// ClearSessionParking removes the session's parked fact.
func (s *Store) ClearSessionParking(ctx context.Context, id domain.SessionID) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.qw.DeleteSessionParking(ctx, string(id)); err != nil {
		return errors.Errorf("clear parking of %s: %w", id, err)
	}
	return nil
}

func parkingFromRow(row gen.SessionParking) domain.SessionParking {
	var pending []string
	_ = json.Unmarshal([]byte(row.PendingMessages), &pending)
	return domain.SessionParking{
		ParkedAt:        row.ParkedAt,
		Reason:          domain.ParkReason(row.Reason),
		Note:            row.Note,
		Launch:          row.Launch,
		WakeFailedAt:    nullTimeToTimePtr(row.WakeFailedAt),
		WakeError:       row.WakeError,
		WakeAt:          nullTimeToTimePtr(row.WakeAt),
		PendingMessages: pending,
	}
}

// MarkSessionDelegated records that another AO daemon started the session
// through the LAN listener.
// A nil accountHandoff keeps the setting already recorded.
func (s *Store) MarkSessionDelegated(ctx context.Context, id domain.SessionID, idleMinutes int, controllerAccount string, accountHandoff *bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.MarkSessionDelegated(ctx, gen.MarkSessionDelegatedParams{
		SessionID: string(id), AutoParkIdleMinutes: int64(idleMinutes), ControllerAccount: controllerAccount,
		AccountHandoff: handoffColumn(accountHandoff),
	}); err != nil {
		return errors.Errorf("mark session %s delegated: %w", id, err)
	}
	return nil
}

// DelegatedAccountHandoff reads the usage-limit handoff setting the placing
// controller sent for the session; set is false when it sent none or the
// session was not placed by a controller.
func (s *Store) DelegatedAccountHandoff(ctx context.Context, id domain.SessionID) (on, set bool, err error) {
	value, err := s.qr.DelegatedAccountHandoff(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, errors.Errorf("read the handoff setting of session %s: %w", id, err)
	}
	return value.Int64 == 1, value.Valid, nil
}

// AnyLiveDelegatedAccountHandoff reports whether a live session's placing
// controller turned the usage-limit handoff on.
func (s *Store) AnyLiveDelegatedAccountHandoff(ctx context.Context) (bool, error) {
	on, err := s.qr.AnyLiveDelegatedAccountHandoff(ctx)
	if err != nil {
		return false, errors.Errorf("read delegated handoff settings: %w", err)
	}
	return on, nil
}

// SetControllerAccountHandoff stores a placing controller's handoff setting
// on every live session it placed, also those placed before it sent one, and
// returns how many it changed.
func (s *Store) SetControllerAccountHandoff(ctx context.Context, controllerAccount string, on bool) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.SetControllerAccountHandoff(ctx, gen.SetControllerAccountHandoffParams{
		AccountHandoff: handoffColumn(&on), ControllerAccount: controllerAccount,
	})
	if err != nil {
		return 0, errors.Errorf("store the handoff setting of controller %s: %w", controllerAccount, err)
	}
	return n, nil
}

func handoffColumn(on *bool) sql.NullInt64 {
	if on == nil {
		return sql.NullInt64{}
	}
	if *on {
		return sql.NullInt64{Int64: 1, Valid: true}
	}
	return sql.NullInt64{Valid: true}
}

// DelegatingController reads which paired controller placed the session.
func (s *Store) DelegatingController(ctx context.Context, id domain.SessionID) (string, bool, error) {
	owner, err := s.qr.DelegatingController(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, errors.Errorf("read the controller of session %s: %w", id, err)
	}
	return owner, true, nil
}

// ListDelegatedSessions lists the sessions another AO daemon started and their idle periods.
func (s *Store) ListDelegatedSessions(ctx context.Context) (map[domain.SessionID]time.Duration, error) {
	rows, err := s.qr.ListDelegatedSessions(ctx)
	if err != nil {
		return nil, errors.Errorf("list delegated sessions: %w", err)
	}
	out := make(map[domain.SessionID]time.Duration, len(rows))
	for _, row := range rows {
		out[domain.SessionID(row.SessionID)] = time.Duration(row.AutoParkIdleMinutes) * time.Minute
	}
	return out, nil
}

// IsSessionDelegated reports whether another AO daemon started the session,
// that is whether it is a remote worker on this worker host.
func (s *Store) IsSessionDelegated(ctx context.Context, id domain.SessionID) (bool, error) {
	delegated, err := s.qr.IsSessionDelegated(ctx, string(id))
	if err != nil {
		return false, errors.Errorf("read whether session %s is delegated: %w", id, err)
	}
	return delegated, nil
}

// ListTerminatedDelegatedSessions lists the terminated sessions another AO
// daemon started, each with when it was terminated.
func (s *Store) ListTerminatedDelegatedSessions(ctx context.Context) ([]domain.ArchivedSession, error) {
	rows, err := s.qr.ListTerminatedDelegatedSessions(ctx)
	if err != nil {
		return nil, errors.Errorf("list terminated delegated sessions: %w", err)
	}
	out := make([]domain.ArchivedSession, 0, len(rows))
	for _, row := range rows {
		terminatedAt := row.UpdatedAt
		if row.TerminatedAt.Valid {
			terminatedAt = row.TerminatedAt.Time
		}
		out = append(out, domain.ArchivedSession{ID: row.ID, ArchivedAt: terminatedAt})
	}
	return out, nil
}
