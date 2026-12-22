package session

import (
	"context"
	"log/slog"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// parkCommander keeps parking optional for focused service fakes.
type parkCommander interface {
	Park(ctx context.Context, id domain.SessionID, reason domain.ParkReason, note string) (domain.SessionRecord, error)
	ParkUntil(ctx context.Context, id domain.SessionID, reason domain.ParkReason, note string, wakeAt time.Time) (domain.SessionRecord, error)
	Wake(ctx context.Context, id domain.SessionID) (domain.SessionRecord, error)
	IsParked(ctx context.Context, id domain.SessionID) (bool, error)
}

// parkingReader is the optional store read behind the parked read model.
type parkingReader interface {
	GetSessionParking(ctx context.Context, id domain.SessionID) (domain.SessionParking, bool, error)
	ListSessionParkings(ctx context.Context) (map[domain.SessionID]domain.SessionParking, error)
}

// withParking sets rec.Parked when fact still applies to rec.
func withParking(rec domain.SessionRecord, fact domain.SessionParking, found bool) domain.SessionRecord {
	rec.Parked = nil
	if found && fact.AppliesTo(rec) {
		parked := fact
		rec.Parked = &parked
	}
	return rec
}

func (s *Service) sessionParking(ctx context.Context, rec domain.SessionRecord) (domain.SessionRecord, error) {
	reader, ok := s.store.(parkingReader)
	if !ok {
		return rec, nil
	}
	fact, found, err := reader.GetSessionParking(ctx, rec.ID)
	if err != nil {
		return rec, errors.Errorf("session parking %s: %w", rec.ID, err)
	}
	return withParking(rec, fact, found), nil
}

func (s *Service) listSessionParkings(ctx context.Context) (map[domain.SessionID]domain.SessionParking, error) {
	reader, ok := s.store.(parkingReader)
	if !ok {
		return nil, nil
	}
	parkings, err := reader.ListSessionParkings(ctx)
	if err != nil {
		return nil, errors.Errorf("list session parkings: %w", err)
	}
	return parkings, nil
}

func (s *Service) parker() (parkCommander, error) {
	manager, ok := s.manager.(parkCommander)
	if !ok {
		return nil, apierr.Conflict("PARKING_UNSUPPORTED", "This build cannot park sessions", nil)
	}
	return manager, nil
}

// Park stops a worker's agent on purpose and records it as parked. With a
// wake time, a sweep wakes it then and delivers note as its first message;
// a worker that is parked already gets the new wake time.
func (s *Service) Park(ctx context.Context, id domain.SessionID, note string, wakeAt *time.Time) (domain.Session, error) {
	manager, err := s.parker()
	if err != nil {
		return domain.Session{}, err
	}
	var rec domain.SessionRecord
	if wakeAt != nil {
		rec, err = manager.ParkUntil(ctx, id, domain.ParkReasonManual, note, *wakeAt)
	} else {
		rec, err = manager.Park(ctx, id, domain.ParkReasonManual, note)
	}
	if err != nil {
		return domain.Session{}, toAPIError(err)
	}
	return s.toSession(ctx, rec)
}

// Wake resumes a parked worker on its exact conversation.
func (s *Service) Wake(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	manager, err := s.parker()
	if err != nil {
		return domain.Session{}, err
	}
	rec, err := manager.Wake(ctx, id)
	if err != nil {
		return domain.Session{}, toAPIError(err)
	}
	return s.toSession(ctx, rec)
}

// resumeParked wakes a parked session asked to resume, so a parked worker
// only ever comes back on its exact conversation.
func (s *Service) resumeParked(ctx context.Context, id domain.SessionID) (ResumeAgentOutcome, bool, error) {
	manager, ok := s.manager.(parkCommander)
	if !ok {
		return ResumeAgentOutcome{}, false, nil
	}
	parked, err := manager.IsParked(ctx, id)
	if err != nil {
		return ResumeAgentOutcome{}, true, toAPIError(err)
	}
	if !parked {
		return ResumeAgentOutcome{}, false, nil
	}
	session, err := s.Wake(ctx, id)
	if err != nil {
		return ResumeAgentOutcome{}, true, err
	}
	return ResumeAgentOutcome{Session: session, Mode: RestoreModeViewNative}, true, nil
}

func parkWaitText(reason domain.SessionWaitReason) string {
	switch reason {
	case domain.SessionWaitStarting:
		return "it is still starting"
	case domain.SessionWaitWorking:
		return "it is taking a turn"
	case domain.SessionWaitApproval:
		return "it is waiting for approval or input"
	case domain.SessionWaitCommand:
		return "its terminal is running a command"
	case domain.SessionWaitResume:
		return "its conversation cannot be resumed natively"
	default:
		return string(reason)
	}
}

// pressureReliever is the manager's parking before a spawn under pressure.
type pressureReliever interface {
	RelievePressureForSpawn(ctx context.Context) (sessionmanager.SpawnPressureRelief, error)
}

// RelievePressureForSpawn runs before a spawn on this machine: under critical
// memory pressure it parks eligible idle workers, longest-idle first, and
// returns them, or a warning when none could be parked. A failure to park is
// logged, never returned: the spawn goes ahead either way.
func (s *Service) RelievePressureForSpawn(ctx context.Context) ([]domain.SessionID, string) {
	reliever, ok := s.manager.(pressureReliever)
	if !ok {
		return nil, ""
	}
	relief, err := reliever.RelievePressureForSpawn(ctx)
	if err != nil {
		slog.Default().Warn("spawn: parking for memory pressure failed", "err", err)
	}
	return relief.Parked, relief.Warning
}

// limitWaitReader is the optional store read behind the usage-limit read model.
type limitWaitReader interface {
	GetLimitWait(ctx context.Context, id domain.SessionID) (domain.LimitWait, bool, error)
	ListLimitWaits(ctx context.Context) ([]domain.LimitWait, error)
}

// sessionUsageLimit is what rec shows of its usage-limit wait. Best effort:
// a failed read shows none.
func (s *Service) sessionUsageLimit(ctx context.Context, rec domain.SessionRecord) *domain.SessionUsageLimit {
	reader, ok := s.store.(limitWaitReader)
	if !ok {
		return nil
	}
	w, found, err := reader.GetLimitWait(ctx, rec.ID)
	if err != nil || !found {
		return nil
	}
	return w.View(rec)
}

// listUsageLimits returns every session's usage-limit wait. Best effort.
func (s *Service) listUsageLimits(ctx context.Context) map[domain.SessionID]domain.LimitWait {
	reader, ok := s.store.(limitWaitReader)
	if !ok {
		return nil
	}
	waits, err := reader.ListLimitWaits(ctx)
	if err != nil {
		slog.Default().Warn("list usage-limit waits", "err", err)
		return nil
	}
	out := make(map[domain.SessionID]domain.LimitWait, len(waits))
	for _, w := range waits {
		out[w.SessionID] = w
	}
	return out
}
