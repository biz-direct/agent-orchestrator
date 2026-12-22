package agentaccounts

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

func TestWorkerRoutingSkipsAccountThatSignedOutSinceItsReading(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	dir := filepath.Join(root, ".ao")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "routing.yaml"), []byte("version: 1\ncategories: [{id: general, choices: [{harness: claude-code, model: opus}]}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(5 * time.Hour)
	p := domain.AgentAccountProviderClaude
	harness := domain.HarnessClaudeCode
	goneHome, readyHome := t.TempDir(), t.TempDir()
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	store := &memStore{
		accounts: []domain.AgentAccount{
			{ID: "gone", Provider: p, Home: goneHome, Email: "gone@example.test"},
			{ID: "ready", Provider: p, Home: readyHome, Email: "ready@example.test"},
		},
		defaults: map[domain.AgentAccountProvider]string{p: "gone"}, bindings: make(map[domain.SessionID]string),
	}
	provider := &fakeClaude{signedInAs: map[string]string{readyHome: "ready@example.test"}}
	svc := New(store, []ports.AgentAccountProviderCLI{provider}, root, nil, nil)
	svc.now = func() time.Time { return now }
	svc.readings[domain.DeviceAgentAccountID(p)] = &reading{at: now}
	svc.readings["gone"] = &reading{at: now.Add(-freshFor - time.Second), identity: domain.AgentAccountIdentityCheck{SignedIn: true, LoggedIn: true}}
	svc.readings["ready"] = &reading{at: now, identity: domain.AgentAccountIdentityCheck{SignedIn: true, LoggedIn: true}, limits: &domain.AgentAccountLimits{
		FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{{UsedPercent: 75, ResetsAt: &reset, DurationMinutes: 300}},
	}}
	sources := smartrouting.PreviewSources{
		Now: now,
		Catalog: func(context.Context, domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
			return ports.AgentModelCatalog{AgentID: string(harness), Models: []ports.AgentModelInfo{{ID: "opus"}}}, true, nil
		},
		Accounts: func(ctx context.Context, harness domain.AgentHarness) ([]smartrouting.RoutingAccount, string, error) {
			return svc.SavedWorkerRoutingAccounts(ctx, harness, nil, root)
		},
	}
	preview, err := smartrouting.Preview(ctx, root, smartrouting.PreviewInput{}, sources)
	if err != nil || preview.Candidate == nil || preview.Candidate.AccountID != "gone" || provider.wasChecked(goneHome) {
		t.Fatalf("preview = %+v (%v), want stale account eligible with no live check", preview, err)
	}
	sources.ValidateAccount = svc.ValidateAccount
	decision, err := smartrouting.Preview(ctx, root, smartrouting.PreviewInput{}, sources)
	if err != nil || decision.Candidate == nil || decision.Candidate.AccountID != "ready" || !provider.wasChecked(goneHome) {
		t.Fatalf("launch decision = %+v (%v), want signed-in account after checking stale login", decision, err)
	}
	if err := svc.BindSession(ctx, "worker", harness, decision.Candidate.AccountID); err != nil || store.bindings["worker"] != "ready" {
		t.Fatalf("bind = %v (%v), want ready account", store.bindings, err)
	}
}

