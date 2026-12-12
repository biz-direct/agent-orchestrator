package workerhost

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// poolHost is one fake server of a pool, with no workers of its own.
type poolHost struct {
	fake   *fakeHost
	server *httptest.Server
}

// newPool pairs one empty fake server per name, each with its own limit.
func newPool(t *testing.T, limits map[string]int) (*Service, map[string]*poolHost) {
	t.Helper()
	ctx := context.Background()
	svc, _, _, _, _ := newTestService(t, "https://github.com/acme/app")
	hosts := map[string]*poolHost{}
	for name, limit := range limits {
		fake := &fakeHost{identity: "h_" + name}
		server := httptest.NewServer(fake.handler(t))
		t.Cleanup(server.Close)
		fake.set(func(h *fakeHost) { h.sessions = nil })
		if _, err := svc.Pair(ctx, PairInput{Name: name, URL: server.URL, Password: testPassword, WorkerLimit: intPtr(limit)}); err != nil {
			t.Fatalf("pair %s: %v", name, err)
		}
		hosts[name] = &poolHost{fake: fake, server: server}
	}
	return svc, hosts
}

func (h *poolHost) live() int {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	live := 0
	for _, session := range h.fake.sessions {
		if session["isTerminated"] != true {
			live++
		}
	}
	return live
}

func (h *poolHost) addWorkers(n int) {
	h.fake.set(func(f *fakeHost) {
		for i := range n {
			f.sessions = append(f.sessions, map[string]any{"id": "busy-" + string(rune('a'+i)), "kind": "worker", "isTerminated": false})
		}
	})
}

func spawnInPool(t *testing.T, svc *Service, pool ...string) RemoteSession {
	t.Helper()
	rs, err := svc.SpawnRemoteSession(context.Background(), SpawnInput{Pool: pool, LocalProjectID: "app"})
	if err != nil {
		t.Fatalf("pool spawn: %v", err)
	}
	if rs.PoolChoice == nil || !slices.Equal(rs.PoolChoice.Pool, sorted(pool)) {
		t.Fatalf("the spawn must say how it was placed: %+v", rs.PoolChoice)
	}
	return rs
}

func sorted(names []string) []string {
	out := slices.Clone(names)
	slices.Sort(out)
	return out
}

func poolRefusalOf(t *testing.T, err error) (*apierr.Error, []domain.WorkerPoolSkip) {
	t.Helper()
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != "WORKER_HOST_POOL_UNAVAILABLE" || api.Kind != apierr.KindConflict {
		t.Fatalf("want a WORKER_HOST_POOL_UNAVAILABLE conflict, got %v", err)
	}
	servers, _ := api.Details["servers"].([]domain.WorkerPoolSkip)
	return api, servers
}

// Equally loaded servers take turns; a less loaded one goes first; when every
// server is full the refusal names each with its reason.
func TestPoolSpreadsWorkersAndRotatesTies(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 2, "b": 2})
	var picks, rules []string
	for range 4 {
		rs := spawnInPool(t, svc, "a", "b")
		picks, rules = append(picks, rs.Host), append(rules, rs.PoolChoice.Rule)
	}
	if want := []string{"a", "b", "a", "b"}; !slices.Equal(picks, want) {
		t.Fatalf("picks = %v, want %v", picks, want)
	}
	if want := []string{domain.PoolRuleRoundRobin, domain.PoolRuleLeastLoaded, domain.PoolRuleRoundRobin, domain.PoolRuleLeastLoaded}; !slices.Equal(rules, want) {
		t.Fatalf("rules = %v, want %v", rules, want)
	}
	if hosts["a"].live() != 2 || hosts["b"].live() != 2 {
		t.Fatalf("each server takes two: a=%d b=%d", hosts["a"].live(), hosts["b"].live())
	}

	_, err := svc.SpawnRemoteSession(context.Background(), SpawnInput{Pool: []string{"b", "a"}, LocalProjectID: "app"})
	api, servers := poolRefusalOf(t, err)
	if len(servers) != 2 || servers[0].Host != "a" || servers[1].Host != "b" || servers[0].Code != "WORKER_HOST_FULL" || servers[1].Code != "WORKER_HOST_FULL" {
		t.Fatalf("servers = %+v", servers)
	}
	for _, want := range []string{"a: Server a is full", "b: Server b is full", "not started, here or on this computer"} {
		if !strings.Contains(api.Message, want) {
			t.Fatalf("message %q lacks %q", api.Message, want)
		}
	}
}

