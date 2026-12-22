package smartrouting

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestAssessQuotaRequiresFreshApplicableWindows(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	past := now.Add(-time.Second)
	choice := Choice{Harness: domain.HarnessClaudeCode, Model: "claude-opus-5"}
	session := domain.AgentAccountLimitWindow{UsedPercent: 0, ResetsAt: &reset, DurationMinutes: 300}
	weekly := domain.AgentAccountLimitWindow{UsedPercent: 95, ResetsAt: &reset, DurationMinutes: 7 * 24 * 60}
	opus, sonnet := weekly, weekly
	opus.Scope, sonnet.Scope = "opus", "sonnet"
	sonnet.ResetsAt = &past
	expired, incomplete, invalid := session, session, session
	expired.ResetsAt, incomplete.ResetsAt, invalid.UsedPercent = &now, nil, math.NaN()

	for _, tc := range []struct {
		name       string
		windows    []domain.AgentAccountLimitWindow
		age        time.Duration
		incomplete bool
		want       quotaState
		window     string
	}{
		{"verified zero", []domain.AgentAccountLimitWindow{session}, 0, false, quotaHealthy, "session (5h) window"},
		{"weekly", []domain.AgentAccountLimitWindow{session, weekly}, 0, false, quotaConstrained, "weekly window"},
		{"model-specific", []domain.AgentAccountLimitWindow{session, opus}, 0, false, quotaConstrained, "model-specific weekly window"},
		{"irrelevant expired scope", []domain.AgentAccountLimitWindow{session, sonnet}, 0, false, quotaHealthy, "session (5h) window"},
		{"no account-wide observation", []domain.AgentAccountLimitWindow{opus}, 0, false, quotaUnknown, ""},
		{"empty", nil, 0, false, quotaUnknown, ""},
		{"stale", []domain.AgentAccountLimitWindow{weekly}, 6 * time.Minute, false, quotaUnknown, ""},
		{"future", []domain.AgentAccountLimitWindow{weekly}, -time.Second, false, quotaUnknown, ""},
		{"expired", []domain.AgentAccountLimitWindow{expired, weekly}, 0, false, quotaUnknown, ""},
		{"missing reset", []domain.AgentAccountLimitWindow{incomplete}, 0, false, quotaUnknown, ""},
		{"invalid usage", []domain.AgentAccountLimitWindow{invalid}, 0, false, quotaUnknown, ""},
		{"incomplete", []domain.AgentAccountLimitWindow{weekly}, 0, true, quotaUnknown, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := domain.AgentAccountLimits{Windows: tc.windows, FetchedAt: now.Add(-tc.age), Incomplete: tc.incomplete}
			got := assessQuota(&limits, choice, now)
			if got.state != tc.want || got.window != tc.window {
				t.Fatalf("quota = %+v, want state %v and %q", got, tc.want, tc.window)
			}
		})
	}
}

func TestAssessQuotaHonorsFreshCodexExhaustion(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	choice := Choice{Harness: domain.HarnessCodex, Model: "gpt-5.3-codex"}
	for _, tc := range []struct {
		name, scope, window string
		at, reset           time.Time
		used                float64
		want                quotaState
		oldSessionWindow    bool
	}{
		{"reported overall exhaustion", "", "account-wide subscription limit", now, reset, 42, quotaConstrained, false},
		{"reported active weekly exhaustion", "", "weekly window", now, reset, 100, quotaConstrained, false},
		{"expired window does not clear a current same-scope limit", "", "account-wide subscription limit", now, reset, 42, quotaConstrained, true},
		// A known 0% left stays 0% until its reset, however old the reading.
		{"stale report", "", "weekly window", now.Add(-6 * time.Minute), reset, 100, quotaConstrained, false},
		{"stale report with room", "", "", now.Add(-6 * time.Minute), reset, 90, quotaUnknown, false},
		{"exhausted window reset", "", "", now, now, 100, quotaUnknown, false},
		{"different model exhausted", "spark", "", now, reset, 100, quotaUnknown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := domain.AgentAccountLimits{
				FetchedAt: tc.at, Incomplete: true, ReachedScopes: []string{tc.scope},
				Windows: []domain.AgentAccountLimitWindow{{Scope: tc.scope, UsedPercent: tc.used, ResetsAt: &tc.reset, DurationMinutes: 7 * 24 * 60}},
			}
			if tc.oldSessionWindow {
				limits.Windows = append(limits.Windows, domain.AgentAccountLimitWindow{UsedPercent: 100, ResetsAt: &now, DurationMinutes: 300})
			}
			got := assessQuota(&limits, choice, now)
			if got.state != tc.want || got.window != tc.window {
				t.Fatalf("quota = %+v, want state %v and %q", got, tc.want, tc.window)
			}
		})
	}
}

