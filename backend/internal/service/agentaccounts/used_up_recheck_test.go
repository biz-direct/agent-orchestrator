package agentaccounts

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// resettableCodex reports used, read at the service's now, and can spend a
// reset credit. limitsErr fails the read.
type resettableCodex struct {
	fakeCodex
	now       func() time.Time
	reset     time.Time
	used      atomic.Value // float64
	reads     atomic.Int32
	failReads atomic.Bool
}

func (f *resettableCodex) Limits(context.Context, string) (domain.AgentAccountLimits, error) {
	f.reads.Add(1)
	if f.failReads.Load() {
		return domain.AgentAccountLimits{}, context.DeadlineExceeded
	}
	reset := f.reset
	return domain.AgentAccountLimits{FetchedAt: f.now(), Windows: []domain.AgentAccountLimitWindow{
		{UsedPercent: f.used.Load().(float64), ResetsAt: &reset, DurationMinutes: 7 * 24 * 60},
	}}, nil
}

func (f *resettableCodex) ConsumeResetCredit(context.Context, string, string) (domain.CodexResetCreditOutcome, error) {
	f.used.Store(0.0)
	return domain.CodexResetCreditReset, nil
}

func TestRoutingRereadsAStaleUsedUpAccount(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	weekly := now.Add(72 * time.Hour)
	home := t.TempDir()
	p := domain.AgentAccountProviderCodex
	store := &memStore{
		accounts: []domain.AgentAccount{{ID: "team", Provider: p, Home: home, Email: "team@example.test", Kind: domain.AgentAccountKindSubscription}},
		defaults: map[domain.AgentAccountProvider]string{p: "team"}, bindings: map[domain.SessionID]string{},
	}
	clock := now
	provider := &resettableCodex{fakeCodex: fakeCodex{fakeClaude{signedInAs: map[string]string{home: "team@example.test"}}}, reset: weekly}
	provider.now = func() time.Time { return clock }
	svc := New(store, []ports.AgentAccountProviderCLI{provider}, t.TempDir(), nil, nil)
	svc.now = func() time.Time { return clock }
	device := domain.DeviceAgentAccountID(p)
	stale := func() {
		at := clock.Add(-freshFor - time.Minute)
		svc.readings["team"] = &reading{at: at, identity: domain.AgentAccountIdentityCheck{SignedIn: true, LoggedIn: true, Email: "team@example.test"}, limits: &domain.AgentAccountLimits{
			FetchedAt: at, Windows: []domain.AgentAccountLimitWindow{{UsedPercent: 100, ResetsAt: &weekly, DurationMinutes: 7 * 24 * 60}},
		}}
		svc.readings[device] = &reading{at: clock}
	}
	// limits is what routing sees for the team account.
	limits := func() *domain.AgentAccountLimits {
		t.Helper()
		accounts, why, err := svc.SavedWorkerRoutingAccounts(t.Context(), domain.HarnessCodex, nil, t.TempDir())
		if err != nil || why != "" {
			t.Fatalf("routing accounts: %q, %v", why, err)
		}
		for _, a := range accounts {
			if a.ID == "team" {
				return a.Limits
			}
		}
		t.Fatalf("team account missing from %+v", accounts)
		return nil
	}
	usedUp := func(l *domain.AgentAccountLimits) bool { return smartrouting.HasUsedUpWindow(l, clock) }

	// The usage was reset early, elsewhere: the next start reads it again.
	stale()
	provider.used.Store(10.0)
	if got := limits(); got.RoutingStale || usedUp(got) || got.Windows[0].UsedPercent != 10 || provider.reads.Load() != 1 {
		t.Fatalf("early reset: limits %+v after %d reads, want fresh room after one read", got, provider.reads.Load())
	}

	// A read that fails keeps the account used up, and a start within the
	// recheck interval does not read again.
	clock = clock.Add(usedUpRecheckEvery + time.Second)
	stale()
	provider.failReads.Store(true)
	if got := limits(); !got.RoutingStale || !usedUp(got) || provider.reads.Load() != 2 {
		t.Fatalf("failed recheck: limits %+v after %d reads, want stale and used up after two", got, provider.reads.Load())
	}
	if got := limits(); !usedUp(got) || provider.reads.Load() != 2 {
		t.Fatalf("repeated start: limits %+v after %d reads, want no new read", got, provider.reads.Load())
	}

	// A reset credit spent here clears the used-up reading even when the read
	// after it fails.
	if _, err := svc.ConsumeResetCredit(t.Context(), "team", "key-1"); err != nil {
		t.Fatal(err)
	}
	if r := svc.cachedReading("team"); r == nil || r.limits != nil {
		t.Fatalf("reading after a reset whose read failed = %+v, want no limits", r)
	}
	if got := limits(); usedUp(got) || len(got.Windows) != 0 {
		t.Fatalf("after a reset credit: limits %+v, want unknown", got)
	}
}
