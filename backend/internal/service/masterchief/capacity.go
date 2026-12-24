package masterchief

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// Conservative defaults and hard bounds of optional MasterChief work. The
// stored limits can only move inside the bounds.
const (
	DefaultMaxConcurrent = 3
	DefaultWindowUnits   = 20
	DefaultWindow        = time.Hour
	MaxConcurrentBound   = 3
	MaxWindowUnitsBound  = 100
	MinWindow            = 5 * time.Minute
	MaxWindow            = 24 * time.Hour
	maxListedWork        = 50
	maxRequestKey        = 200
)

// DefaultCapacity is the limits in force before the operator saves any.
func DefaultCapacity() domain.MasterChiefCapacity {
	return domain.MasterChiefCapacity{MaxConcurrent: DefaultMaxConcurrent, WindowUnits: DefaultWindowUnits, Window: DefaultWindow}
}

// HeldError is optional work that was not admitted, with when it may be tried
// again. ResumesAt is nil when no time can be promised.
type HeldError struct {
	Reason    domain.MasterChiefHoldReason
	ResumesAt *time.Time
}

func (e *HeldError) Error() string { return fmt.Sprintf("masterchief work held: %s", e.Reason) }

// AdmitRequest asks for units of optional work. RequestKey identifies the work:
// the same key is admitted, and reserves, only once.
type AdmitRequest struct {
	RequestKey string
	Purpose    string
	Units      int
}

// Admit reserves optional work in one transaction against every cap. Nothing
// is queued: held work is refused with its reason and must be asked for again.
func (s *Service) Admit(ctx context.Context, caller Caller, req AdmitRequest) (domain.MasterChiefReservation, bool, error) {
	if req.RequestKey == "" || len(req.RequestKey) > maxRequestKey || req.Purpose == "" || req.Units < 1 {
		return domain.MasterChiefReservation{}, false, apierr.Invalid("INVALID_ADMISSION", "work needs a request key, a purpose and at least one unit", nil)
	}
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionAdmit)
	if err != nil {
		return domain.MasterChiefReservation{}, false, err
	}
	now := s.d.Clock()
	result, err := s.d.Store.AdmitMasterChiefReservation(ctx, domain.MasterChiefReservation{
		ID: uuid.NewString(), RequestKey: req.RequestKey, Purpose: req.Purpose, Units: req.Units, Epoch: chief.Epoch,
	}, DefaultCapacity(), now)
	if err != nil {
		return domain.MasterChiefReservation{}, false, err
	}
	if !result.Admitted {
		if result.Deduplicated {
			return result.Reservation, true, &HeldError{Reason: domain.MasterChiefHoldReason(result.Reservation.Reason)}
		}
		return domain.MasterChiefReservation{}, false, &HeldError{Reason: result.Hold, ResumesAt: resumesAt(result.Hold, result.Reservation.WindowStart, result.Capacity)}
	}
	return result.Reservation, result.Deduplicated, nil
}

func resumesAt(hold domain.MasterChiefHoldReason, windowStart time.Time, c domain.MasterChiefCapacity) *time.Time {
	if hold != domain.HoldWindowExhausted {
		return nil
	}
	end := windowStart.Add(c.Window)
	return &end
}

// BeginWork moves admitted work to running at the last safe point before a
// provider call. A pause since admission fences it: it is released, never run.
func (s *Service) BeginWork(ctx context.Context, id string) error {
	now := s.d.Clock()
	started, err := s.d.Store.StartMasterChiefReservation(ctx, id, now)
	if err != nil {
		return err
	}
	if started {
		return nil
	}
	res, found, err := s.d.Store.MasterChiefReservation(ctx, id)
	if err != nil {
		return err
	}
	if !found || res.State != domain.ReservationHeld {
		return apierr.Conflict("MASTERCHIEF_WORK_NOT_HELD", "This work is not waiting to start", nil)
	}
	if _, err := s.d.Store.ReleaseMasterChiefReservation(ctx, id, string(domain.HoldPaused), now); err != nil {
		return err
	}
	return &HeldError{Reason: domain.HoldPaused}
}

// Usage is what a provider reported for finished work. A nil count is unknown.
type Usage struct {
	InputTokens  *int64
	OutputTokens *int64
}

// SettleWork records how running or uncertain work ended, once. Unknown usage
// stays unknown; it is never stored as zero.
func (s *Service) SettleWork(ctx context.Context, id string, usage Usage, reason string) error {
	settled, err := s.d.Store.SettleMasterChiefReservation(ctx, id, usage.InputTokens, usage.OutputTokens, reason, s.d.Clock())
	if err != nil {
		return err
	}
	if !settled {
		return apierr.Conflict("MASTERCHIEF_WORK_SETTLED", "This work was already settled or never started", nil)
	}
	return nil
}

