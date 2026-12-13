package sessionmanager

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
)

// PressureReader reads the host's memory-pressure level: procmem's normal,
// warn or critical.
type PressureReader func(context.Context) (string, error)

// PressureParkSettle is how long pressure parking waits after a park before
// it parks another worker, so the kernel's reading can catch up with the
// memory the last park freed.
var PressureParkSettle = 20 * time.Second

// spawnPressureSettle bounds how long a spawn under critical pressure waits,
// after each park, for pressure to fall before it parks another worker;
// spawnPressurePoll is how often it re-reads pressure meanwhile.
var (
	spawnPressureSettle = 3 * time.Second
	spawnPressurePoll   = 500 * time.Millisecond
)

// spawnPressureMaxParks caps the workers one spawn parks, so a spawn never
// waits for the whole fleet. The daemon's pressure sweep carries on after it.
const spawnPressureMaxParks = 3

// SpawnPressureWarning is the warning a spawn under critical memory pressure
// carries when no worker could be parked to make room.
const SpawnPressureWarning = "memory pressure is critical and no idle worker could be parked; the session was spawned anyway"

// SpawnPressureRelief is what a spawn under critical memory pressure did
// first: the workers it parked, or a warning when it could park none.
type SpawnPressureRelief struct {
	Parked  []domain.SessionID
	Warning string
}

// pressureParking is pressure parking's state. Pressure parking engages when
// pressure reads critical and disengages only when it reads normal: a reading
// of warn keeps whichever state it was in, so pressure hovering around one
// threshold cannot make it flap.
type pressureParking struct {
	mu         sync.Mutex
	read       PressureReader
	enabled    func(context.Context) bool
	sleep      func(context.Context, time.Duration) error
	engaged    bool
	lastParkAt time.Time
}

// SetPressureParking gives the manager its memory-pressure reader and the
// setting that switches pressure parking. Without a reader nothing is ever
// parked for pressure.
func (m *Manager) SetPressureParking(read PressureReader, enabled func(context.Context) bool) {
	m.pressure.mu.Lock()
	defer m.pressure.mu.Unlock()
	m.pressure.read, m.pressure.enabled = read, enabled
}

// pressureLevel reads the pressure level, or reports pressure parking as off.
func (m *Manager) pressureLevel(ctx context.Context) (string, bool, error) {
	p := &m.pressure
	if p.read == nil || (p.enabled != nil && !p.enabled(ctx)) {
		p.engaged = false
		return "", false, nil
	}
	if _, ok := m.parkingStore(); !ok {
		return "", false, nil
	}
	level, err := p.read(ctx)
	if err != nil {
		return "", false, errors.Errorf("read memory pressure: %w", err)
	}
	switch level {
	case procmem.PressureLevelCritical:
		p.engaged = true
	case procmem.PressureLevelNormal:
		p.engaged = false
	}
	return level, true, nil
}

// PressureParkWorkers is one step of pressure parking, run on the daemon's
// pressure tick. Once pressure reads critical it parks the longest-idle
// eligible worker, at most one per PressureParkSettle, until pressure reads
// normal again. It returns the worker it parked, if any.
func (m *Manager) PressureParkWorkers(ctx context.Context) (domain.SessionID, error) {
	p := &m.pressure
	p.mu.Lock()
	defer p.mu.Unlock()
	_, on, err := m.pressureLevel(ctx)
	if err != nil || !on || !p.engaged {
		return "", err
	}
	if now := m.clock(); !p.lastParkAt.IsZero() && now.Sub(p.lastParkAt) < PressureParkSettle {
		return "", nil
	}
	id, err := m.parkOneForPressure(ctx, false)
	if id != "" {
		p.lastParkAt = m.clock()
		m.logger.Info("parked a worker for memory pressure", "sessionID", id)
	}
	return id, err
}

// ParkDelegatedForPressure parks at most one eligible delegated worker per settle interval.
func (m *Manager) ParkDelegatedForPressure(ctx context.Context, pressured func(context.Context) (bool, error)) (domain.SessionID, error) {
	p := &m.pressure
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := m.parkingStore(); !ok {
		return "", nil
	}
	if !p.lastParkAt.IsZero() && m.clock().Sub(p.lastParkAt) < PressureParkSettle {
		return "", nil
	}
	over, err := pressured(ctx)
	if err != nil || !over {
		return "", err
	}
	id, err := m.parkOneForPressure(ctx, true)
	if id != "" {
		p.lastParkAt = m.clock()
		m.logger.Info("parked a delegated worker for server pressure", "sessionID", id)
	}
	return id, err
}

