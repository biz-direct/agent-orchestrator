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
		{"stale report", "", "", now.Add(-6 * time.Minute), reset, 100, quotaUnknown, false},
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