// ReleaseWork gives back admitted work that never started.
func (s *Service) ReleaseWork(ctx context.Context, id, reason string) error {
	_, err := s.d.Store.ReleaseMasterChiefReservation(ctx, id, reason, s.d.Clock())
	return err
}

// ReturnWork gives back running work that was refused before any provider call.
func (s *Service) ReturnWork(ctx context.Context, id, reason string) error {
	_, err := s.d.Store.ReturnUnsentMasterChiefReservation(ctx, id, reason, s.d.Clock())
	return err
}

// RecoverWork runs once when the daemon starts, before any admission.
func (s *Service) RecoverWork(ctx context.Context) error {
	released, uncertain, err := s.d.Store.RecoverMasterChiefReservations(ctx, s.d.Clock())
	if err != nil {
		return err
	}
	interrupted, err := s.d.Store.InterruptMasterChiefRequests(ctx, ReasonRestarted, s.d.Clock())
	if err != nil {
		return err
	}
	handoffs, err := s.recoverIntents(ctx)
	if err != nil {
		return err
	}
	consultations, err := s.recoverConsultations(ctx)
	if err != nil {
		return err
	}
	if released+uncertain+interrupted+int64(handoffs+consultations) > 0 {
		s.d.Logger.Info("masterchief: recovered work after restart", "released", released, "uncertain", uncertain, "interrupted", interrupted,
			"handoffs", handoffs, "consultations", consultations)
	}
	return nil
}

// CapacityView is the limits, the current window and the work in it.
type CapacityView struct {
	Capacity    domain.MasterChiefCapacity
	Saved       bool
	WindowStart time.Time
	WindowEnd   time.Time
	Active      int
	WindowUsed  int
	// Hold is why new work would be held now, HoldNone when it would be admitted.
	Hold      domain.MasterChiefHoldReason
	ResumesAt *time.Time
	Work      []domain.MasterChiefReservation
}

// Capacity reads the limits and the work they bound. It stays readable while paused.
func (s *Service) Capacity(ctx context.Context, caller Caller) (CapacityView, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionCapacity)
	if err != nil {
		return CapacityView{}, err
	}
	capacity, saved, err := s.d.Store.MasterChiefCapacity(ctx)
	if err != nil {
		return CapacityView{}, err
	}
	if !saved {
		capacity = DefaultCapacity()
	}
	now := s.d.Clock().UTC()
	view := CapacityView{Capacity: capacity, Saved: saved, WindowStart: now.Truncate(capacity.Window)}
	view.WindowEnd = view.WindowStart.Add(capacity.Window)
	if view.Active, view.WindowUsed, err = s.d.Store.MasterChiefWindowUsage(ctx, view.WindowStart); err != nil {
		return CapacityView{}, err
	}
	if view.Work, err = s.d.Store.MasterChiefReservations(ctx, view.WindowStart, maxListedWork); err != nil {
		return CapacityView{}, err
	}
	switch {
	case !chief.Active:
		view.Hold = domain.HoldPaused
	case capacity.SpendCeilingCents != nil:
		view.Hold = domain.HoldNoEnforceableCost
	case view.Active >= capacity.MaxConcurrent:
		view.Hold = domain.HoldConcurrencyFull
	case view.WindowUsed >= capacity.WindowUnits:
		view.Hold = domain.HoldWindowExhausted
		view.ResumesAt = &view.WindowEnd
	}
	return view, nil
}

// SetCapacity saves new limits at expectedVersion (0 before the first save).
// It is a setting, so it stays available while paused.
func (s *Service) SetCapacity(ctx context.Context, caller Caller, c domain.MasterChiefCapacity, expectedVersion int64) (CapacityView, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionSetCapacity)
	if err != nil {
		return CapacityView{}, err
	}
	if c.MaxConcurrent < 1 || c.MaxConcurrent > MaxConcurrentBound || c.WindowUnits < 1 || c.WindowUnits > MaxWindowUnitsBound ||
		c.Window < MinWindow || c.Window > MaxWindow || c.Window%time.Minute != 0 || (c.SpendCeilingCents != nil && *c.SpendCeilingCents < 0) {
		return CapacityView{}, apierr.Invalid("INVALID_CAPACITY", fmt.Sprintf(
			"concurrency 1 to %d, units 1 to %d, a window of whole minutes from %s to %s, and a ceiling of zero or more",
			MaxConcurrentBound, MaxWindowUnitsBound, MinWindow, MaxWindow), nil)
	}
	ok, err := s.d.Store.SetMasterChiefCapacity(ctx, c, expectedVersion, s.d.Clock())
	if err != nil {
		return CapacityView{}, err
	}
	if !ok {
		current, _, err := s.d.Store.MasterChiefCapacity(ctx)
		if err != nil {
			return CapacityView{}, err
		}
		return CapacityView{}, versionConflict(current.Version)
	}
	s.record(ctx, caller, domain.MasterChiefActionSetCapacity, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return s.Capacity(ctx, caller)
}
