package sessionmanager

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
)

// fakePressure is a pressure reader a test steers. By default it reads
// critical until relieveAfter workers have been parked, then normal.
type fakePressure struct {
	st           *reportingStore
	level        string
	relieveAfter int
	reads        int
}

func (f *fakePressure) read(context.Context) (string, error) {
	f.reads++
	if f.level != "" {
		return f.level, nil
	}
	if len(f.st.parkings) >= f.relieveAfter {
		return procmem.PressureLevelNormal, nil
	}
	return procmem.PressureLevelCritical, nil
}

// newPressureParkManager has three idle terminal workers, each quiet for less
// than the idle period: mer-2 the longest, then mer-3, then mer-1.
func newPressureParkManager(t *testing.T) (*Manager, *reportingStore, *time.Time, *fakePressure) {
	t.Helper()
	m, st, now, _ := newAutoParkManager(t)
	rt := &fakeRuntime{aliveByHandle: map[string]bool{}, exitedLaunches: map[string]bool{}}
	m.runtime = idleWorkloadRuntime{rt}
	base := st.sessions["mer-1"]
	for id, quiet := range map[domain.SessionID]time.Duration{"mer-1": 2 * time.Minute, "mer-2": 6 * time.Minute, "mer-3": 4 * time.Minute} {
		rec := base
		rec.ID = id
		rec.Activity.LastActivityAt = now.Add(-quiet)
		rec.Metadata.WorkspacePath = t.TempDir()
		rec.Metadata.RuntimeHandleID = "tmux-" + string(id)
		rec.Metadata.RuntimeLaunchID = "launch-" + string(id)
		rt.aliveByHandle[rec.Metadata.RuntimeHandleID] = true
		rt.exitedLaunches[rec.Metadata.RuntimeLaunchID] = true
		st.sessions[id] = rec
	}
	pressure := &fakePressure{st: st, relieveAfter: 99}
	m.SetPressureParking(pressure.read, nil)
	m.pressure.sleep = func(context.Context, time.Duration) error {
		*now = now.Add(spawnPressurePoll)
		return nil
	}
	return m, st, now, pressure
}

// parkedForPressure lists, in the order given, the workers parked for pressure.
func parkedForPressure(st *reportingStore, ids ...domain.SessionID) []domain.SessionID {
	var out []domain.SessionID
	for _, id := range ids {
		if fact, ok := st.parkings[id]; ok && fact.Reason == domain.ParkReasonPressure {
			out = append(out, id)
		}
	}
	return out
}

