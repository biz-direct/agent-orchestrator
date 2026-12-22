package smartrouting

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const constrainedPercent = 95

type quotaState uint8

const (
	quotaUnknown quotaState = iota
	quotaHealthy
	quotaConstrained
)

type savedQuota struct {
	limits      *domain.AgentAccountLimits
	unavailable string
	// at is when the limits are assessed: after they were read.
	at time.Time
}

type quotaAssessment struct {
	state       quotaState
	window      string
	paidOverage bool
	exhausted   bool
}

func assessQuota(limits *domain.AgentAccountLimits, choice Choice, now time.Time) quotaAssessment {
	provider, _ := domain.AgentAccountProviderFor(choice.Harness)
	if (provider != domain.AgentAccountProviderClaude && provider != domain.AgentAccountProviderCodex) ||
		limits == nil || limits.FetchedAt.IsZero() || limits.FetchedAt.After(now) {
		return quotaAssessment{}
	}
	overageEnabled := limits.ExtraUsage != nil && limits.ExtraUsage.Enabled
	if limits.RoutingStale || now.Sub(limits.FetchedAt) > domain.AgentAccountReadingTTL {
		// A window a stale reading showed used up stays used up until its reset.
		if window := knownUsedUp(limits, provider, choice.Model, now); window != nil {
			return quotaAssessment{state: quotaConstrained, window: quotaWindowName(*window), paidOverage: overageEnabled, exhausted: true}
		}
		return quotaAssessment{}
	}
	if window := reachedQuotaWindow(limits, provider, choice.Model, now); window != "" {
		return quotaAssessment{state: quotaConstrained, window: window, paidOverage: overageEnabled, exhausted: true}
	}
	if limits.Incomplete {
		return quotaAssessment{}
	}

	accountWide := false
	var fullest *domain.AgentAccountLimitWindow
	for i := range limits.Windows {
		w := &limits.Windows[i]
		if !w.AppliesToModel(provider, choice.Model) {
			continue
		}
		// Claude can report a zero-usage placeholder without a reset.
		if w.ResetsAt == nil || !w.ResetsAt.After(now) ||
			math.IsNaN(w.UsedPercent) || w.UsedPercent < 0 || w.UsedPercent > 100 {
			return quotaAssessment{}
		}
		accountWide = accountWide || strings.TrimSpace(w.Scope) == ""
		if fullest == nil || w.UsedPercent > fullest.UsedPercent {
			fullest = w
		}
	}
	if !accountWide || fullest == nil {
		return quotaAssessment{}
	}
	window := quotaWindowName(*fullest)
	if fullest.UsedPercent >= constrainedPercent {
		return quotaAssessment{
			state: quotaConstrained, window: window,
			paidOverage: fullest.UsedPercent == 100 && overageEnabled,
			exhausted:   fullest.UsedPercent == 100,
		}
	}
	return quotaAssessment{state: quotaHealthy, window: window}
}

func reachedQuotaWindow(limits *domain.AgentAccountLimits, provider domain.AgentAccountProvider, model string, now time.Time) string {
	for _, scope := range limits.ReachedScopes {
		if !(domain.AgentAccountLimitWindow{Scope: scope}).AppliesToModel(provider, model) {
			continue
		}
		scope = strings.TrimSpace(scope)
		hasWindow, hasCurrentWindow := false, false
		for _, window := range limits.Windows {
			if !strings.EqualFold(strings.TrimSpace(window.Scope), scope) {
				continue
			}
			hasWindow = true
			if window.ResetsAt != nil && !window.ResetsAt.After(now) {
				continue
			}
			hasCurrentWindow = true
			if window.ResetsAt != nil && window.UsedPercent == 100 {
				return quotaWindowName(window)
			}
		}
		if hasWindow && !hasCurrentWindow {
			continue
		}
		if scope == "" {
			return "account-wide subscription limit"
		}
		return "model-specific subscription limit"
	}
	return ""
}

func quotaWindowName(w domain.AgentAccountLimitWindow) string {
	name := "subscription window"
	switch w.DurationMinutes {
	case 300:
		name = "session (5h) window"
	case 7 * 24 * 60:
		name = "weekly window"
	default:
		if w.DurationMinutes > 0 {
			name = fmt.Sprintf("%d-minute window", w.DurationMinutes)
		}
	}
	if strings.TrimSpace(w.Scope) != "" {
		return "model-specific " + name
	}
	return name
}

func (q quotaAssessment) detail() string {
	switch q.state {
	case quotaHealthy:
		return "saved subscription windows show verified headroom"
	case quotaConstrained:
		return "its " + q.window + " is constrained"
	default:
		return "subscription quota is unknown"
	}
}