// RelievePressureForSpawn runs before a spawn on this machine. Under critical
// pressure it parks eligible workers longest-idle first, one at a time,
// re-reading pressure between parks, until pressure reads normal or it has
// parked spawnPressureMaxParks. Under any other reading it does nothing.
func (m *Manager) RelievePressureForSpawn(ctx context.Context) (SpawnPressureRelief, error) {
	p := &m.pressure
	p.mu.Lock()
	defer p.mu.Unlock()
	level, on, err := m.pressureLevel(ctx)
	if err != nil || !on || level != procmem.PressureLevelCritical {
		return SpawnPressureRelief{}, err
	}
	var relief SpawnPressureRelief
	var errs []error
	for len(relief.Parked) < spawnPressureMaxParks {
		id, err := m.parkOneForPressure(ctx, false)
		if err != nil {
			errs = append(errs, err)
		}
		if id == "" {
			break
		}
		p.lastParkAt = m.clock()
		relief.Parked = append(relief.Parked, id)
		m.logger.Info("parked a worker for memory pressure before a spawn", "sessionID", id)
		if m.awaitPressureRelief(ctx) {
			break
		}
	}
	if len(relief.Parked) == 0 {
		relief.Warning = SpawnPressureWarning
	}
	return relief, errors.Join(errs...)
}

// awaitPressureRelief re-reads pressure for up to spawnPressureSettle and
// reports whether it fell back to normal.
func (m *Manager) awaitPressureRelief(ctx context.Context) bool {
	sleep := m.pressure.sleep
	if sleep == nil {
		sleep = sleepContext
	}
	for waited := time.Duration(0); ; waited += spawnPressurePoll {
		level, on, err := m.pressureLevel(ctx)
		if err != nil || !on {
			return true
		}
		if level == procmem.PressureLevelNormal {
			return true
		}
		if waited >= spawnPressureSettle {
			return false
		}
		if sleep(ctx, spawnPressurePoll) != nil {
			return true
		}
	}
}

// parkOneForPressure parks the longest-idle worker that automatic parking
// would park, ignoring only its idle period. It tries the next worker when
// one refuses, and returns "" when none could be parked.
func (m *Manager) parkOneForPressure(ctx context.Context, delegatedOnly bool) (domain.SessionID, error) {
	recs, err := m.store.ListAllSessions(ctx)
	if err != nil {
		return "", errors.Errorf("list sessions to park: %w", err)
	}
	delegated, err := m.delegatedSessions(ctx)
	if err != nil {
		return "", errors.Errorf("list delegated sessions: %w", err)
	}
	now := m.clock()
	allowed := make(map[domain.ProjectID]bool)
	var candidates []domain.SessionRecord
	for _, rec := range recs {
		idle, placed := delegated[rec.ID]
		if placed != delegatedOnly || (placed && idle <= 0) || !m.autoParkCandidate(rec) || m.autoParks.waiting(rec.ID, now) || quietSince(rec).IsZero() {
			continue
		}
		ok, known := allowed[rec.ProjectID]
		if !known {
			// Any positive period: only a project that turns parking off says 0.
			ok = m.projectAutoParkIdle(ctx, rec.ProjectID, time.Minute) > 0
			allowed[rec.ProjectID] = ok
		}
		if ok {
			candidates = append(candidates, rec)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return quietSince(candidates[i]).Before(quietSince(candidates[j]))
	})
	var errs []error
	for _, rec := range candidates {
		_, err := m.park(ctx, rec.ID, domain.ParkReasonPressure, "", nil, m.autoParkCandidate)
		switch {
		case err == nil:
			return rec.ID, errors.Join(errs...)
		case errors.Is(err, errParkNotAdmitted):
		case autoParkRefusal(err):
			m.autoParks.note(rec.ID, m.clock())
		default:
			m.autoParks.note(rec.ID, m.clock())
			errs = append(errs, errors.Errorf("park %s for memory pressure: %w", rec.ID, err))
		}
	}
	return "", errors.Join(errs...)
}

// quietSince is when the session last did anything: its last activity, or
// its creation when it never reported any.
func quietSince(rec domain.SessionRecord) time.Time {
	if !rec.Activity.LastActivityAt.IsZero() {
		return rec.Activity.LastActivityAt
	}
	return rec.CreatedAt
}