func pressureTick(t *testing.T, m *Manager) domain.SessionID {
	t.Helper()
	id, err := m.PressureParkWorkers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPressureParkParksLongestIdleFirstOneAtATimeUntilNormal(t *testing.T) {
	m, st, now, pressure := newPressureParkManager(t)
	pressure.relieveAfter = 2

	if got := pressureTick(t, m); got != "mer-2" {
		t.Fatalf("first park = %q, want the longest-idle mer-2", got)
	}
	if fact := st.parkings["mer-2"]; fact.Reason != domain.ParkReasonPressure {
		t.Fatalf("reason = %q, want pressure", fact.Reason)
	}
	if got := pressureTick(t, m); got != "" {
		t.Fatalf("parked %q again before the settle period", got)
	}
	*now = now.Add(PressureParkSettle)
	if got := pressureTick(t, m); got != "mer-3" {
		t.Fatalf("second park = %q, want mer-3", got)
	}
	// Two parks brought pressure back to normal: parking stops.
	for range 3 {
		*now = now.Add(PressureParkSettle)
		if got := pressureTick(t, m); got != "" {
			t.Fatalf("parked %q after pressure read normal", got)
		}
	}
	if _, parked := st.parkings["mer-1"]; parked {
		t.Fatal("parked mer-1 after pressure read normal")
	}
}

func TestPressureParkAtWarnParksNothing(t *testing.T) {
	m, st, now, pressure := newPressureParkManager(t)
	pressure.level = procmem.PressureLevelWarn
	for range 3 {
		*now = now.Add(PressureParkSettle)
		if got := pressureTick(t, m); got != "" {
			t.Fatalf("parked %q under warn pressure", got)
		}
	}
	if len(st.parkings) != 0 {
		t.Fatalf("parkings = %v, want none", st.parkings)
	}
}

func TestPressureParkKeepsGoingThroughWarnUntilNormal(t *testing.T) {
	m, st, now, pressure := newPressureParkManager(t)
	pressure.level = procmem.PressureLevelCritical
	if got := pressureTick(t, m); got != "mer-2" {
		t.Fatalf("first park = %q, want mer-2", got)
	}
	// Falling to warn is not relief: the hysteresis keeps it engaged.
	pressure.level = procmem.PressureLevelWarn
	*now = now.Add(PressureParkSettle)
	if got := pressureTick(t, m); got != "mer-3" {
		t.Fatalf("park under warn after critical = %q, want mer-3", got)
	}
	pressure.level = procmem.PressureLevelNormal
	*now = now.Add(PressureParkSettle)
	if got := pressureTick(t, m); got != "" {
		t.Fatalf("parked %q at normal", got)
	}
	// Back to warn without critical: still disengaged.
	pressure.level = procmem.PressureLevelWarn
	*now = now.Add(PressureParkSettle)
	if got := pressureTick(t, m); got != "" {
		t.Fatalf("parked %q at warn after normal", got)
	}
	if got := parkedForPressure(st, "mer-1", "mer-2", "mer-3"); !slices.Equal(got, []domain.SessionID{"mer-2", "mer-3"}) {
		t.Fatalf("parked %v, want mer-2 and mer-3", got)
	}
}

func TestPressureParkSkipsWorkersAutomaticParkingLeavesRunning(t *testing.T) {
	// The daemon's switch is automatic parking and pressure parking together
	// (daemon.pressureParkingOn); either one off reads as off here.
	off := func(m *Manager, _ *reportingStore, _ *viewerGate) {
		m.pressure.enabled = func(context.Context) bool { return false }
	}
	cases := append(workersParkingLeavesRunning(),
		autoParkSkipCase{name: "automatic parking turned off", setup: off},
		autoParkSkipCase{name: "pressure parking turned off", setup: off},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, st, _, gate := newAutoParkManager(t)
			if tc.setup != nil {
				tc.setup(m, st, gate)
			}
			enabled := m.pressure.enabled
			m.SetPressureParking(func(context.Context) (string, error) { return procmem.PressureLevelCritical, nil }, enabled)
			if got := pressureTick(t, m); got != "" {
				t.Fatalf("parked %q", got)
			}
			relief, err := m.RelievePressureForSpawn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if fact, parked := st.parkings["mer-1"]; parked || len(relief.Parked) != 0 {
				t.Fatalf("parked %+v (relief %+v)", fact, relief)
			}
			if st.sessions["mer-1"].Activity.State == domain.ActivityExited {
				t.Fatal("stopped the agent")
			}
		})
	}
}

func TestPressureParkLeavesOnlyIneligibleWorkersRunning(t *testing.T) {
	m, st, now, pressure := newPressureParkManager(t)
	pressure.level = procmem.PressureLevelCritical
	rec := st.sessions["mer-2"]
	rec.IsPinned = true
	st.sessions["mer-2"] = rec
	if got := pressureTick(t, m); got != "mer-3" {
		t.Fatalf("park = %q, want mer-3 with the longest-idle mer-2 pinned", got)
	}
	*now = now.Add(PressureParkSettle)
	if got := pressureTick(t, m); got != "mer-1" {
		t.Fatalf("park = %q, want mer-1", got)
	}
	*now = now.Add(PressureParkSettle)
	if got := pressureTick(t, m); got != "" {
		t.Fatalf("parked %q with only a pinned worker left", got)
	}
}

func TestSpawnUnderCriticalPressureParksFirstUntilNormal(t *testing.T) {
	m, st, _, pressure := newPressureParkManager(t)
	pressure.relieveAfter = 2
	relief, err := m.RelievePressureForSpawn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []domain.SessionID{"mer-2", "mer-3"}; !slices.Equal(relief.Parked, want) || relief.Warning != "" {
		t.Fatalf("relief = %+v, want parked %v and no warning", relief, want)
	}
	if got := parkedForPressure(st, "mer-1", "mer-2", "mer-3"); len(got) != 2 {
		t.Fatalf("parked for pressure %v, want two", got)
	}
}