// Load is the share of free slots, not their number.
func TestPoolPicksTheLargestShareOfFreeSlots(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"big": 8, "small": 2})
	hosts["big"].addWorkers(5)
	rs := spawnInPool(t, svc, "big", "small")
	if rs.Host != "small" || rs.PoolChoice.Rule != domain.PoolRuleLeastLoaded || rs.PoolChoice.FreeSlots != 2 || rs.PoolChoice.WorkerLimit != 2 {
		t.Fatalf("2 of 2 free beats 3 of 8: %+v on %s", rs.PoolChoice, rs.Host)
	}
	rs = spawnInPool(t, svc, "big", "small")
	if rs.Host != "small" {
		t.Fatalf("1 of 2 free beats 3 of 8: got %s", rs.Host)
	}
	rs = spawnInPool(t, svc, "big", "small")
	if rs.Host != "big" || len(rs.PoolChoice.Skipped) != 1 || rs.PoolChoice.Skipped[0].Code != "WORKER_HOST_FULL" {
		t.Fatalf("a full server is skipped: %+v on %s", rs.PoolChoice, rs.Host)
	}
}

// An unreachable server, one that needs an update and a full one are
// skipped, and the worker goes to the one that can take it. With none left
// the refusal gives every server's reason.
func TestPoolSkipsServersThatCannotTakeTheWorker(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"full": 1, "gone": 3, "old": 3, "ok": 1})
	hosts["full"].addWorkers(1)
	hosts["gone"].server.Close()
	hosts["old"].fake.set(func(h *fakeHost) { h.protocol, h.legacy = intPtr(4), false })

	rs := spawnInPool(t, svc, "full", "gone", "old", "ok")
	if rs.Host != "ok" {
		t.Fatalf("got %s", rs.Host)
	}
	codes := map[string]string{}
	for _, skip := range rs.PoolChoice.Skipped {
		codes[skip.Host] = skip.Code
	}
	if codes["full"] != "WORKER_HOST_FULL" || codes["gone"] != "WORKER_HOST_UNREACHABLE" || codes["old"] != "WORKER_HOST_NEEDS_UPDATE" || len(codes) != 3 {
		t.Fatalf("skipped = %+v", rs.PoolChoice.Skipped)
	}
	got, err := svc.GetRemoteSession(ctx, rs.ID)
	if err != nil || got.PoolChoice == nil || got.PoolChoice.Rule != domain.PoolRuleLeastLoaded || len(got.PoolChoice.Skipped) != 3 {
		t.Fatalf("the session keeps how it was placed: %+v, %v", got.PoolChoice, err)
	}

	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"full", "gone", "old", "ok"}, LocalProjectID: "app"})
	api, servers := poolRefusalOf(t, err)
	if len(servers) != 4 {
		t.Fatalf("every server has a reason: %+v", servers)
	}
	for _, want := range []string{"full: Server full is full", "gone: ", "old: ", "ok: Server ok is full"} {
		if !strings.Contains(api.Message, want) {
			t.Fatalf("message %q lacks %q", api.Message, want)
		}
	}
	if n := len(hosts["ok"].fake.spawned); n != 1 {
		t.Fatalf("the refused spawn reached a server: %d spawns", n)
	}
}

// A server that needs sign-in is skipped like an unreachable one.
func TestPoolSkipsAServerThatNeedsSignIn(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	hosts["a"].fake.set(func(h *fakeHost) { h.agentSignedOut = true })
	host, err := svc.host(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	svc.recordHealth(ctx, host, svc.checkHealth(ctx, host))
	rs := spawnInPool(t, svc, "a", "b")
	if rs.Host != "b" || len(rs.PoolChoice.Skipped) != 1 || rs.PoolChoice.Skipped[0].Code != "WORKER_HOST_NEEDS_SIGN_IN" {
		t.Fatalf("%+v on %s", rs.PoolChoice, rs.Host)
	}
}

// Spawns racing into a pool fill every slot exactly once and spread over
// the servers; the rest are refused.
func TestPoolSpawnsRacingFillEachServerOnce(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 2, "b": 2, "c": 1})
	for _, host := range hosts {
		host.fake.set(func(h *fakeHost) { h.delay = 100 * time.Millisecond })
	}
	const racers = 8
	errs := make([]error, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = svc.SpawnRemoteSession(context.Background(), SpawnInput{Pool: []string{"a", "b", "c"}, LocalProjectID: "app"})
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
		poolRefusalOf(t, err)
	}
	if started != 5 || hosts["a"].live() != 2 || hosts["b"].live() != 2 || hosts["c"].live() != 1 {
		t.Fatalf("started %d: a=%d b=%d c=%d", started, hosts["a"].live(), hosts["b"].live(), hosts["c"].live())
	}
}

