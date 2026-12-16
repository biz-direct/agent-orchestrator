package workerhost

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// roomy is a worker limit that the fixtures' spawns never reach.
func roomy() *int { return intPtr(10) }

func pairWithLimit(t *testing.T, svc *Service, url string, limit int) {
	t.Helper()
	if _, err := svc.Pair(context.Background(), PairInput{Name: "vm", URL: url, Password: testPassword, WorkerLimit: intPtr(limit)}); err != nil {
		t.Fatal(err)
	}
}

func fullDetails(t *testing.T, err error) (*apierr.Error, []SlotHolder) {
	t.Helper()
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != "WORKER_HOST_FULL" || api.Kind != apierr.KindConflict {
		t.Fatalf("want a WORKER_HOST_FULL conflict, got %v", err)
	}
	holders, _ := api.Details["workers"].([]SlotHolder)
	return api, holders
}

// The fake host starts with two live workers someone else started, so with
// the default limit of three a single worker of this daemon fills it. The
// refusal names every holder with its age, idle time and PR, and nothing is
// started for the refused spawn.
func TestSpawnIsRefusedWhenEveryLiveWorkerFillsTheLimit(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	host.set(func(h *fakeHost) {
		other := h.session("other-1")
		other["displayName"] = "Fix login"
		other["createdAt"] = now.Add(-2*time.Hour - 10*time.Minute)
		other["activity"] = map[string]any{"state": "idle", "lastActivityAt": now.Add(-45 * time.Minute)}
		other["prs"] = []any{map[string]any{"url": "https://github.com/acme/app/pull/7"}}
		h.session("other-2")["createdAt"] = now.Add(-3 * 24 * time.Hour)
		h.session("other-2")["activity"] = map[string]any{"state": "active", "lastActivityAt": now.Add(-time.Hour)}
	})

	first, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", DisplayName: "task"})
	if err != nil {
		t.Fatalf("the third slot is free: %v", err)
	}
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", DisplayName: "more"})
	api, holders := fullDetails(t, err)
	if api.Details["host"] != "vm" || api.Details["workerLimit"] != 3 || api.Details["liveWorkers"] != 3 || len(holders) != 3 {
		t.Fatalf("details = %+v", api.Details)
	}
	byID := map[string]SlotHolder{}
	for _, holder := range holders {
		byID[holder.ID] = holder
	}
	login := byID["other-1"]
	if login.Name != "Fix login" || !login.HasPR || login.AgeSeconds < 130*60 || login.AgeSeconds > 131*60 ||
		login.IdleSeconds < 45*60 || login.IdleSeconds > 46*60 {
		t.Fatalf("other-1 = %+v", login)
	}
	if busy := byID["other-2"]; busy.IdleSeconds != 0 || busy.HasPR || busy.AgeSeconds < 3*24*3600 {
		t.Fatalf("a working holder is not idle: %+v", busy)
	}
	if _, ok := byID[first.ID]; !ok {
		t.Fatalf("this daemon's own worker holds a slot too: %+v", holders)
	}
	for _, want := range []string{"Server vm is full", "3 of 3", `other-1 "Fix login" (alive 2h10m, idle 45m, has a PR)`, "other-2 (alive 3d0h, idle under 1m, no PR)", first.ID} {
		if !strings.Contains(api.Message, want) {
			t.Fatalf("message %q lacks %q", api.Message, want)
		}
	}
	host.mu.Lock()
	spawned := len(host.spawned)
	host.mu.Unlock()
	if spawned != 1 {
		t.Fatalf("the refused spawn must not reach the host: %d spawns", spawned)
	}
	workers, err := svc.registry.ListRemoteWorkers(ctx)
	if err != nil || len(workers) != 1 {
		t.Fatalf("the refused spawn must not be recorded: %+v, %v", workers, err)
	}

	// A worker that ends frees its slot.
	if err := svc.KillRemoteSession(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("a freed slot takes a new worker: %v", err)
	}
	// Restoring the killed worker needs a slot of its own, and there is none.
	if _, _, err := svc.RestoreRemoteSession(ctx, first.ID, RestoreInput{}); err == nil {
		t.Fatal("a restore on a full host must be refused")
	} else {
		fullDetails(t, err)
	}
}