func TestPreviewGeneralFallsBackOnlyToAHealthyDefault(t *testing.T) {
	root := t.TempDir()
	writePolicy(t, root, samplePolicy)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	for _, tc := range []struct {
		name, category, unavailable, want string
		used                              float64
		unknown                           bool
	}{
		{"missing catalog with healthy default", "", "", "project_defaults", 20, false},
		{"specialty cannot use the default", "visual-ui", "", "no_eligible_choice", 20, false},
		{"per-token default", "", "bills per token", "no_eligible_choice", 20, false},
		{"constrained default", "", "", "no_eligible_choice", 96, false},
		{"unknown default quota", "", "", "no_eligible_choice", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Preview(t.Context(), root, PreviewInput{Category: tc.category}, PreviewSources{
				Now: now, WorkerDefault: func(context.Context) Choice { return Choice{Harness: domain.HarnessClaudeCode, Model: "opus"} },
				Quota: func(context.Context, domain.AgentHarness) (*domain.AgentAccountLimits, string) {
					if tc.unknown {
						return nil, ""
					}
					return &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
						{UsedPercent: tc.used, ResetsAt: &reset, DurationMinutes: 300},
					}}, tc.unavailable
				},
			})
			if err != nil || got.Reason != tc.want || got.Candidate != nil {
				t.Fatalf("decision = %+v, err = %v; want %s and no override", got, err, tc.want)
			}
		})
	}
}

func TestPreviewUsesSubscriptionHeadroomWithoutRankingPlanSizes(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	choices := []Choice{
		{Harness: domain.HarnessCodex, Model: "sol"},
		{Harness: domain.HarnessClaudeCode, Model: "opus"},
		{Harness: domain.HarnessClaudeCode, Model: "sonnet"},
	}
	catalog := func(_ context.Context, h domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
		out := ports.AgentModelCatalog{AgentID: string(h)}
		for _, c := range choices {
			if c.Harness == h {
				out.Models = append(out.Models, ports.AgentModelInfo{ID: c.Model})
			}
		}
		return out, true, nil
	}
	for _, tc := range []struct {
		name, model, reason, detail string
		codex                       float64
		codexUnknown, claudeUnknown bool
		codexReached, perToken      bool
	}{
		{"healthy preferred", "sol", "approved_choice", "verified headroom", 90, false, false, false, false},
		{"configured alternate order", "opus", "subscription_headroom", "session (5h) window", 95, false, false, false, false},
		{"unknown preferred", "sol", "approved_choice", "quota is unknown", 100, true, false, false, false},
		{"unknown alternate", "sol", "approved_choice", "No approved alternative", 98, false, true, false, false},
		{"explicit Codex exhaustion", "opus", "subscription_headroom", "account-wide subscription limit", 42, false, false, true, false},
		{"per-token default ineligible", "opus", "approved_choice", "bills per token", 0, false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sources := PreviewSources{Now: now, Catalog: catalog, Quota: func(_ context.Context, h domain.AgentHarness) (*domain.AgentAccountLimits, string) {
				window := domain.AgentAccountLimitWindow{ResetsAt: &reset, DurationMinutes: 300}
				limits := domain.AgentAccountLimits{FetchedAt: now}
				if h == domain.HarnessCodex {
					if tc.perToken {
						return nil, "default account bills per token"
					}
					if tc.codexUnknown {
						return nil, ""
					}
					window.UsedPercent = tc.codex
					limits.Windows = []domain.AgentAccountLimitWindow{window}
					if tc.codexReached {
						limits.Incomplete = true
						limits.ReachedScopes = []string{""}
					}
				} else {
					if tc.claudeUnknown {
						return nil, ""
					}
					limits.Windows = []domain.AgentAccountLimitWindow{window, {
						UsedPercent: 90, ResetsAt: &reset, DurationMinutes: 7 * 24 * 60, Scope: "opus",
					}}
				}
				return &limits, ""
			}}
			got, err := previewChoices(t.Context(), PreviewResult{Category: General}, choices, false, sources)
			model := ""
			if got.Candidate != nil {
				model = got.Candidate.Model
			}
			if err != nil || model != tc.model || got.Reason != tc.reason || !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("preview = %+v, candidate = %+v, error = %v", got, got.Candidate, err)
			}
		})
	}
}