func TestSpawnUnderCriticalPressureParksAtMostTheCap(t *testing.T) {
	m, st, _, pressure := newPressureParkManager(t)
	for i := 4; i <= spawnPressureMaxParks+2; i++ {
		rec := st.sessions["mer-1"]
		rec.ID = domain.SessionID(fmt.Sprintf("mer-%d", i))
		st.sessions[rec.ID] = rec
	}
	pressure.level = procmem.PressureLevelCritical
	relief, err := m.RelievePressureForSpawn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(relief.Parked) != spawnPressureMaxParks || relief.Parked[0] != "mer-2" {
		t.Fatalf("relief = %+v, want %d parks starting with mer-2", relief, spawnPressureMaxParks)
	}
}

func TestSpawnUnderCriticalPressureWithNothingToParkWarns(t *testing.T) {
	m, st, _, pressure := newPressureParkManager(t)
	pressure.level = procmem.PressureLevelCritical
	for id, rec := range st.sessions {
		rec.Activity.State = domain.ActivityActive
		st.sessions[id] = rec
	}
	relief, err := m.RelievePressureForSpawn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(relief.Parked) != 0 || relief.Warning != SpawnPressureWarning {
		t.Fatalf("relief = %+v, want no parks and the pressure warning", relief)
	}
}

func TestSpawnBelowCriticalPressureParksNothing(t *testing.T) {
	for _, level := range []string{procmem.PressureLevelNormal, procmem.PressureLevelWarn} {
		t.Run(level, func(t *testing.T) {
			m, st, _, pressure := newPressureParkManager(t)
			pressure.level = level
			relief, err := m.RelievePressureForSpawn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(relief.Parked) != 0 || relief.Warning != "" || len(st.parkings) != 0 {
				t.Fatalf("relief = %+v, parkings %v, want nothing", relief, st.parkings)
			}
		})
	}
}

func TestPressureParkWithoutAReaderDoesNothing(t *testing.T) {
	m, st, _, _ := newPressureParkManager(t)
	m.SetPressureParking(nil, nil)
	if got := pressureTick(t, m); got != "" {
		t.Fatalf("parked %q without a pressure reader", got)
	}
	if relief, err := m.RelievePressureForSpawn(context.Background()); err != nil || len(relief.Parked) != 0 || relief.Warning != "" {
		t.Fatalf("relief = %+v, %v; want nothing", relief, err)
	}
	if len(st.parkings) != 0 {
		t.Fatalf("parkings = %v", st.parkings)
	}
}

func TestServerPressureParkingRechecksTargetAndParksOnlyIdleDelegatedWorkers(t *testing.T) {
	m, st, now, _ := newPressureParkManager(t)
	st.delegated = map[domain.SessionID]time.Duration{"mer-1": time.Hour, "mer-2": time.Hour, "mer-3": time.Hour}
	for id, state := range map[domain.SessionID]domain.ActivityState{
		"active": domain.ActivityActive, "waiting": domain.ActivityWaitingInput, "pinned": domain.ActivityIdle, "local": domain.ActivityIdle,
	} {
		rec := st.sessions["mer-2"]
		rec.ID, rec.Activity.State = id, state
		rec.Activity.LastActivityAt = now.Add(-time.Hour)
		rec.IsPinned = id == "pinned"
		st.sessions[id] = rec
		if id != "local" {
			st.delegated[id] = time.Hour
		}
	}
	policy := domain.DefaultWorkerHostAutoLimit()
	policy.LoadPerCore = 1.5
	resources := domain.WorkerHostResources{TotalBytes: 20 * domain.WorkerHostGB, Load5: 8, CPUCount: 4}
	pressure := func(context.Context) (bool, error) { return policy.MemoryPressureReason(resources) != "", nil }
	for _, step := range []struct {
		availableGB uint64
		parked      domain.SessionID
		advance     time.Duration
	}{
		{10, "", 0},
		{3, "mer-2", 0},
		{3, "", PressureParkSettle},
		{3, "mer-3", PressureParkSettle},
		{10, "", 0},
	} {
		resources.AvailableBytes = step.availableGB * domain.WorkerHostGB
		got, err := m.ParkDelegatedForPressure(t.Context(), pressure)
		if err != nil || got != step.parked {
			t.Fatalf("parked %q with %d GB available, %v; want %q", got, step.availableGB, err, step.parked)
		}
		*now = now.Add(step.advance)
	}
	if len(st.parkings) != 2 {
		t.Fatalf("unexpected parked workers: %+v", st.parkings)
	}
}
