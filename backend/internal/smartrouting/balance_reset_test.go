package smartrouting

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const (
	fiveHours = 5 * 60
	oneWeek   = 7 * 24 * 60
)

var resetTestNow = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// window is a usage window used percent full that resets in after.
func window(used float64, after time.Duration, minutes int) domain.AgentAccountLimitWindow {
	reset := resetTestNow.Add(after)
	return domain.AgentAccountLimitWindow{UsedPercent: used, ResetsAt: &reset, DurationMinutes: minutes}
}

func freshLimits(windows ...domain.AgentAccountLimitWindow) *domain.AgentAccountLimits {
	return &domain.AgentAccountLimits{FetchedAt: resetTestNow, Windows: windows}
}

func near(got, want float64) bool { return math.Abs(got-want) < 1e-3 }

func TestBalanceUsageScoresEveryWindowAgainstItsReset(t *testing.T) {
	codex := Choice{Harness: domain.HarnessCodex, Model: "sol"}
	claude := Choice{Harness: domain.HarnessClaudeCode, Model: "opus"}
	unused := domain.AgentAccountLimitWindow{UsedPercent: 0, DurationMinutes: fiveHours}
	for _, tc := range []struct {
		name      string
		choice    Choice
		account   RoutingAccount
		weight    float64
		remaining float64 // -1: unknown
		window    string
		reserve   bool
		planSize  float64
	}{
		{
			// 40% left but only 15 minutes before it refills: pace caps at 2;
			// the weekly window (80% left, half the week to go) limits at 1.6.
			name: "5h window about to reset", choice: codex,
			account: RoutingAccount{Limits: freshLimits(window(60, 15*time.Minute, fiveHours), window(20, 84*time.Hour, oneWeek))},
			weight:  1.6, remaining: 80, window: "weekly window",
		},
		{
			name: "same room early in its window", choice: codex,
			account: RoutingAccount{Limits: freshLimits(window(10, 270*time.Minute, fiveHours), window(20, 84*time.Hour, oneWeek))},
			weight:  1.0, remaining: 90, window: "session (5h) window",
		},
		{
			// 15% of the week left with four days to go: pace 0.2625 however
			// fresh the 5h window is.
			name: "low weekly window with a fresh 5h window", choice: claude,
			account: RoutingAccount{Limits: freshLimits(unused, window(85, 96*time.Hour, oneWeek))},
			weight:  0.2625, remaining: 15, window: "weekly window",
		},
		{
			name: "larger plan counts", choice: claude,
			account: RoutingAccount{Plan: "max", Limits: freshLimits(window(60, 5*time.Hour, fiveHours))},
			weight:  0.4 * math.Sqrt(5), remaining: 40, window: "session (5h) window", planSize: 5,
		},
		{
			name: "unknown plan counts as a base plan", choice: codex,
			account: RoutingAccount{Plan: "pro", Limits: freshLimits(window(40, 5*time.Hour, fiveHours))},
			weight:  0.6, remaining: 60, window: "session (5h) window",
		},
		{
			name: "unused window with no reset is full", choice: claude,
			account: RoutingAccount{Limits: freshLimits(unused, domain.AgentAccountLimitWindow{UsedPercent: 0, DurationMinutes: oneWeek})},
			weight:  1, remaining: 100, window: "session (5h) window",
		},
		{
			// The reading still shows the old window, but its reset has passed.
			name: "just-reset window is full", choice: codex,
			account: RoutingAccount{Limits: freshLimits(window(97, -time.Minute, fiveHours), window(30, 84*time.Hour, oneWeek))},
			weight:  1, remaining: 100, window: "session (5h) window",
		},
		{
			name: "used window with no reset is unknown", choice: claude,
			account: RoutingAccount{Limits: freshLimits(domain.AgentAccountLimitWindow{UsedPercent: 30, DurationMinutes: fiveHours})},
			weight:  0.5, remaining: -1,
		},
		{
			name: "no reading is unknown", choice: codex, account: RoutingAccount{LiveWorkers: 1},
			weight: 0.25, remaining: -1,
		},
		{
			name: "incomplete reading is unknown", choice: codex,
			account: RoutingAccount{Limits: &domain.AgentAccountLimits{FetchedAt: resetTestNow, Incomplete: true, Windows: []domain.AgentAccountLimitWindow{window(10, time.Hour, fiveHours)}}},
			weight:  0.5, remaining: -1,
		},
		{
			// 8% left, refilling in three minutes: still held back.
			name: "nearly empty account is in reserve however soon it resets", choice: codex,
			account: RoutingAccount{Limits: freshLimits(window(92, 3*time.Minute, fiveHours), window(20, 84*time.Hour, oneWeek))},
			weight:  1.6, remaining: 8, window: "session (5h) window", reserve: true,
		},
		{
			name: "used-up window weighs nothing", choice: codex,
			account: RoutingAccount{Plan: "team", Limits: freshLimits(window(100, 90*time.Minute, fiveHours), window(60, 84*time.Hour, oneWeek))},
			weight:  0, remaining: 0, window: "session (5h) window",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := balanceUsage(tc.choice, tc.account, resetTestNow)
			if !near(got.Weight, tc.weight) || got.Window != tc.window || got.Reserve != tc.reserve || got.PlanSize != tc.planSize {
				t.Fatalf("usage = %+v, want weight %v window %q reserve %v plan %v", got, tc.weight, tc.window, tc.reserve, tc.planSize)
			}
			if tc.remaining < 0 && got.RemainingPercent != nil || tc.remaining >= 0 && (got.RemainingPercent == nil || !near(*got.RemainingPercent, tc.remaining)) {
				t.Fatalf("remaining = %v, want %v", got.RemainingPercent, tc.remaining)
			}
		})
	}
}

