package agentaccounts

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// testClock is a clock a read can move forward.
type testClock struct{ at atomic.Int64 }

func (c *testClock) now() time.Time          { return time.Unix(0, c.at.Load()).UTC() }
func (c *testClock) set(t time.Time)         { c.at.Store(t.UnixNano()) }
func (c *testClock) advance(d time.Duration) { c.at.Add(int64(d)) }

// resettableCodex reports used percent of a weekly window, read at the
// clock's time, and moves the clock on as a real read takes time. It can spend
// a reset credit; failReads fails every read.
type resettableCodex struct {
	fakeCodex
	clock     *testClock
	reset     time.Time
	used      atomic.Value // float64
	reads     atomic.Int32
	failReads atomic.Bool
}

func (f *resettableCodex) Limits(context.Context, string) (domain.AgentAccountLimits, error) {
	f.reads.Add(1)
	f.clock.advance(2 * time.Second)
	if f.failReads.Load() {
		return domain.AgentAccountLimits{}, context.DeadlineExceeded
	}
	reset := f.reset
	return domain.AgentAccountLimits{FetchedAt: f.clock.now(), Windows: []domain.AgentAccountLimitWindow{
		{UsedPercent: f.used.Load().(float64), ResetsAt: &reset, DurationMinutes: 7 * 24 * 60},
	}}, nil
}

func (f *resettableCodex) ConsumeResetCredit(context.Context, string, string) (domain.CodexResetCreditOutcome, error) {
	f.used.Store(0.0)
	return domain.CodexResetCreditReset, nil
}

func TestRoutingRereadsAStaleUsedUpAccount(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	weekly := start.Add(72 * time.Hour)
	home, root := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".ao"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".ao", "routing.yaml"), []byte("version: 1\ncategories: [{id: general, choices: [{harness: codex, model: sol}]}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := domain.AgentAccountProviderCodex
	store := &memStore{
		accounts: []domain.AgentAccount{{ID: "team", Provider: p, Home: home, Email: "team@example.test", Kind: domain.AgentAccountKindSubscription}},
		defaults: map[domain.AgentAccountProvider]string{p: "team"}, bindings: map[domain.SessionID]string{},
	}
	clock := &testClock{}
	clock.set(start)
	provider := &resettableCodex{fakeCodex: fakeCodex{fakeClaude{signedInAs: map[string]string{home: "team@example.test"}}}, clock: clock, reset: weekly}
	svc := New(store, []ports.AgentAccountProviderCLI{provider}, t.TempDir(), nil, nil)
	svc.now = clock.now
	device := domain.DeviceAgentAccountID(p)
	// stale caches a reading of the team account at 100% that is past its TTL.
	stale := func() {
		at := clock.now().Add(-freshFor - time.Minute)
		svc.readings["team"] = &reading{at: at, identity: domain.AgentAccountIdentityCheck{SignedIn: true, LoggedIn: true, Email: "team@example.test"}, limits: &domain.AgentAccountLimits{
			FetchedAt: at, Windows: []domain.AgentAccountLimitWindow{{UsedPercent: 100, ResetsAt: &weekly, DurationMinutes: 7 * 24 * 60}},
		}}
		svc.readings[device] = &reading{at: clock.now()}
	}
	// score is the team account's weight in a start's preview, whose time is
	// taken before the accounts are read, as the project service does.
	score := func() domain.RouteCandidateUsage {
		t.Helper()
		sources := smartrouting.PreviewSources{
			Now: clock.now(), Clock: clock.now,
			Catalog: func(context.Context, domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
				return ports.AgentModelCatalog{AgentID: "codex", Models: []ports.AgentModelInfo{{ID: "sol"}}}, true, nil
			},
			Accounts: func(ctx context.Context, h domain.AgentHarness) ([]smartrouting.RoutingAccount, string, error) {
				return svc.SavedWorkerRoutingAccounts(ctx, h, nil, t.TempDir())
			},
		}
		got, err := smartrouting.Preview(t.Context(), root, smartrouting.PreviewInput{}, sources)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range got.Candidates {
			if c.AccountID == "team" {
				return c
			}
		}
		t.Fatalf("team account missing from %+v", got)
		return domain.RouteCandidateUsage{}
	}
	nextStart := func() { clock.advance(usedUpRecheckEvery + time.Second) }

	// Still used up when read again: weight 0, not unknown.
	stale()
	provider.used.Store(100.0)
	if got := score(); got.Weight != 0 || got.RemainingPercent == nil || provider.reads.Load() != 1 {
		t.Fatalf("still used up: %+v after %d reads, want weight 0 after one read", got, provider.reads.Load())
	}

	// Reset early elsewhere: the read shows room and it scores as room. A
	// tenth of the week used with 72h of 168h left: pace capped at 2.
	nextStart()
	stale()
	provider.used.Store(10.0)
	if got := score(); got.Weight != 2 || got.RemainingPercent == nil || *got.RemainingPercent != 90 || provider.reads.Load() != 2 {
		t.Fatalf("early reset: %+v after %d reads, want weight 2 after two", got, provider.reads.Load())
	}

	// A read that fails keeps it used up, and a start within the recheck
	// interval does not read again.
	nextStart()
	stale()
	provider.failReads.Store(true)
	if got := score(); got.Weight != 0 || provider.reads.Load() != 3 {
		t.Fatalf("failed recheck: %+v after %d reads, want weight 0 after three", got, provider.reads.Load())
	}
	if got := score(); got.Weight != 0 || provider.reads.Load() != 3 {
		t.Fatalf("repeated start: %+v after %d reads, want no new read", got, provider.reads.Load())
	}

	// A reset credit spent here clears the used-up reading even when the read
	// after it fails.
	if _, err := svc.ConsumeResetCredit(t.Context(), "team", "key-1"); err != nil {
		t.Fatal(err)
	}
	if r := svc.cachedReading("team"); r == nil || r.limits != nil {
		t.Fatalf("reading after a reset whose read failed = %+v, want no limits", r)
	}
	if got := score(); got.Weight != 0.5 || got.RemainingPercent != nil {
		t.Fatalf("after a reset credit: %+v, want unknown", got)
	}
}