func TestSavedRoutingQuotaReadsOnlyFreshDefaultSubscription(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	t.Setenv("CODEX_HOME", t.TempDir())
	for _, provider := range []ports.AgentAccountProviderCLI{&fakeClaude{}, &fakeCodex{}} {
		p := provider.Provider()
		t.Run(string(p), func(t *testing.T) {
			harness, _ := domain.AgentHarnessFor(p)
			root := t.TempDir()
			store := &memStore{
				accounts: []domain.AgentAccount{
					{ID: "default", Provider: p, Home: root + "/default", Kind: domain.AgentAccountKindSubscription},
					{ID: "alternate", Provider: p, Home: root + "/alternate", Kind: domain.AgentAccountKindSubscription},
				},
				defaults: map[domain.AgentAccountProvider]string{p: "default"},
			}
			svc := New(store, []ports.AgentAccountProviderCLI{provider}, root, nil, nil)
			svc.now = func() time.Time { return now }
			observe := func(used float64) *reading {
				return &reading{
					identity: domain.AgentAccountIdentityCheck{SignedIn: true, LoggedIn: true}, at: now,
					limits: &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
						{UsedPercent: used, ResetsAt: &reset, DurationMinutes: 300},
					}},
				}
			}
			svc.readings["default"], svc.readings["alternate"] = observe(96), observe(1)
			data := t.TempDir()
			if limits, why := svc.SavedRoutingQuota(t.Context(), harness, nil, data); limits == nil ||
				limits.Windows[0].UsedPercent != 96 || why != "" {
				t.Fatalf("default quota = %+v, %q", limits, why)
			}
			svc.readings["default"].limits.FetchedAt = now.Add(-freshFor - time.Second)
			if limits, why := svc.SavedRoutingQuota(t.Context(), harness, nil, data); limits == nil || !limits.RoutingStale || why != "" {
				t.Fatalf("stale quota = %+v, %q", limits, why)
			}
			delete(svc.readings, "default")
			if limits, why := svc.SavedRoutingQuota(t.Context(), harness, nil, data); limits == nil || limits.RoutingAccountID != "default" || !limits.FetchedAt.IsZero() || why != "" {
				t.Fatalf("no default reading used another account's quota: %+v, %q", limits, why)
			}
			svc.readings["default"] = observe(96)
			homeKey := map[domain.AgentAccountProvider]string{
				domain.AgentAccountProviderClaude: "CLAUDE_CONFIG_DIR",
				domain.AgentAccountProviderCodex:  "CODEX_HOME",
			}[p]
			homeOverride := map[string]string{homeKey: root + "/project-home"}
			if limits, why := svc.SavedRoutingQuota(t.Context(), harness, homeOverride, data); limits == nil || why != "" {
				t.Errorf("saved account should replace the project's home override: %+v, %q", limits, why)
			}
			delete(store.defaults, p)
			if limits, why := svc.SavedRoutingQuota(t.Context(), harness, homeOverride, data); limits != nil || !strings.Contains(why, "project configuration") {
				t.Errorf("device account should respect the project's home override: %+v, %q", limits, why)
			}
			store.defaults[p] = "default"
			key := map[domain.AgentAccountProvider]string{
				domain.AgentAccountProviderClaude: "ANTHROPIC_API_KEY",
				domain.AgentAccountProviderCodex:  "OPENAI_API_KEY",
			}[p]
			if limits, why := svc.SavedRoutingQuota(t.Context(), harness, map[string]string{key: "fixture-key"}, data); limits != nil ||
				!strings.Contains(why, "project configuration") || strings.Contains(why, "fixture-key") {
				t.Fatalf("project override quota = %+v, %q", limits, why)
			}
			store.accounts[0].Kind = domain.AgentAccountKindMetered
			if limits, why := svc.SavedRoutingQuota(t.Context(), harness, nil, data); limits != nil || !strings.Contains(why, "per token") {
				t.Fatalf("metered quota = %+v, %q", limits, why)
			}
			switch f := provider.(type) {
			case *fakeClaude:
				if len(f.checked) != 0 {
					t.Fatal("routing probed Claude")
				}
			case *fakeCodex:
				if len(f.checked) != 0 {
					t.Fatal("routing probed Codex")
				}
			}
		})
	}
}