func TestPreviewDoesNotRecommendPaidClaudeOverage(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	choices := []Choice{
		{Harness: domain.HarnessClaudeCode, Model: "opus"},
		{Harness: domain.HarnessCodex, Model: "sol"},
	}
	sources := PreviewSources{
		Now: now,
		Catalog: func(_ context.Context, h domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
			catalog := ports.AgentModelCatalog{AgentID: string(h)}
			for _, choice := range choices {
				if choice.Harness == h {
					catalog.Models = append(catalog.Models, ports.AgentModelInfo{ID: choice.Model})
				}
			}
			return catalog, true, nil
		},
		Quota: func(_ context.Context, h domain.AgentHarness) (*domain.AgentAccountLimits, string) {
			if h == domain.HarnessClaudeCode {
				return &domain.AgentAccountLimits{
					FetchedAt:  now,
					ExtraUsage: &domain.AgentAccountExtraUsage{Enabled: true},
					Windows:    []domain.AgentAccountLimitWindow{{UsedPercent: 100, ResetsAt: &reset, DurationMinutes: 300}},
				}, ""
			}
			return nil, ""
		},
	}
	got, err := previewChoices(t.Context(), PreviewResult{Category: General}, choices, false, sources)
	if err != nil || got.Candidate != nil || got.Reason != "no_eligible_choice" || !strings.Contains(got.Detail, "paid overage") {
		t.Fatalf("preview = %+v, candidate = %+v, error = %v", got, got.Candidate, err)
	}
}

func TestBalancedWorkerStartsFollowHeadroomPerAccount(t *testing.T) {
	root := t.TempDir()
	const policy = "version: 1\ncategories: [{id: general, choices: [{harness: codex, model: sol}]}]\n"
	writePolicy(t, root, policy)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(5 * time.Hour)
	accounts := []RoutingAccount{
		{ID: "small", Limits: &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
			{UsedPercent: 75, ResetsAt: &reset, DurationMinutes: 300},
		}}},
		{ID: "large", Limits: &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
			{UsedPercent: 25, ResetsAt: &reset, DurationMinutes: 300},
		}}},
	}
	sources := PreviewSources{
		Now: now,
		Catalog: func(context.Context, domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
			return ports.AgentModelCatalog{AgentID: "codex", Models: []ports.AgentModelInfo{{ID: "sol"}}}, true, nil
		},
		Accounts: func(context.Context, domain.AgentHarness) ([]RoutingAccount, string, error) {
			return accounts, "", nil
		},
	}
	for i, want := range []string{"large", "large", "small", "large", "large", "large", "small", "large"} {
		got, err := Preview(t.Context(), root, PreviewInput{}, sources)
		if err != nil || got.Candidate == nil || got.Candidate.AccountID != want || got.Reason != "balanced_choice" {
			t.Fatalf("start %d: got %+v (%v), want %s", i, got, err, want)
		}
		if len(got.Candidates) != 2 || got.Candidates[0].Weight != 0.25/float64(1+accounts[0].LiveWorkers) ||
			got.Candidates[1].Weight != 0.75/float64(1+accounts[1].LiveWorkers) {
			t.Fatalf("start %d weights: %+v", i, got.Candidates)
		}
		for j := range accounts {
			if accounts[j].ID == got.Candidate.AccountID {
				accounts[j].LiveWorkers++
			}
		}
	}
	accounts[1].Limits.ReachedScopes = []string{""}
	accounts[0].Limits.FetchedAt = now.Add(-domain.AgentAccountReadingTTL - time.Second)
	got, err := Preview(t.Context(), root, PreviewInput{}, sources)
	if err != nil || got.Candidate == nil || got.Candidate.AccountID != "small" || len(got.Candidates) != 2 ||
		got.Candidates[0].RemainingPercent != nil || got.Candidates[1].Weight != 0 {
		t.Fatalf("fresh exhaustion versus an unknown reading: %+v (%v)", got, err)
	}
	writePolicy(t, root, strings.Replace(policy, "id: general,", "id: general, selection: ordered,", 1))
	sources.Accounts = func(context.Context, domain.AgentHarness) ([]RoutingAccount, string, error) {
		t.Fatal("ordered selection read alternate accounts")
		return nil, "", nil
	}
	got, err = Preview(t.Context(), root, PreviewInput{}, sources)
	if err != nil || got.Reason != "approved_choice" || got.Candidate == nil || got.Candidate.AccountID != "" {
		t.Fatalf("ordered decision = %+v (%v)", got, err)
	}
}