// Two spawns racing for the last slot start exactly one worker.
func TestSpawnsRacingForTheLastSlotStartOneWorker(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	pairWithLimit(t, svc, url, 3)
	// Slow host answers keep both spawns in flight together.
	host.set(func(h *fakeHost) { h.delay = 150 * time.Millisecond })

	const racers = 4
	var wg sync.WaitGroup
	errs := make([]error, racers)
	start := make(chan struct{})
	for i := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
		}()
	}
	close(start)
	wg.Wait()
	started := 0
	for _, err := range errs {
		if err == nil {
			started++
			continue
		}
		fullDetails(t, err)
	}
	host.mu.Lock()
	spawned := len(host.spawned)
	host.mu.Unlock()
	if started != 1 || spawned != 1 {
		t.Fatalf("want exactly one worker for the last slot: %d started, %d reached the host (%v)", started, spawned, errs)
	}
}

// Lowering the limit below the live count stops nothing: it only refuses new
// spawns until enough workers end.
func TestLoweringTheLimitAffectsNewSpawnsOnly(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	pairWithLimit(t, svc, url, 5)
	var ids []string
	for range 3 {
		rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, rs.ID)
	}
	if _, err := svc.UpdateSettings(ctx, "vm", SettingsChange{WorkerLimit: intPtr(2)}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if api, _ := fullDetails(t, err); api.Details["workerLimit"] != 2 || api.Details["liveWorkers"] != 5 {
		t.Fatalf("details = %+v", api.Details)
	}
	host.mu.Lock()
	actions := append([]string(nil), host.actions...)
	host.mu.Unlock()
	if len(actions) != 0 {
		t.Fatalf("lowering the limit must not touch running workers: %v", actions)
	}
	for _, id := range ids {
		if rs, err := svc.GetRemoteSession(ctx, id); err != nil || factsOf(rs.Session).IsTerminated {
			t.Fatalf("%s must keep running: %+v, %v", id, rs, err)
		}
	}
}

// Restoring a worker the host already runs needs no new slot.
func TestRestoringALiveWorkerNeedsNoSlot(t *testing.T) {
	ctx := context.Background()
	svc, _, _, url, _ := newTestService(t, "https://github.com/acme/app")
	pairWithLimit(t, svc, url, 3)
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.RestoreRemoteSession(ctx, rs.ID, RestoreInput{}); err != nil {
		t.Fatalf("a live worker already holds its slot: %v", err)
	}
}

func TestShortDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second:              "under 1m",
		7 * time.Minute:               "7m",
		2*time.Hour + 5*time.Minute:   "2h05m",
		27*time.Hour + 59*time.Minute: "1d3h",
		3 * 24 * time.Hour:            "3d0h",
	} {
		if got := shortDuration(d); got != want {
			t.Errorf("shortDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

// A real host lists a worker as soon as its spawn request arrives and answers
// only once Setup has run. A spawn still in flight is counted once, so N
// parallel spawns fill a limit with room for N, and one more is refused.
func TestParallelSpawnsListedBeforeTheyReturnFillTheLimitExactly(t *testing.T) {
	for _, tc := range []struct {
		racers, want int
	}{{racers: 3, want: 3}, {racers: 4, want: 3}} {
		ctx := context.Background()
		svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
		// Two foreign workers plus room for three.
		pairWithLimit(t, svc, url, 5)
		// Clone the project first, then free the slot it took.
		warm, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.KillRemoteSession(ctx, warm.ID); err != nil {
			t.Fatal(err)
		}
		host.set(func(h *fakeHost) { h.listOnArrival, h.delay = true, 200*time.Millisecond })

		var wg sync.WaitGroup
		errs := make([]error, tc.racers)
		start := make(chan struct{})
		for i := range tc.racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
			}()
		}
		close(start)
		wg.Wait()
		started := 0
		for _, err := range errs {
			if err == nil {
				started++
				continue
			}
			fullDetails(t, err)
		}
		host.mu.Lock()
		spawned := len(host.spawned) - 1
		host.mu.Unlock()
		if started != tc.want || spawned != tc.want {
			t.Fatalf("%d racers at room for 3: %d started, %d reached the host, want %d (%v)", tc.racers, started, spawned, tc.want, errs)
		}
		if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err == nil {
			t.Fatalf("%d racers: the host is full afterwards", tc.racers)
		}
	}
}

func TestInFlightCountsEachPendingWorkerOnce(t *testing.T) {
	holders := func(ids ...string) []SlotHolder {
		out := make([]SlotHolder, 0, len(ids))
		for _, id := range ids {
			out = append(out, SlotHolder{ID: id})
		}
		return out
	}
	spawn := &slotClaim{seen: map[string]bool{"x": true}}
	slots := &hostSlots{pending: []*slotClaim{spawn}}
	if got := slots.inFlight(holders("x")); got != 1 {
		t.Fatalf("a spawn not listed yet counts: %d", got)
	}
	if got := slots.inFlight(holders("x", "a")); got != 0 {
		t.Fatalf("a row new since the spawn was admitted is its own: %d", got)
	}
	slots.done = map[string]bool{"b": true}
	if got := slots.inFlight(holders("x", "b")); got != 1 {
		t.Fatalf("a finished claim's row is not the pending spawn's: %d", got)
	}
	restore := &slotClaim{id: "r", seen: map[string]bool{"x": true}}
	slots.pending = append(slots.pending, restore)
	if got := slots.inFlight(holders("x", "b")); got != 2 {
		t.Fatalf("an unlisted restore counts: %d", got)
	}
	if got := slots.inFlight(holders("x", "b", "r")); got != 1 {
		t.Fatalf("a listed restore is not counted twice, nor taken for the spawn: %d", got)
	}
}

func capacityFixture(available float64, load5 float64) *CapacityReading {
	return &CapacityReading{Resources: domain.WorkerHostResources{
		TotalBytes: 20 * domain.WorkerHostGB, AvailableBytes: uint64(available * domain.WorkerHostGB),
		Load5: load5, CPUCount: 4,
	}}
}

func setAutoLimit(t *testing.T, svc *Service, name string, policy *AutoLimitChange) {
	t.Helper()
	if _, err := svc.UpdateSettings(t.Context(), name, SettingsChange{LimitMode: "auto", AutoLimit: policy}); err != nil {
		t.Fatal(err)
	}
}

func assertCapacityRefusal(t *testing.T, err error, reason string) {
	t.Helper()
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != "WORKER_HOST_AT_CAPACITY" || api.Details["reason"] != reason {
		t.Fatalf("want %s capacity refusal, got %v", reason, err)
	}
}

func TestAutoLimitReportsObservedAdmissionInList(t *testing.T) {
	ctx := t.Context()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	host.set(func(h *fakeHost) { h.capacity = capacityFixture(9.5, 4) })
	pairWithLimit(t, svc, url, 2)
	floor, load, maxWorkers := 5.0, 1.5, 6
	setAutoLimit(t, svc, "vm", &AutoLimitChange{MinFreeGB: &floor, LoadPerCore: &load, MaxWorkers: &maxWorkers})
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		reading *CapacityReading
		limit   int
	}{
		{"memory headroom", capacityFixture(8, 4), 5},
		{"hard cap", capacityFixture(20, 4), 6},
		{"load gate", capacityFixture(20, 6), 3},
		{"unusable sample", &CapacityReading{}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host.set(func(h *fakeHost) { h.capacity = tc.reading })
			if _, err := svc.Check(ctx, "vm"); err != nil {
				t.Fatal(err)
			}
			views, err := svc.List(ctx)
			if err != nil || len(views) != 1 {
				t.Fatalf("List: %+v, %v", views, err)
			}
			view := views[0]
			if view.LiveWorkers != 3 || view.WorkerLimit != 2 || view.LimitMode != "auto" {
				t.Fatalf("unexpected worker counts or mode: %+v", view)
			}
			got := -1
			if view.Capacity != nil && view.Capacity.AdmittedLimit != nil {
				got = *view.Capacity.AdmittedLimit
			}
			if got != tc.limit {
				t.Fatalf("admitted limit = %d, want %d", got, tc.limit)
			}
		})
	}
}

