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
		overage, perToken           bool
	}{
		{"healthy preferred", "sol", "approved_choice", "verified headroom", 90, false, false, false, false},
		{"configured alternate order", "opus", "subscription_headroom", "session (5h) window", 95, false, false, false, false},
		{"unknown preferred", "sol", "approved_choice", "quota is unknown", 100, true, false, false, false},
		{"unknown alternate", "sol", "approved_choice", "No approved alternative", 98, false, true, false, false},
		{"no paid overage fallback", "", "no_eligible_choice", "paid overage", 100, false, true, true, false},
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
					limits.ExtraUsage = &domain.AgentAccountExtraUsage{Enabled: tc.overage}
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