func TestBalanceUsageUsedUpNamesTheWindowThatResetsLast(t *testing.T) {
	codex := Choice{Harness: domain.HarnessCodex, Model: "sol"}
	for _, tc := range []struct {
		name    string
		windows []domain.AgentAccountLimitWindow
		window  string
		after   time.Duration
	}{
		{"5h listed first", []domain.AgentAccountLimitWindow{window(100, time.Hour, fiveHours), window(100, 30*time.Hour, oneWeek)}, "weekly window", 30 * time.Hour},
		{"weekly listed first", []domain.AgentAccountLimitWindow{window(100, 30*time.Hour, oneWeek), window(100, time.Hour, fiveHours)}, "weekly window", 30 * time.Hour},
		{"5h resets last", []domain.AgentAccountLimitWindow{window(100, time.Hour, oneWeek), window(100, 3*time.Hour, fiveHours)}, "session (5h) window", 3 * time.Hour},
		{"only 5h used up", []domain.AgentAccountLimitWindow{window(40, 30*time.Hour, oneWeek), window(100, time.Hour, fiveHours)}, "session (5h) window", time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := balanceUsage(codex, RoutingAccount{Limits: freshLimits(tc.windows...)}, resetTestNow)
			if got.Weight != 0 || got.Window != tc.window || got.ResetsAt == nil || !got.ResetsAt.Equal(resetTestNow.Add(tc.after)) ||
				got.RemainingPercent == nil || *got.RemainingPercent != 0 {
				t.Fatalf("usage = %+v, want %s until it resets in %s", got, tc.window, tc.after)
			}
		})
	}
}

