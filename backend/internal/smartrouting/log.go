package smartrouting

import (
	"context"
	"log/slog"
	"math"
	"sync/atomic"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// NewLogSink queues records without waiting for the database.
func NewLogSink(ctx context.Context, insert func(context.Context, domain.RoutingLogRecord) error, log *slog.Logger) domain.RoutingLogSink {
	queue := make(chan domain.RoutingLogRecord, 64)
	var dropped atomic.Uint64
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case record := <-queue:
				if count := dropped.Swap(0); count != 0 {
					log.Warn("routing log queue full; dropped decisions", "count", count)
				}
				writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := insert(writeCtx, record)
				cancel()
				if err != nil {
					log.Warn("routing log insert failed", "project", record.ProjectID, "session", record.SessionID, "error", err)
				}
			}
		}
	}()
	return func(record domain.RoutingLogRecord) {
		select {
		case queue <- record:
		default:
			dropped.Add(1)
		}
	}
}

func (q savedQuota) logAccount() RoutingAccount {
	a := RoutingAccount{Limits: q.limits}
	if q.limits != nil {
		a.ID = q.limits.RoutingAccountID
	}
	return a
}

func logCandidate(choice Choice, effort string, account RoutingAccount, now time.Time) domain.RoutingLogCandidate {
	row := domain.RoutingLogCandidate{
		RoutingLogChoice: domain.RoutingLogChoice{
			RoutePreviewCandidate: PreviewCandidate{Harness: choice.Harness, Model: choice.Model, AccountID: account.ID, AccountName: account.Name},
			Effort:                effort,
		},
		Freshness: "unknown",
	}
	limits := account.Limits
	if limits == nil {
		return row
	}
	if !limits.FetchedAt.IsZero() {
		row.FetchedAt = &limits.FetchedAt
		switch {
		case limits.FetchedAt.After(now):
		case limits.RoutingStale || now.Sub(limits.FetchedAt) > domain.AgentAccountReadingTTL:
			row.Freshness = "stale"
		case !limits.Incomplete:
			row.Freshness = "fresh"
		}
	}
	provider, _ := domain.AgentAccountProviderFor(choice.Harness)
	for _, window := range limits.Windows {
		if !window.AppliesToModel(provider, choice.Model) {
			continue
		}
		w := domain.RoutingLogWindow{
			ID: window.ID, Label: window.Label, Scope: window.Scope, DurationMinutes: window.DurationMinutes,
			ResetsAt: window.ResetsAt, Freshness: row.Freshness,
		}
		if !math.IsNaN(window.UsedPercent) && window.UsedPercent >= 0 && window.UsedPercent <= 100 {
			w.UsedPercent = &window.UsedPercent
		}
		switch {
		case w.ResetsAt != nil && !w.ResetsAt.After(now):
			w.Freshness = "stale"
		case w.ResetsAt == nil || w.UsedPercent == nil:
			w.Freshness = "unknown"
		}
		row.Windows = append(row.Windows, w)
	}
	return row
}

// CategorySource describes how the caller supplied a category.
func CategorySource(explicit, suggested string) string {
	switch {
	case explicit != "":
		return "explicit"
	case suggested != "":
		return "classified"
	default:
		return "default"
	}
}

// LogPins names the fields explicitly pinned by the caller.
func LogPins(harness, model, effort, account, fastMode, autoCompactWindow bool) []string {
	var pins []string
	for i, pinned := range []bool{harness, model, effort, account, fastMode, autoCompactWindow} {
		if pinned {
			pins = append(pins, [...]string{"harness", "model", "effort", "account", "fastMode", "autoCompactWindow"}[i])
		}
	}
	return pins
}