func TestOrderedRoutingRereadsAStaleUsedUpDefaultInTheBackground(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	clock := &testClock{}
	clock.set(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC))
	weekly := clock.now().Add(72 * time.Hour)
	home := t.TempDir()
	p := domain.AgentAccountProviderCodex
	store := &memStore{
		accounts: []domain.AgentAccount{{ID: "team", Provider: p, Home: home, Email: "team@example.test", Kind: domain.AgentAccountKindSubscription}},
		defaults: map[domain.AgentAccountProvider]string{p: "team"}, bindings: map[domain.SessionID]string{},
	}
	provider := &resettableCodex{fakeCodex: fakeCodex{fakeClaude{signedInAs: map[string]string{home: "team@example.test"}}}, clock: clock, reset: weekly}
	provider.used.Store(10.0)
	svc := New(store, []ports.AgentAccountProviderCLI{provider}, t.TempDir(), nil, nil)
	svc.now = clock.now
	at := clock.now().Add(-freshFor - time.Minute)
	svc.readings["team"] = &reading{at: at, identity: domain.AgentAccountIdentityCheck{SignedIn: true, LoggedIn: true, Email: "team@example.test"}, limits: &domain.AgentAccountLimits{
		FetchedAt: at, Windows: []domain.AgentAccountLimitWindow{{UsedPercent: 100, ResetsAt: &weekly, DurationMinutes: 7 * 24 * 60}},
	}}
	limits, why := svc.SavedRoutingQuota(t.Context(), domain.HarnessCodex, nil, t.TempDir())
	if why != "" || limits == nil || !limits.RoutingStale || !smartrouting.HasUsedUpWindow(limits, clock.now()) {
		t.Fatalf("first ordered start = %+v, %q: want the stale used-up reading, without waiting", limits, why)
	}
	deadline := time.Now().Add(5 * time.Second)
	for svc.cachedReading("team").limits.Windows[0].UsedPercent != 10 {
		if time.Now().After(deadline) {
			t.Fatal("the background re-read never landed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if limits, _ := svc.SavedRoutingQuota(t.Context(), domain.HarnessCodex, nil, t.TempDir()); limits == nil || limits.RoutingStale || limits.Windows[0].UsedPercent != 10 || provider.reads.Load() != 1 {
		t.Fatalf("next ordered start = %+v after %d reads, want the fresh room", limits, provider.reads.Load())
	}
}