func TestBalanceUsageKeepsAKnownUsedUpWindowUsedUp(t *testing.T) {
	codex := Choice{Harness: domain.HarnessCodex, Model: "sol"}
	old := resetTestNow.Add(-domain.AgentAccountReadingTTL - time.Minute)
	reading := func(at time.Time, routingStale bool, windows ...domain.AgentAccountLimitWindow) *domain.AgentAccountLimits {
		return &domain.AgentAccountLimits{FetchedAt: at, RoutingStale: routingStale, Windows: windows}
	}
	for _, tc := range []struct {
		name   string
		limits *domain.AgentAccountLimits
		weight float64
		window string
	}{
		{"stale 100% stays used up", reading(old, false, window(40, time.Hour, fiveHours), window(100, 30*time.Hour, oneWeek)), 0, "weekly window"},
		{"failed refresh keeps 100% used up", reading(resetTestNow, true, window(100, time.Hour, fiveHours)), 0, "session (5h) window"},
		{"stale window with room is unknown", reading(old, false, window(90, time.Hour, fiveHours)), 0.5, ""},
		{"stale 100% whose reset passed is unknown", reading(old, false, window(100, -time.Minute, fiveHours)), 0.5, ""},
		{"stale 100% for another model is unknown", reading(old, false, domain.AgentAccountLimitWindow{UsedPercent: 100, ResetsAt: ptrTime(resetTestNow.Add(time.Hour)), Scope: "spark"}), 0.5, ""},
		{"reading from the future is unknown", reading(resetTestNow.Add(time.Minute), false, window(100, time.Hour, fiveHours)), 0.5, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := balanceUsage(codex, RoutingAccount{Limits: tc.limits}, resetTestNow)
			if !near(got.Weight, tc.weight) || got.Window != tc.window {
				t.Fatalf("usage = %+v, want weight %v window %q", got, tc.weight, tc.window)
			}
		})
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestCompareUsagePutsReserveLast(t *testing.T) {
	usages := []domain.RouteCandidateUsage{
		{RoutePreviewCandidate: PreviewCandidate{AccountID: "reserve"}, Weight: 1.6, Reserve: true},
		{RoutePreviewCandidate: PreviewCandidate{AccountID: "low"}, Weight: 0.2},
		{RoutePreviewCandidate: PreviewCandidate{AccountID: "unknown"}, Weight: 0.5},
		{RoutePreviewCandidate: PreviewCandidate{AccountID: "tie"}, Weight: 0.5},
	}
	slices.SortStableFunc(usages, CompareUsage)
	var order []string
	for _, u := range usages {
		order = append(order, u.AccountID)
	}
	if strings.Join(order, ",") != "unknown,tie,low,reserve" {
		t.Fatalf("order = %v", order)
	}
}

func TestPlanSizesAndMeteredPlans(t *testing.T) {
	if planSize(domain.AgentAccountProviderClaude, " Max ") != 5 || planSize(domain.AgentAccountProviderClaude, "pro") != 1 ||
		planSize(domain.AgentAccountProviderCodex, "pro") != 1 || planSize(domain.AgentAccountProviderCodex, "") != 1 {
		t.Fatal("plan sizes changed without a published source")
	}
	if !MeteredPlan("self_serve_business_usage_based") || !MeteredPlan("enterprise_cbp_usage_based") || MeteredPlan("team") || MeteredPlan("") {
		t.Fatal("metered plan detection")
	}
}

// snapshotAccounts is a real mix of five subscriptions, with the windows the
// snapshot did not show filled in: Claude Max 11% of its week left, Claude Pro
// 58% of its 5h window, Codex Pro 0% of its week, Codex Team A 6% and Team B
// 0% of their 5h windows.
func snapshotAccounts(maxWeeklyReset time.Duration) map[domain.AgentHarness][]RoutingAccount {
	return map[domain.AgentHarness][]RoutingAccount{
		domain.HarnessClaudeCode: {
			{ID: "claude-max", Name: "Claude Max", Plan: "max", Limits: freshLimits(window(20, 2*time.Hour, fiveHours), window(89, maxWeeklyReset, oneWeek))},
			{ID: "claude-pro", Name: "Claude Pro", Plan: "pro", Limits: freshLimits(window(42, 150*time.Minute, fiveHours), window(30, 96*time.Hour, oneWeek))},
		},
		domain.HarnessCodex: {
			{ID: "codex-pro", Name: "Codex Pro", Plan: "pro", Limits: freshLimits(window(10, 3*time.Hour, fiveHours), window(100, 48*time.Hour, oneWeek))},
			{ID: "team-a", Name: "Codex Team A", Plan: "team", Limits: freshLimits(window(94, time.Hour, fiveHours), window(50, 84*time.Hour, oneWeek))},
			{ID: "team-b", Name: "Codex Team B", Plan: "team", Limits: freshLimits(window(100, 90*time.Minute, fiveHours), window(40, 100*time.Hour, oneWeek))},
		},
	}
}

func snapshotSources(accounts map[domain.AgentHarness][]RoutingAccount) PreviewSources {
	models := map[domain.AgentHarness][]ports.AgentModelInfo{
		domain.HarnessClaudeCode: {{ID: "opus"}}, domain.HarnessCodex: {{ID: "sol"}},
	}
	return PreviewSources{
		Now: resetTestNow,
		Catalog: func(_ context.Context, h domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
			return ports.AgentModelCatalog{AgentID: string(h), Models: models[h]}, true, nil
		},
		Accounts: func(_ context.Context, h domain.AgentHarness) ([]RoutingAccount, string, error) {
			return accounts[h], "", nil
		},
	}
}

func startInARow(t *testing.T, choices []Choice, accounts map[domain.AgentHarness][]RoutingAccount, want []string) {
	t.Helper()
	sources := snapshotSources(accounts)
	for i, wantID := range want {
		got, err := balanceChoices(t.Context(), PreviewResult{}, choices, false, sources)
		if err != nil || got.Candidate == nil || got.Candidate.AccountID != wantID {
			t.Fatalf("start %d = %+v (%v), want %s", i+1, got, err, wantID)
		}
		for _, list := range accounts {
			for j := range list {
				if list[j].ID == wantID {
					list[j].LiveWorkers++
				}
			}
		}
	}
}

func TestSnapshotStartsInARowSpreadAcrossAccounts(t *testing.T) {
	choices := []Choice{{Harness: domain.HarnessClaudeCode, Model: "opus"}, {Harness: domain.HarnessCodex, Model: "sol"}}
	accounts := snapshotAccounts(72 * time.Hour)
	got, err := balanceChoices(t.Context(), PreviewResult{}, choices, false, snapshotSources(accounts))
	if err != nil {
		t.Fatal(err)
	}
	weights := map[string]domain.RouteCandidateUsage{}
	for _, c := range got.Candidates {
		weights[c.AccountID] = c
	}
	// Max: weekly 0.11 / (72h of 168h) = 0.257, times √5. Pro: 0.58 / 0.5.
	// Team A: 0.06 / 0.2, held back. Codex Pro and Team B are used up.
	if !near(weights["claude-max"].Weight, 0.11/(72.0/168)*math.Sqrt(5)) || weights["claude-max"].PlanSize != 5 ||
		!near(weights["claude-pro"].Weight, 1.16) || !near(weights["team-a"].Weight, 0.3) || !weights["team-a"].Reserve ||
		weights["codex-pro"].Weight != 0 || weights["team-b"].Weight != 0 {
		t.Fatalf("snapshot weights = %+v", got.Candidates)
	}
	// Pro wins twice (1.16, then 0.58 against Max's 0.574), then Max.
	startInARow(t, choices, accounts, []string{"claude-pro", "claude-pro", "claude-max"})
}

func TestSnapshotMaxWinsWhenItsWeeklyResetIsNear(t *testing.T) {
	choices := []Choice{{Harness: domain.HarnessClaudeCode, Model: "opus"}, {Harness: domain.HarnessCodex, Model: "sol"}}
	// 11% of the week left with 12 hours to go would otherwise expire unused.
	startInARow(t, choices, snapshotAccounts(12*time.Hour), []string{"claude-max"})
}

func TestSnapshotCodexOnlyUsesTheReserveThenNamesTheFirstReset(t *testing.T) {
	choices := []Choice{{Harness: domain.HarnessCodex, Model: "sol"}}
	accounts := snapshotAccounts(72 * time.Hour)
	sources := snapshotSources(accounts)
	got, err := balanceChoices(t.Context(), PreviewResult{}, choices, false, sources)
	if err != nil || got.Candidate == nil || got.Candidate.AccountID != "team-a" || got.Reason != "balanced_choice" ||
		!strings.Contains(got.Detail, "nearly empty") || got.EarliestResetAt != nil {
		t.Fatalf("Codex-only preview = %+v (%v), want Team A from the reserve", got, err)
	}
	accounts[domain.HarnessCodex][1].Limits.Windows[0].UsedPercent = 100
	got, err = balanceChoices(t.Context(), PreviewResult{}, choices, false, sources)
	if err != nil || got.Candidate != nil || got.Reason != "no_eligible_choice" || got.EarliestResetAt == nil ||
		!got.EarliestResetAt.Equal(resetTestNow.Add(time.Hour)) {
		t.Fatalf("all used up = %+v (%v), want the first reset in an hour", got, err)
	}
}

func TestReserveYieldsToAnAccountWithRoom(t *testing.T) {
	choices := []Choice{{Harness: domain.HarnessCodex, Model: "sol"}}
	accounts := map[domain.AgentHarness][]RoutingAccount{domain.HarnessCodex: {
		{ID: "nearly-empty", Limits: freshLimits(window(98, 3*time.Minute, fiveHours))},
		{ID: "healthy", Limits: freshLimits(window(80, 5*time.Hour, fiveHours))},
	}}
	got, err := balanceChoices(t.Context(), PreviewResult{}, choices, false, snapshotSources(accounts))
	if err != nil || got.Candidate == nil || got.Candidate.AccountID != "healthy" || strings.Contains(got.Detail, "nearly empty") {
		t.Fatalf("preview = %+v (%v), want the healthy account", got, err)
	}
}

func TestPreviewScoresReadingsTakenWhileTheAccountsWereRead(t *testing.T) {
	// The account source re-read the account two seconds after the preview's
	// time: scored at Now alone, the reading would look newer than now and
	// read as unknown.
	readAt := resetTestNow.Add(2 * time.Second)
	limits := &domain.AgentAccountLimits{FetchedAt: readAt, Windows: []domain.AgentAccountLimitWindow{window(100, time.Hour, fiveHours)}}
	choices := []Choice{{Harness: domain.HarnessCodex, Model: "sol"}}
	sources := snapshotSources(map[domain.AgentHarness][]RoutingAccount{domain.HarnessCodex: {{ID: "team", Limits: limits}}})
	sources.Quota = func(context.Context, domain.AgentHarness) (*domain.AgentAccountLimits, string) { return limits, "" }
	for _, clock := range []func() time.Time{nil, func() time.Time { return readAt }} {
		sources.Clock = clock
		balanced, err := balanceChoices(t.Context(), PreviewResult{}, choices, false, sources)
		if err != nil {
			t.Fatal(err)
		}
		ordered, err := previewChoices(t.Context(), PreviewResult{}, choices, false, sources)
		if err != nil {
			t.Fatal(err)
		}
		usedUp := len(balanced.Candidates) == 1 && balanced.Candidates[0].Weight == 0
		// Ordered routing keeps its only choice, but says it is constrained
		// rather than that its quota is unknown.
		orderedUsedUp := strings.Contains(ordered.Detail, "is constrained")
		if clock == nil && (usedUp || orderedUsedUp) || clock != nil && (!usedUp || !orderedUsedUp) {
			t.Fatalf("clock set %v: balanced %+v, ordered %+v", clock != nil, balanced.Candidates, ordered)
		}
	}
}
