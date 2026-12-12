package workerhost

import (
	"context"
	"sync"
	"testing"
	"time"
)

// A host's live-worker count follows the workers this computer starts and
// stops at once, not only at the next health check: right after a spawn the
// host must not read one worker short of what it runs (issue #177).
func TestHostLiveCountFollowsSpawnsAndKills(t *testing.T) {
	ctx := context.Background()
	svc, _, _, url, _ := newTestService(t, "https://github.com/acme/app")
	pairWithLimit(t, svc, url, 10)
	live := func(want int, when string) {
		t.Helper()
		view, err := svc.Get(ctx, "vm")
		if err != nil {
			t.Fatal(err)
		}
		if view.LiveWorkers != want {
			t.Fatalf("%s: live workers = %d, want %d", when, view.LiveWorkers, want)
		}
	}
	live(2, "after pairing")
	first, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if err != nil {
		t.Fatal(err)
	}
	live(3, "after a spawn")
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	live(4, "after a second spawn")
	if err := svc.KillRemoteSession(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	live(3, "after a kill")
	if _, _, err := svc.RestoreRemoteSession(ctx, first.ID, RestoreInput{}); err != nil {
		t.Fatal(err)
	}
	live(4, "after a restore")
}

// The health check counts live workers exactly as a slot claim does: only
// live worker sessions, so the count shown beside the limit is the count the
// limit is enforced against.
func TestHealthCountsLiveWorkersAsTheSlotClaimDoes(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	pairWithLimit(t, svc, url, 3)
	// A host that lists more than its live workers (an orchestrator, a bot, a
	// terminated row) must not have them counted.
	host.set(func(h *fakeHost) {
		h.sessions = append(h.sessions,
			map[string]any{"id": "orch-1", "kind": "orchestrator", "isTerminated": false},
			map[string]any{"id": "bot-1", "kind": "bot", "isTerminated": false},
		)
	})
	view, err := svc.Check(ctx, "vm")
	if err != nil {
		t.Fatal(err)
	}
	if view.LiveWorkers != 2 {
		t.Fatalf("live workers = %d, want the 2 live workers only", view.LiveWorkers)
	}
	// And the slot claim agrees: the third slot is free.
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("the third slot is free: %v", err)
	}
}

// hookedProjects runs a hook when a spawn reads its local project, which
// happens after the spawn read the host and before it claims a slot.
type hookedProjects struct {
	fakeProjects
	once sync.Once
	hook func()
}

func (p *hookedProjects) WorkerHostProject(ctx context.Context, id string) (LocalProject, error) {
	p.once.Do(p.hook)
	return p.fakeProjects.WorkerHostProject(ctx, id)
}

// A limit lowered while a spawn is being checked applies to that spawn: the
// claim enforces the limit stored when it counts, not the one read before the
// checks.
func TestALimitLoweredDuringTheChecksBeforeAClaimApplies(t *testing.T) {
	ctx := context.Background()
	svc, _, _, url, _ := newTestService(t, "https://github.com/acme/app")
	pairWithLimit(t, svc, url, 3)
	projects := &hookedProjects{fakeProjects: fakeProjects{repo: "https://github.com/acme/app"}}
	projects.hook = func() {
		if _, err := svc.UpdateSettings(ctx, "vm", SettingsChange{WorkerLimit: intPtr(2)}); err != nil {
			t.Error(err)
		}
	}
	svc.projects = projects
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if api, _ := fullDetails(t, err); api.Details["workerLimit"] != 2 || api.Details["liveWorkers"] != 2 {
		t.Fatalf("details = %+v", api.Details)
	}
}

// Every live worker holds a slot whatever it is doing: working, idle with a
// PR, waiting for input, blocked, parked, or with its agent exited but the
// session not terminated. Sequential spawns stop exactly at the limit.
func TestLiveWorkersInEveryStateHoldASlot(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	pairWithLimit(t, svc, url, 8)
	now := time.Now().UTC()
	host.set(func(h *fakeHost) {
		for id, extra := range map[string]map[string]any{
			"idle-pr":  {"activity": map[string]any{"state": "idle", "lastActivityAt": now.Add(-time.Hour)}, "prs": []any{map[string]any{"url": "https://github.com/acme/app/pull/1"}}},
			"waiting":  {"activity": map[string]any{"state": "waiting_input"}},
			"blocked":  {"activity": map[string]any{"state": "blocked"}},
			"parked":   {"activity": map[string]any{"state": "idle"}, "parked": map[string]any{"parkedAt": now}},
			"exited":   {"activity": map[string]any{"state": "exited"}},
			"no-state": {},
		} {
			session := map[string]any{"id": id, "projectId": "other", "kind": "worker", "isTerminated": false}
			for k, v := range extra {
				session[k] = v
			}
			h.sessions = append(h.sessions, session)
		}
	})
	// 2 + 6 listed: the host is full.
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if api, holders := fullDetails(t, err); api.Details["liveWorkers"] != 8 || len(holders) != 8 {
		t.Fatalf("details = %+v", api.Details)
	}
	host.mu.Lock()
	spawned := len(host.spawned)
	host.mu.Unlock()
	if spawned != 0 {
		t.Fatalf("a full host must get no spawn: %d", spawned)
	}
}
