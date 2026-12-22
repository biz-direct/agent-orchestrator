package accountusage

import (
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

var now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) *time.Time { t := now.Add(d); return &t }

// limits is a fresh reading with an account-wide weekly window at used%, and
// optional model-scoped windows.
func limits(used float64, resets time.Duration, scoped ...domain.AgentAccountLimitWindow) *domain.AgentAccountLimits {
	windows := append([]domain.AgentAccountLimitWindow{{
		ID: "seven_day", Label: "Weekly", UsedPercent: used, ResetsAt: at(resets), DurationMinutes: 7 * 24 * 60,
	}}, scoped...)
	return &domain.AgentAccountLimits{Windows: windows, FetchedAt: now.Add(-time.Minute)}
}

func TestRankOrdersByHeadroomThenDefault(t *testing.T) {
	ranked := Rank(domain.HarnessCodex, "", []Candidate{
		{ID: "low", Name: "Low", Limits: limits(90, 48*time.Hour)},
		{ID: "high", Name: "High", Limits: limits(10, 48*time.Hour)},
		{ID: "used", Name: "Used", Limits: limits(100, 48*time.Hour)},
	}, now)
	got := []string{ranked[0].AccountID, ranked[1].AccountID, ranked[2].AccountID}
	if strings.Join(got, ",") != "high,low,used" {
		t.Fatalf("order = %v", got)
	}
	if !ranked[2].Exhausted() || ranked[0].Exhausted() {
		t.Fatalf("exhausted flags wrong: %+v", ranked)
	}

	// Unknown usage on both: the default breaks the tie.
	tied := Rank(domain.HarnessCodex, "", []Candidate{{ID: "a"}, {ID: "b", Default: true}}, now)
	if tied[0].AccountID != "b" || tied[0].RemainingPercent != nil {
		t.Fatalf("tie = %+v, want the default first with unknown usage", tied)
	}
}

func TestRankSpreadsOverLiveWorkers(t *testing.T) {
	ranked := Rank(domain.HarnessCodex, "", []Candidate{
		{ID: "busy", Limits: limits(20, 48*time.Hour), LiveWorkers: 3},
		{ID: "idle", Limits: limits(40, 48*time.Hour)},
	}, now)
	if ranked[0].AccountID != "idle" {
		t.Fatalf("a busier account with more room ranked first: %+v", ranked)
	}
}

func TestCheckNamesAlternativesAndReset(t *testing.T) {
	exhausted := Check(domain.HarnessCodex, "gpt-5.6", "", "used", []Candidate{
		{ID: "used", Name: "Work", Limits: limits(100, 26*time.Hour), Default: true},
		{ID: "spare", Name: "Spare", Limits: limits(46, 48*time.Hour)},
	}, now)
	if exhausted == nil {
		t.Fatal("a used-up account was not reported")
	}
	if exhausted.AllExhausted || len(exhausted.Alternatives) != 1 || exhausted.Alternatives[0].AccountID != "spare" {
		t.Fatalf("alternatives = %+v", exhausted.Alternatives)
	}
	var api *apierr.Error
	if !errors.As(exhausted.Error(), &api) || api.Code != Code || api.Kind != apierr.KindConflict {
		t.Fatalf("error = %#v", exhausted.Error())
	}
	for _, want := range []string{"Account Work", "weekly window", "(resets " + now.Add(26*time.Hour).Local().Format("Mon Jan 2 15:04 MST") + ")", "--account spare", "54% left", OverrideFlag} {
		if !strings.Contains(api.Message, want) {
			t.Fatalf("message %q lacks %q", api.Message, want)
		}
	}
	if api.Details["override"] != OverrideField || api.Details["allExhausted"] != false {
		t.Fatalf("details = %#v", api.Details)
	}
}

func TestCheckEveryAccountUsedUp(t *testing.T) {
	exhausted := Check(domain.HarnessClaudeCode, "", "vm", "a", []Candidate{
		{ID: "a", Name: "A", Limits: limits(100, 30*time.Hour)},
		{ID: "b", Name: "B", Limits: limits(100, 3*time.Hour)},
	}, now)
	if exhausted == nil || !exhausted.AllExhausted || exhausted.EarliestReset == nil || exhausted.EarliestReset.AccountID != "b" {
		t.Fatalf("exhausted = %+v", exhausted)
	}
	msg := exhausted.Message()
	for _, want := range []string{"Every Claude Code account on server vm is out of usage", now.Add(3*time.Hour).Local().Format("Mon Jan 2 15:04 MST") + " (B)", OverrideFlag} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q lacks %q", msg, want)
		}
	}
	if exhausted.Details()["server"] != "vm" {
		t.Fatalf("details = %#v", exhausted.Details())
	}
}

