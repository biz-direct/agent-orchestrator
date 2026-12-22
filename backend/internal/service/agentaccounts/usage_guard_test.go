package agentaccounts

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// The default Codex account is used up: a start on it names the account with
// usage left; a start on that one, or on an account whose usage is unknown,
// goes ahead.
func TestStartUsageNamesTheAccountWithUsageLeft(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reset := now.Add(26 * time.Hour)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "")
	root := t.TempDir()
	p := domain.AgentAccountProviderCodex
	store := &memStore{
		accounts: []domain.AgentAccount{
			{ID: "work", Provider: p, Home: root + "/work", Kind: domain.AgentAccountKindSubscription, Email: "work@example.test"},
			{ID: "spare", Provider: p, Home: root + "/spare", Kind: domain.AgentAccountKindSubscription, Email: "spare@example.test"},
			{ID: "unknown", Provider: p, Home: root + "/unknown", Kind: domain.AgentAccountKindSubscription},
		},
		defaults: map[domain.AgentAccountProvider]string{p: "work"}, bindings: map[domain.SessionID]string{},
	}
	svc := New(store, []ports.AgentAccountProviderCLI{&fakeCodex{}}, root, nil, nil)
	svc.now = func() time.Time { return now }
	observe := func(used float64) *reading {
		return &reading{identity: domain.AgentAccountIdentityCheck{SignedIn: true, LoggedIn: true}, at: now,
			limits: &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
				{ID: "codex:Weekly", Label: "Weekly", UsedPercent: used, ResetsAt: &reset, DurationMinutes: 7 * 24 * 60},
			}}}
	}
	svc.readings["work"], svc.readings["spare"] = observe(100), observe(30)
	svc.readings["unknown"] = &reading{identity: domain.AgentAccountIdentityCheck{SignedIn: true, LoggedIn: true}, at: now}
	in := StartUsageInput{Harness: domain.HarnessCodex, DataDir: t.TempDir(),
		LiveWorkers: func(context.Context, domain.AgentHarness) (map[string]int, error) {
			return map[string]int{"spare": 1}, nil
		}}

	exhausted, err := svc.StartUsage(t.Context(), in)
	if err != nil || exhausted == nil {
		t.Fatalf("StartUsage = %+v, %v; want the used-up default refused", exhausted, err)
	}
	if exhausted.Account.AccountID != "work" || exhausted.Account.AccountName != "work@example.test" || exhausted.AllExhausted ||
		len(exhausted.Alternatives) == 0 || exhausted.Alternatives[0].AccountID != "spare" || exhausted.Alternatives[0].LiveWorkers != 1 {
		t.Fatalf("exhausted = %+v", exhausted)
	}

	for _, id := range []string{"spare", "unknown"} {
		in.AccountID = id
		if exhausted, err := svc.StartUsage(t.Context(), in); err != nil || exhausted != nil {
			t.Fatalf("%s: StartUsage = %+v, %v; want it to go ahead", id, exhausted, err)
		}
	}

	// A project on an API key does not run on a subscription account at all.
	in.AccountID = "work"
	in.ProjectEnv = map[string]string{"OPENAI_API_KEY": "fixture-key"}
	if exhausted, err := svc.StartUsage(t.Context(), in); err != nil || exhausted != nil {
		t.Fatalf("API key project: StartUsage = %+v, %v", exhausted, err)
	}
}