func TestAutoLimitGatesSpawnAndRestore(t *testing.T) {
	ctx := t.Context()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	host.set(func(h *fakeHost) { h.capacity = capacityFixture(10, 4) })
	pairWithLimit(t, svc, url, 2)
	floor, load, maxWorkers := 5.0, 1.5, 4
	setAutoLimit(t, svc, "vm", &AutoLimitChange{MinFreeGB: &floor, LoadPerCore: &load, MaxWorkers: &maxWorkers})
	in := SpawnInput{Host: "vm", LocalProjectID: "app"}
	first, err := svc.SpawnRemoteSession(ctx, in)
	if err != nil {
		t.Fatalf("auto limit should ignore the fixed limit and admit with headroom: %v", err)
	}
	for _, c := range []struct {
		available, load5 float64
		reason           string
	}{
		{5, 4, "memory"},
		{6, 4, "floor"},
		{10, 6, "load"},
	} {
		host.set(func(h *fakeHost) { h.capacity = capacityFixture(c.available, c.load5) })
		_, err := svc.SpawnRemoteSession(ctx, in)
		assertCapacityRefusal(t, err, c.reason)
	}
	if err := svc.KillRemoteSession(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.RestoreRemoteSession(ctx, first.ID, RestoreInput{})
	assertCapacityRefusal(t, err, "load")
	host.set(func(h *fakeHost) { h.capacity = capacityFixture(10, 4) })
	if _, _, err := svc.RestoreRemoteSession(ctx, first.ID, RestoreInput{}); err != nil {
		t.Fatalf("restore with headroom: %v", err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, in); err != nil {
		t.Fatalf("last worker under cap: %v", err)
	}
	_, err = svc.SpawnRemoteSession(ctx, in)
	assertCapacityRefusal(t, err, "cap")

	host.set(func(h *fakeHost) { h.capacity = nil })
	_, err = svc.SpawnRemoteSession(ctx, in)
	fullDetails(t, err)
}

func TestAutoLimitReservesMemoryWhileSpawnRowIsAlreadyListed(t *testing.T) {
	ctx := t.Context()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	arrived, hold := make(chan struct{}, 8), make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(hold) })
	host.set(func(h *fakeHost) {
		h.capacity = capacityFixture(6, 2)
		h.spawnArrived, h.spawnHold = arrived, hold
	})
	pairWithLimit(t, svc, url, 3)
	setAutoLimit(t, svc, "vm", nil)
	in := SpawnInput{Host: "vm", LocalProjectID: "app"}
	first := make(chan error, 1)
	go func() {
		_, err := svc.SpawnRemoteSession(ctx, in)
		first <- err
	}()
	select {
	case <-arrived:
	case err := <-first:
		t.Fatalf("first worker was not admitted: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("first spawn did not reach host")
	}
	const contenders = 4
	refusals := make(chan error, contenders)
	for range contenders {
		go func() {
			_, err := svc.SpawnRemoteSession(ctx, in)
			refusals <- err
		}()
	}
	for range contenders {
		select {
		case err := <-refusals:
			assertCapacityRefusal(t, err, "memory")
		case <-arrived:
			t.Fatal("another worker was admitted on the same headroom")
		case <-time.After(5 * time.Second):
			t.Fatal("admission did not finish")
		}
	}
	release.Do(func() { close(hold) })
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}