func TestCheckNeverBlocksOnUnknownOrStaleUsage(t *testing.T) {
	stale := limits(60, 30*time.Hour)
	stale.FetchedAt = now.Add(-time.Hour)
	for name, l := range map[string]*domain.AgentAccountLimits{"no reading": nil, "stale under 100%": stale, "no windows": {FetchedAt: now}} {
		if got := Check(domain.HarnessCodex, "", "", "a", []Candidate{{ID: "a", Limits: l}}, now); got != nil {
			t.Fatalf("%s: blocked: %+v", name, got)
		}
	}
	if got := Check(domain.HarnessCodex, "", "", "missing", []Candidate{{ID: "a", Limits: limits(100, time.Hour)}}, now); got != nil {
		t.Fatalf("an account not among the candidates was checked: %+v", got)
	}
}

// A window read at 100% whose reset is still ahead stays used up when the
// reading goes stale or its refresh fails: a known 0% is still 0%.
func TestCheckBlocksAStaleUsedUpWindowUntilItsReset(t *testing.T) {
	stale := limits(100, 30*time.Hour)
	stale.FetchedAt = now.Add(-time.Hour)
	failed := limits(100, 30*time.Hour)
	failed.RoutingStale = true
	for name, l := range map[string]*domain.AgentAccountLimits{"stale": stale, "refresh failed": failed} {
		got := Check(domain.HarnessCodex, "", "", "a", []Candidate{{ID: "a", Limits: l}}, now)
		if got == nil || got.Account.ResetsAt == nil {
			t.Fatalf("%s: a used-up window with a reset ahead did not block: %+v", name, got)
		}
	}
	reset := limits(100, -time.Hour)
	reset.FetchedAt = now.Add(-2 * time.Hour)
	if got := Check(domain.HarnessCodex, "", "", "a", []Candidate{{ID: "a", Limits: reset}}, now); got != nil {
		t.Fatalf("a stale window past its reset blocked: %+v", got)
	}
}

// An account under the reserve line is held back behind every account with
// more room, even one Smart Routing would weigh higher by pace.
func TestRankHoldsBackAReserveAccount(t *testing.T) {
	ranked := Rank(domain.HarnessCodex, "", []Candidate{
		{ID: "nearly", Name: "Nearly", Limits: limits(95, 2*time.Hour), Default: true},
		{ID: "roomy", Name: "Roomy", Limits: limits(40, 6*24*time.Hour)},
		{ID: "used", Name: "Used", Limits: limits(100, time.Hour)},
	}, now)
	got := []string{ranked[0].AccountID, ranked[1].AccountID, ranked[2].AccountID}
	if strings.Join(got, ",") != "roomy,nearly,used" || !ranked[1].Reserve || ranked[0].Reserve {
		t.Fatalf("order = %v (%+v), want roomy, then nearly held in reserve, then used", got, ranked)
	}
	// With nothing else left, the reserve account is still a start.
	if best, ok := Best(Rank(domain.HarnessCodex, "", []Candidate{
		{ID: "used", Limits: limits(100, time.Hour)}, {ID: "nearly", Limits: limits(95, 2*time.Hour)},
	}, now)); !ok || best.AccountID != "nearly" {
		t.Fatalf("best = %+v ok=%v, want the reserve account over a used-up one", best, ok)
	}
}

func TestRankWeighsPlanSize(t *testing.T) {
	ranked := Rank(domain.HarnessClaudeCode, "", []Candidate{
		{ID: "pro", Plan: "pro", Limits: limits(50, 48*time.Hour)},
		{ID: "max", Plan: "max", Limits: limits(50, 48*time.Hour)},
	}, now)
	if ranked[0].AccountID != "max" {
		t.Fatalf("a larger plan at equal room ranked second: %+v", ranked)
	}
}

func TestCheckModelScopedWindows(t *testing.T) {
	opusFull := limits(20, 48*time.Hour, domain.AgentAccountLimitWindow{
		ID: "seven_day_opus", Label: "Weekly · Opus", UsedPercent: 100, ResetsAt: at(10 * time.Hour), DurationMinutes: 7 * 24 * 60, Scope: "opus",
	})
	candidates := []Candidate{{ID: "a", Limits: opusFull}}
	if Check(domain.HarnessClaudeCode, "claude-opus-5-6", "", "a", candidates, now) == nil {
		t.Fatal("a full Opus window did not block an Opus start")
	}
	if got := Check(domain.HarnessClaudeCode, "claude-sonnet-5-6", "", "a", candidates, now); got != nil {
		t.Fatalf("a full Opus window blocked a Sonnet start: %+v", got)
	}
	// With no model named, which model-scoped meters apply is unknown.
	if got := Check(domain.HarnessClaudeCode, "", "", "a", candidates, now); got != nil {
		t.Fatalf("a model-scoped window blocked a start with no model: %+v", got)
	}
}

func TestBest(t *testing.T) {
	if _, ok := Best(nil); ok {
		t.Fatal("no candidates had a best")
	}
	ranked := Rank(domain.HarnessCodex, "", []Candidate{{ID: "a", Limits: limits(100, time.Hour)}}, now)
	if _, ok := Best(ranked); ok {
		t.Fatal("a used-up account was the best")
	}
}
