package agentaccounts

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type handoffLimitsProvider struct {
	*fakeClaude
	used     map[string]float64
	onLimits func()
}

func (p *handoffLimitsProvider) Limits(_ context.Context, home string) (domain.AgentAccountLimits, error) {
	if p.onLimits != nil {
		p.onLimits()
	}
	now := time.Now().UTC()
	reset := now.Add(2 * time.Hour)
	weekly := now.Add(72 * time.Hour)
	return domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
		{ID: "five_hour", UsedPercent: p.used[home], ResetsAt: &reset, DurationMinutes: 300},
		{ID: "seven_day_opus", UsedPercent: 100, Scope: "opus", ResetsAt: &weekly, DurationMinutes: 7 * 24 * 60},
	}}, nil
}

func TestHandoffTargetPicksMostVerifiedRoomForTheModel(t *testing.T) {
	store := &memStore{
		accounts: []domain.AgentAccount{
			{ID: "a", Provider: domain.AgentAccountProviderClaude, Home: "/a", Email: "a@example.com"},
			{ID: "b", Provider: domain.AgentAccountProviderClaude, Home: "/b", Email: "b@example.com"},
			{ID: "c", Provider: domain.AgentAccountProviderClaude, Home: "/c", Email: "c@example.com"},
			{ID: "full", Provider: domain.AgentAccountProviderClaude, Home: "/full", Email: "full@example.com"},
			{ID: "out", Provider: domain.AgentAccountProviderClaude, Home: "/out", Email: "out@example.com"},
			{ID: "other", Provider: domain.AgentAccountProviderClaude, Home: "/other", Email: "other@example.com"},
		},
		defaults: map[domain.AgentAccountProvider]string{},
		bindings: map[domain.SessionID]string{"session": "a"},
	}
	provider := &handoffLimitsProvider{
		fakeClaude: &fakeClaude{
			signedInAs: map[string]string{
				"":   "device@example.com",
				"/a": "a@example.com", "/b": "b@example.com", "/c": "c@example.com",
				"/full": "full@example.com", "/other": "someone-else@example.com",
			},
			failing: map[string]bool{},
		},
		used: map[string]float64{"": 0, "/a": 0, "/b": 50, "/c": 20, "/full": 95, "/out": 0, "/other": 0},
	}
	svc := New(store, []ports.AgentAccountProviderCLI{provider}, t.TempDir(), nil, nil)
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		model string
		used  map[string]float64
		want  string
	}{
		{"most room wins", "claude-sonnet-5", map[string]float64{"": 60, "/b": 50, "/c": 20, "/full": 95}, "c"},
		// The computer's own subscription sign-in is an account too.
		{"the device sign-in can win", "claude-sonnet-5", map[string]float64{"": 10, "/b": 50, "/c": 20}, "device-claude"},
		// 5% left is the reserve: a move there would hit the limit again.
		{"a nearly full account is never a target", "claude-sonnet-5", map[string]float64{"": 100, "/b": 100, "/c": 100, "/full": 95}, ""},
		{"the model's full meter rules every account out", "claude-opus-5", map[string]float64{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			maps.Copy(provider.used, tc.used)
			got, err := svc.HandoffTarget(ctx, "session", domain.HarnessClaudeCode, tc.model)
			if err != nil || got != tc.want {
				t.Fatalf("HandoffTarget = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	if _, err := svc.HandoffTarget(ctx, "session", domain.HarnessCodex, ""); err == nil {
		t.Fatal("a harness without this provider picked a target")
	}
	var moved sync.Once
	provider.onLimits = func() { moved.Do(func() { store.bindings["session"] = "b" }) }
	if got, err := svc.HandoffTarget(ctx, "session", domain.HarnessClaudeCode, "claude-sonnet-5"); !errors.Is(err, ports.ErrAgentAccountChanged) {
		t.Fatalf("a move during the probes: target %q, err %v", got, err)
	}
}

func TestHandoffTargetAvoidsLeftAccountsTheSameLoginAndBusyAccounts(t *testing.T) {
	store := &memStore{
		accounts: []domain.AgentAccount{
			{ID: "a", Provider: domain.AgentAccountProviderClaude, Home: "/a", Email: "a@example.com"},
			{ID: "b", Provider: domain.AgentAccountProviderClaude, Home: "/b", Email: "b@example.com"},
			{ID: "c", Provider: domain.AgentAccountProviderClaude, Home: "/c", Email: "c@example.com"},
		},
		defaults: map[domain.AgentAccountProvider]string{},
		bindings: map[domain.SessionID]string{"session": "a"},
	}
	provider := &handoffLimitsProvider{
		fakeClaude: &fakeClaude{
			// The device is signed in as a: the same login, the same usage.
			signedInAs: map[string]string{"": "a@example.com", "/a": "a@example.com", "/b": "b@example.com", "/c": "c@example.com"},
			failing:    map[string]bool{},
		},
		used: map[string]float64{"": 0, "/a": 100, "/b": 20, "/c": 40},
	}
	svc := New(store, []ports.AgentAccountProviderCLI{provider}, t.TempDir(), nil, nil)
	ctx := context.Background()
	if got, err := svc.HandoffTarget(ctx, "session", domain.HarnessClaudeCode, "claude-sonnet-5"); err != nil || got != "b" {
		t.Fatalf("target = %q, %v; want b, not the device signed in as the same login", got, err)
	}
	if got, err := svc.HandoffTargetAvoiding(ctx, "session", domain.HarnessClaudeCode, "claude-sonnet-5", []string{"b"}, nil); err != nil || got != "c" {
		t.Fatalf("avoiding b: %q, %v; want c", got, err)
	}
	// Two live workers on b: 80% room / 3 scores below c's 60% room / 1.
	svc.SetLiveWorkers(func(context.Context, domain.AgentHarness) (map[string]int, error) { return map[string]int{"b": 1}, nil })
	if got, err := svc.HandoffTargetAvoiding(ctx, "session", domain.HarnessClaudeCode, "claude-sonnet-5", nil, map[string]int{"b": 1}); err != nil || got != "c" {
		t.Fatalf("with b busy: %q, %v; want c", got, err)
	}
}

// A session waiting at its limit learns when another account gets room back,
// and sessions that look within LookAge share one read of each account.
func TestHandoffOutlookNamesTheNextRoomAndSharesReads(t *testing.T) {
	store := &memStore{
		accounts: []domain.AgentAccount{
			{ID: "a", Provider: domain.AgentAccountProviderClaude, Home: "/a", Email: "a@example.com"},
			{ID: "b", Provider: domain.AgentAccountProviderClaude, Home: "/b", Email: "b@example.com"},
		},
		defaults: map[domain.AgentAccountProvider]string{},
		bindings: map[domain.SessionID]string{"session": "a"},
	}
	reads := 0
	provider := &handoffLimitsProvider{
		fakeClaude: &fakeClaude{
			signedInAs: map[string]string{"": "a@example.com", "/a": "a@example.com", "/b": "b@example.com"},
			failing:    map[string]bool{},
		},
		used:     map[string]float64{"": 100, "/a": 100, "/b": 100},
		onLimits: func() { reads++ },
	}
	svc := New(store, []ports.AgentAccountProviderCLI{provider}, t.TempDir(), nil, nil)
	ctx := context.Background()
	before := time.Now()
	outlook, err := svc.HandoffOutlook(ctx, "session", domain.HarnessClaudeCode, "claude-sonnet-5", nil, nil, limitrecovery.LookAge)
	if err != nil || outlook.Target != "" || outlook.Unknown || outlook.NextRoom == nil ||
		outlook.NextRoom.Before(before.Add(2*time.Hour-time.Minute)) || outlook.NextRoom.After(time.Now().Add(2*time.Hour)) {
		t.Fatalf("outlook = %+v, %v; want no target and b's 5h reset in two hours", outlook, err)
	}
	first := reads
	if _, err := svc.HandoffOutlook(ctx, "session", domain.HarnessClaudeCode, "claude-sonnet-5", nil, nil, limitrecovery.LookAge); err != nil || reads != first {
		t.Fatalf("a second look read %d more times, %v; want the shared reading", reads-first, err)
	}
	if _, err := svc.HandoffOutlook(ctx, "session", domain.HarnessClaudeCode, "claude-sonnet-5", nil, nil, 0); err != nil || reads == first {
		t.Fatalf("maxAge 0 reused a reading: %v", err)
	}
	provider.failing["/b"] = true
	outlook, err = svc.HandoffOutlook(ctx, "session", domain.HarnessClaudeCode, "claude-sonnet-5", nil, nil, 0)
	if err != nil || outlook.Target != "" || !outlook.Unknown {
		t.Fatalf("a failed read: %+v, %v; want unknown usage", outlook, err)
	}
}