// A restore goes back to the server that holds the worker, even when another
// pool server has more room, and is refused there when it is full.
func TestPoolWorkerRestoresOnItsOwnServer(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 1, "b": 3})
	rs := spawnInPool(t, svc, "a")
	if err := svc.KillRemoteSession(ctx, rs.ID); err != nil {
		t.Fatal(err)
	}
	restored, _, err := svc.RestoreRemoteSession(ctx, rs.ID, RestoreInput{})
	if err != nil || restored.Host != "a" {
		t.Fatalf("restore: %+v, %v", restored, err)
	}
	if err := svc.KillRemoteSession(ctx, rs.ID); err != nil {
		t.Fatal(err)
	}
	hosts["a"].addWorkers(1)
	if _, _, err := svc.RestoreRemoteSession(ctx, rs.ID, RestoreInput{}); err == nil {
		t.Fatal("a restore on its full server must be refused, not moved")
	} else {
		fullDetails(t, err)
	}
	if n := len(hosts["b"].fake.actions); n != 0 {
		t.Fatalf("the other server was asked to restore: %v", hosts["b"].fake.actions)
	}
}

// A project refusal (here, no origin) does not depend on the server, so it
// refuses the pool spawn as itself.
func TestPoolRefusesAProjectNoServerCanClone(t *testing.T) {
	svc, _ := newPool(t, map[string]int{"a": 3, "b": 3})
	svc.projects = fakeProjects{repo: ""}
	_, err := svc.SpawnRemoteSession(context.Background(), SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app"})
	if code := apiCode(err); code != "WORKER_HOST_PROJECT_HAS_NO_REMOTE" {
		t.Fatalf("got %v", err)
	}
}

func TestPairRefusesThePoolKeyword(t *testing.T) {
	svc, _, _, url, _ := newTestService(t, "https://github.com/acme/app")
	_, err := svc.Pair(context.Background(), PairInput{Name: "pool", URL: url, Password: testPassword})
	if apiCode(err) != "WORKER_HOST_NAME_INVALID" {
		t.Fatalf("got %v", err)
	}
}

func (h *poolHost) cloneAttempts() int {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	return len(h.fake.cloneAttempts)
}

// A server that cannot clone the project is skipped for the next one, and
// is not tried again while its failure is fresh; when every server fails the
// refusal lists each.
func TestPoolFallsThroughAServerThatCannotStartTheWorker(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 4, "b": 3})
	hosts["a"].addWorkers(1)
	hosts["b"].fake.set(func(h *fakeHost) {
		h.cloneRefusals = map[string]string{"https://github.com/acme/app": "Authentication failed"}
	})

	rs := spawnInPool(t, svc, "a", "b")
	if rs.Host != "a" || len(rs.PoolChoice.Skipped) != 1 || rs.PoolChoice.Skipped[0].Host != "b" {
		t.Fatalf("b cannot clone, so a takes the worker: %+v on %s", rs.PoolChoice, rs.Host)
	}
	// b is still the least loaded, but it just failed: a takes the next one
	// without b being tried again.
	if rs := spawnInPool(t, svc, "a", "b"); rs.Host != "a" {
		t.Fatalf("got %s", rs.Host)
	}
	if n := hosts["b"].cloneAttempts(); n != 1 {
		t.Fatalf("b was tried again during its cooldown: %d clones", n)
	}

	hosts["a"].fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "WORKSPACE_CREATE_FAILED", Message: "worktree exists"}
	})
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app"})
	_, servers := poolRefusalOf(t, err)
	codes := map[string]string{}
	for _, skip := range servers {
		codes[skip.Host] = skip.Code
	}
	if len(codes) != 2 || codes["a"] != "WORKSPACE_CREATE_FAILED" || codes["b"] == "" {
		t.Fatalf("every attempt has its reason: %+v", servers)
	}
}

// A session request the server rejects as invalid would be rejected by every
// server, so it is not retried elsewhere.
func TestPoolDoesNotRetryAnInvalidRequest(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	for _, host := range hosts {
		host.fake.set(func(h *fakeHost) {
			h.spawnRefusal = &RemoteError{Status: 400, Code: "UNKNOWN_HARNESS", Message: "unknown agent"}
		})
	}
	_, err := svc.SpawnRemoteSession(context.Background(), SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app"})
	if apiCode(err) != "UNKNOWN_HARNESS" {
		t.Fatalf("got %v", err)
	}
	asked := 0
	for _, host := range hosts {
		host.fake.mu.Lock()
		for _, call := range host.fake.calls {
			if call == "spawn" {
				asked++
			}
		}
		host.fake.mu.Unlock()
	}
	if asked != 1 {
		t.Fatalf("an invalid request went to %d servers", asked)
	}
}

// A retried request, even racing the first attempt, gets the worker the
// first attempt started instead of a second one on another server.
func TestPoolRetryWithTheSameRequestIDStartsOneWorker(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	for _, host := range hosts {
		host.fake.set(func(h *fakeHost) { h.delay = 50 * time.Millisecond })
	}
	const tries = 3
	ids := make([]string, tries)
	errs := make([]error, tries)
	var wg sync.WaitGroup
	for i := range tries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rs, err := svc.SpawnRemoteSession(context.Background(), SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", ClientRequestID: "req-1"})
			ids[i], errs[i] = rs.ID, err
		}()
	}
	wg.Wait()
	for i := range tries {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("attempt %d: %q, %v (first %q)", i, ids[i], errs[i], ids[0])
		}
	}
	if total := hosts["a"].live() + hosts["b"].live(); total != 1 {
		t.Fatalf("%d workers started for one request", total)
	}
	if rs := spawnInPool(t, svc, "a", "b"); rs.ID == ids[0] {
		t.Fatal("a new request id gets a worker of its own")
	}
}