func TestSavedReviewerRoutingQuotaUsesTheDeviceLogin(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("CODEX_HOME", t.TempDir())
	now := time.Now()
	reset := now.Add(time.Hour)
	p := domain.AgentAccountProviderCodex
	svc := New(&memStore{
		accounts: []domain.AgentAccount{{ID: "saved", Provider: p, Home: t.TempDir(), Kind: domain.AgentAccountKindSubscription}},
		defaults: map[domain.AgentAccountProvider]string{p: "saved"},
	}, []ports.AgentAccountProviderCLI{&fakeCodex{}}, dataDir, nil, nil)
	svc.now = func() time.Time { return now }
	observe := func(used float64, subscription bool) *reading {
		return &reading{
			at: now, identity: domain.AgentAccountIdentityCheck{LoggedIn: true, SignedIn: subscription},
			limits: &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{{UsedPercent: used, ResetsAt: &reset}}},
		}
	}
	svc.readings["saved"] = observe(1, true)
	deviceID := domain.DeviceAgentAccountID(p)
	svc.readings[deviceID] = observe(96, true)
	limits, why := svc.SavedReviewerRoutingQuota(t.Context(), domain.HarnessCodex, nil, dataDir)
	if limits == nil || limits.Windows[0].UsedPercent != 96 || why != "" {
		t.Fatalf("reviewer quota = %+v, %q", limits, why)
	}
	stale := observe(100, true)
	stale.at = now.Add(-6 * time.Minute)
	stale.limits.FetchedAt = stale.at
	stale.limits.ExtraUsage = &domain.AgentAccountExtraUsage{Enabled: true}
	svc.readings[deviceID] = stale
	decision := smartrouting.SelectReviewer(t.Context(), []domain.ReviewerRoutingChoice{
		{Harness: domain.ReviewerCodex, Model: "fixture-model"},
	}, 0, func(context.Context, domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
		return ports.AgentModelCatalog{AgentID: "codex", Models: []ports.AgentModelInfo{{ID: "fixture-model"}}}, true, nil
	}, func(ctx context.Context, harness domain.AgentHarness) (*domain.AgentAccountLimits, string) {
		return svc.SavedReviewerRoutingQuota(ctx, harness, nil, dataDir)
	}, func() time.Time { return now }, func(domain.ReviewerHarness) string { return "" })
	// A window last read at 100% stays used up until its reset, however old.
	if decision.Candidate != nil || !strings.Contains(decision.Detail, "exhausted") {
		t.Fatalf("primary reviewer with a stale used-up reading = %+v", decision)
	}
	if len(decision.LogCandidates) != 1 || decision.LogCandidates[0].Freshness != "stale" ||
		len(decision.LogCandidates[0].Windows) != 1 || decision.LogCandidates[0].Windows[0].UsedPercent == nil ||
		*decision.LogCandidates[0].Windows[0].UsedPercent != 100 {
		t.Fatalf("stale reviewer reading lost from audit: %+v", decision.LogCandidates)
	}
	svc.readings[deviceID] = observe(1, false)
	svc.readings[deviceID].at = stale.at
	if limits, why := svc.SavedReviewerRoutingQuota(t.Context(), domain.HarnessCodex, nil, dataDir); limits != nil || why == "" {
		t.Fatalf("metered device login accepted: %+v, %q", limits, why)
	}
	svc.readings[deviceID] = observe(1, true)
	if limits, why := svc.SavedReviewerRoutingQuota(t.Context(), domain.HarnessCodex, map[string]string{"OPENAI_API_KEY": "test-key"}, dataDir); limits != nil || why == "" || strings.Contains(why, "test-key") {
		t.Fatalf("project credential override accepted or disclosed: %+v, %q", limits, why)
	}
}

func TestRoutingLimitSnapshotKeepsTheLastLimitsOfAFailedCheckAsStale(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	last := &domain.AgentAccountLimits{FetchedAt: now.Add(-time.Minute), Windows: []domain.AgentAccountLimitWindow{{UsedPercent: 100, ResetsAt: &reset}}}
	signedIn := domain.AgentAccountIdentityCheck{LoggedIn: true, SignedIn: true}
	for _, tc := range []struct {
		name  string
		r     *reading
		stale bool
		kept  bool
	}{
		{"fresh good check", &reading{at: now, identity: signedIn, limits: last}, false, true},
		{"limits check failed", &reading{at: now, identity: signedIn, limits: last, limitsErr: "timed out"}, true, true},
		{"identity check failed", &reading{at: now, identity: signedIn, limits: last, identityErr: "timed out"}, true, true},
		{"wrong login", &reading{at: now, identity: signedIn, limits: last, mismatch: true}, false, false},
		{"signed out", &reading{at: now, identity: domain.AgentAccountIdentityCheck{LoggedIn: true}, limits: last}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := routingLimitSnapshot(tc.r, "a1", now)
			if got == nil || got.RoutingAccountID != "a1" || (len(got.Windows) == 1) != tc.kept || tc.kept && got.RoutingStale != tc.stale {
				t.Fatalf("snapshot = %+v", got)
			}
		})
	}
}