func TestBalancedWorkerStartsAcrossHarnessesUseFirstEligibleModel(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(5 * time.Hour)
	claude, codex := domain.HarnessClaudeCode, domain.HarnessCodex
	accounts := map[domain.AgentHarness][]RoutingAccount{
		claude: {{ID: "claude", Limits: &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
			{UsedPercent: 10, ResetsAt: &reset, DurationMinutes: 300},
			{UsedPercent: 75, ResetsAt: &reset, DurationMinutes: 300, Scope: "opus"},
		}}}},
		codex: {{ID: "codex", Limits: &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
			{UsedPercent: 25, ResetsAt: &reset, DurationMinutes: 300},
		}}}},
	}
	choices := []Choice{{Harness: claude, Model: "opus"}, {Harness: codex, Model: "sol"}, {Harness: claude, Model: "sonnet"}}
	models := map[domain.AgentHarness][]ports.AgentModelInfo{claude: {{ID: "opus"}, {ID: "sonnet"}}, codex: {{ID: "sol"}}}
	sources := PreviewSources{
		Now: now,
		Catalog: func(_ context.Context, harness domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
			return ports.AgentModelCatalog{AgentID: string(harness), Models: models[harness]}, true, nil
		},
		Accounts: func(_ context.Context, harness domain.AgentHarness) ([]RoutingAccount, string, error) {
			return accounts[harness], "", nil
		},
	}
	for i, want := range []domain.AgentHarness{codex, codex, claude, codex, codex, codex, claude, codex} {
		got, err := balanceChoices(t.Context(), PreviewResult{}, choices, false, sources)
		if err != nil || got.Candidate == nil || got.Candidate.Harness != want {
			t.Fatalf("start %d = %+v (%v), want %s", i, got, err, want)
		}
		if len(got.Candidates) != 2 || got.Candidates[0].Model != "opus" || got.Candidates[0].Weight != 0.25/float64(1+accounts[claude][0].LiveWorkers) ||
			got.Candidates[1].Model != "sol" || got.Candidates[1].Weight != 0.75/float64(1+accounts[codex][0].LiveWorkers) {
			t.Fatalf("start %d candidate weights = %+v", i, got.Candidates)
		}
		accounts[want][0].LiveWorkers++
	}
	accounts[claude][0].Limits.Windows[1].UsedPercent = 100
	got, err := balanceChoices(t.Context(), PreviewResult{}, choices, false, sources)
	if err != nil || len(got.Candidates) != 2 || got.Candidate == nil || got.Candidate.Harness != claude || got.Candidate.Model != "sonnet" {
		t.Fatalf("exhausted first Claude model = %+v (%v), want Sonnet on the same account", got, err)
	}
}

func TestBalancedQuotaUsesConstrainingApplicableWindow(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reset := now.Add(5 * time.Hour)
	weeklyReset := now.Add(84 * time.Hour)
	limits := domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
		{UsedPercent: 20, ResetsAt: &reset, DurationMinutes: 300},
		{UsedPercent: 75, ResetsAt: &weeklyReset, DurationMinutes: 7 * 24 * 60, Scope: "opus"},
		{UsedPercent: 100, ResetsAt: &weeklyReset, DurationMinutes: 7 * 24 * 60, Scope: "sonnet"},
	}}
	choice := Choice{Harness: domain.HarnessClaudeCode, Model: "claude-opus"}
	account := RoutingAccount{ID: "account", Limits: &limits, LiveWorkers: 1}
	usage := balanceUsage(choice, account, now)
	// The weekly Opus window is half-way through its week with a quarter left:
	// pace 0.5, the lowest, over two (one live worker).
	if usage.Weight != 0.25 || usage.RemainingPercent == nil || *usage.RemainingPercent != 25 ||
		usage.Window != "model-specific weekly window" || !weeklyReset.Equal(*usage.ResetsAt) {
		t.Fatalf("limiting window = %+v", usage)
	}
	limits.ReachedScopes = []string{"opus"}
	if got := balanceUsage(choice, account, now); got.Weight != 0 || got.RemainingPercent == nil || *got.RemainingPercent != 0 {
		t.Fatalf("verified exhaustion = %+v", got)
	}
	limits.FetchedAt = now.Add(-domain.AgentAccountReadingTTL - time.Nanosecond)
	if got := balanceUsage(choice, account, now); got.Weight != 0.25 || got.RemainingPercent != nil {
		t.Fatalf("stale exhaustion = %+v", got)
	}
	account.Limits = nil
	if got := balanceUsage(choice, account, now); got.Weight != 0.25 || got.RemainingPercent != nil {
		t.Fatalf("unknown usage = %+v", got)
	}
}