// Only answers that prove no worker exists on the server send a pool spawn
// to the next one.
func TestPoolRetriesOnlyRefusalsThatProveNothingStarted(t *testing.T) {
	for _, tc := range []struct {
		err   error
		retry bool
	}{
		{&RemoteError{Status: 401}, true},
		{&RemoteError{Status: 403, Code: "FORBIDDEN"}, true},
		{&RemoteError{Status: 404, Code: "PROJECT_NOT_FOUND"}, true},
		{&RemoteError{Status: 429, Code: "RATE_LIMITED"}, true},
		{&RemoteError{Status: 409, Code: "WORKSPACE_CREATE_FAILED"}, true},
		{&RemoteError{Status: 409, Code: "WORKSPACE_PROVISION_FAILED"}, true},
		{&RemoteError{Status: 409, Code: "CLIENT_REQUEST_INCOMPLETE"}, false},
		{&RemoteError{Status: 409, Code: "CLIENT_REQUEST_CONFLICT"}, false},
		{&RemoteError{Status: 409, Code: "SPAWN_TIMEOUT"}, false},
		{&RemoteError{Status: 409}, false},
		{&RemoteError{Status: 400, Code: "UNKNOWN_HARNESS"}, false},
		{&RemoteError{Status: 422}, false},
		{&RemoteError{Status: 500, Code: "SPAWN_COMMIT_FAILED"}, false},
		{&RemoteError{Status: 502}, false},
		{&RemoteError{Status: 503}, false},
		{errors.New("context deadline exceeded"), false},
	} {
		if got := refusedBeforeStart(tc.err); got != tc.retry {
			t.Errorf("%v: retry = %v, want %v", tc.err, got, tc.retry)
		}
	}
}

// A server that says the request is already starting there keeps it: the
// spawn is not sent to another server.
func TestPoolDoesNotMoveARequestTheServerAlreadyHas(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	for _, host := range hosts {
		host.fake.set(func(h *fakeHost) {
			h.spawnRefusal = &RemoteError{Status: 409, Code: "CLIENT_REQUEST_INCOMPLETE", Message: "still starting"}
		})
	}
	_, err := svc.SpawnRemoteSession(context.Background(), SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", ClientRequestID: "req-2"})
	if apiCode(err) != "CLIENT_REQUEST_INCOMPLETE" {
		t.Fatalf("got %v", err)
	}
	asked := 0
	for _, host := range hosts {
		host.fake.mu.Lock()
		for _, call := range host.fake.calls {
			if call == "spawn" {
				asked++
			}
		}
		host.fake.mu.Unlock()
	}
	if asked != 1 {
		t.Fatalf("the request went to %d servers", asked)
	}
}

func TestAutoLimitPoolRanksHeadroomAndSkipsCapacityRefusal(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3, "fixed": 4})
	hosts["a"].fake.set(func(h *fakeHost) { h.capacity = capacityFixture(8, 2) })
	hosts["b"].fake.set(func(h *fakeHost) { h.capacity = capacityFixture(12, 3) })
	setAutoLimit(t, svc, "a", nil)
	setAutoLimit(t, svc, "b", nil)
	rs := spawnInPool(t, svc, "a", "b")
	if rs.Host != "b" || rs.PoolChoice.HeadroomGB == nil || *rs.PoolChoice.HeadroomGB != 8 {
		t.Fatalf("server b has most headroom: %+v", rs.PoolChoice)
	}
	hosts["fixed"].addWorkers(1)
	if mixed := spawnInPool(t, svc, "a", "b", "fixed"); mixed.Host != "fixed" {
		t.Fatalf("fixed server has 3/4 free, versus 8/16 or 4/16 of memory budgets: %+v", mixed.PoolChoice)
	}
	hosts["b"].fake.set(func(h *fakeHost) { h.capacity = capacityFixture(4, 3) })
	rs = spawnInPool(t, svc, "a", "b")
	if rs.Host != "a" || len(rs.PoolChoice.Skipped) != 1 || rs.PoolChoice.Skipped[0].Code != "WORKER_HOST_AT_CAPACITY" {
		t.Fatalf("capacity refusal should fall through to a: %+v", rs.PoolChoice)
	}
}
