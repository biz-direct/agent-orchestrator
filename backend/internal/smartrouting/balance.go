package smartrouting

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// RoutingAccount supplies a candidate account's saved limits and current load.
type RoutingAccount struct {
	ID          string
	Name        string
	Limits      *domain.AgentAccountLimits
	LiveWorkers int
	// Plan is the plan name the provider's CLI reports for the account, such
	// as "pro" or "max"; empty when unknown, which weighs as a base plan.
	Plan string
}

func balanceChoices(ctx context.Context, out PreviewResult, choices []Choice, higher bool, sources PreviewSources) (PreviewResult, error) {
	accounts := make(map[domain.AgentHarness][]RoutingAccount)
	// scoredAt is when each harness's readings are scored: after its accounts
	// were read, which may have read some of them again.
	scoredAt := make(map[domain.AgentHarness]time.Time)
	catalogs := make(map[domain.AgentHarness]previewCatalog)
	unavailable := make(map[domain.AgentHarness]string)
	type accountKey struct {
		harness domain.AgentHarness
		id      string
	}
	type offer struct {
		usage    domain.RouteCandidateUsage
		effort   string
		skip     bool
		logIndex int
	}
	byAccount := make(map[accountKey]int)
	var offers []offer
	var rejected []string
	record := func(choice Choice, effort string, account RoutingAccount, usage *domain.RouteCandidateUsage, reason string) int {
		if !sources.captureLog {
			return -1
		}
		now, ok := scoredAt[choice.Harness]
		if !ok {
			now = sources.Now
		}
		row := logCandidate(choice, effort, account, now)
		row.Skipped = reason
		if usage != nil {
			row.LiveWorkers, row.Weight = &usage.LiveWorkers, &usage.Weight
		}
		out.LogCandidates = append(out.LogCandidates, row)
		return len(out.LogCandidates) - 1
	}
	for _, choice := range choices {
		catalog, checked := catalogs[choice.Harness]
		if !checked {
			catalog = assessCatalog(ctx, choice.Harness, sources.Catalog)
			catalogs[choice.Harness] = catalog
		}
		effort, reason := "", catalog.unavailable
		if reason == "" {
			effort, reason = previewChoice(catalog.snapshot, choice, higher)
		}
		if reason == "" {
			if _, checked := accounts[choice.Harness]; !checked {
				rows, reason, err := balanceAccounts(ctx, choice.Harness, sources)
				if err != nil {
					return PreviewResult{}, err
				}
				accounts[choice.Harness], unavailable[choice.Harness] = rows, reason
				scoredAt[choice.Harness] = sources.afterRead()
			}
			reason = unavailable[choice.Harness]
		}
		if err := ctx.Err(); err != nil {
			return PreviewResult{}, err
		}
		if reason != "" {
			record(choice, effort, RoutingAccount{}, nil, reason)
			rejected = append(rejected, fmt.Sprintf("%s / %s: %s", choice.Harness, choice.Model, reason))
			continue
		}
		for _, account := range accounts[choice.Harness] {
			key := accountKey{harness: choice.Harness, id: account.ID}
			previous, seen := byAccount[key]
			if seen && offers[previous].usage.Weight > 0 {
				record(choice, effort, account, nil, "an earlier model is eligible for this account")
				continue
			}
			usage := balanceUsage(choice, account, scoredAt[choice.Harness])
			reason := ""
			if usage.Weight == 0 {
				reason = "the subscription window is exhausted"
			}
			logIndex := record(choice, effort, account, &usage, reason)
			if seen {
				if usage.Weight == 0 {
					continue
				}
				offers[previous].skip = true
			}
			byAccount[key] = len(offers)
			offers = append(offers, offer{usage: usage, effort: effort, logIndex: logIndex})
		}
	}
	ranked := make([]int, 0, len(offers))
	for i, offer := range offers {
		if !offer.skip && offer.usage.Weight > 0 {
			ranked = append(ranked, i)
		}
	}
	slices.SortStableFunc(ranked, func(a, b int) int {
		return CompareUsage(offers[a].usage, offers[b].usage)
	})
	selected := -1
	for _, index := range ranked {
		offer := &offers[index]
		candidate := &offer.usage.RoutePreviewCandidate
		if validate := sources.ValidateAccount; validate != nil && candidate.AccountID != "" {
			err := validate(ctx, candidate.Harness, candidate.AccountID)
			if ctx.Err() != nil {
				return PreviewResult{}, ctx.Err()
			}
			if errors.Is(err, ports.ErrAgentAccountSignedOut) || errors.Is(err, ports.ErrAgentAccountUnknown) {
				offer.skip = true
				if offer.logIndex >= 0 {
					out.LogCandidates[offer.logIndex].Skipped = "the subscription account is unavailable"
				}
				rejected = append(rejected, fmt.Sprintf("%s / %s: the subscription account is unavailable", candidate.Harness, candidate.Model))
				continue
			}
			if err != nil {
				return PreviewResult{}, err
			}
		}
		selected = index
		out.Candidate = candidate
		out.EffectiveEffort = offer.effort
		break
	}
	for i, offer := range offers {
		if offer.logIndex >= 0 && i != selected && out.LogCandidates[offer.logIndex].Skipped == "" {
			out.LogCandidates[offer.logIndex].Skipped = "ranked below the selected choice"
		}
		if !offer.skip {
			out.Candidates = append(out.Candidates, offer.usage)
		}
	}
	out.Reason, out.Detail = "balanced_choice", "Picked the highest weight from the room left in each window against the time to its reset, plan size, and live routed workers."
	if selected >= 0 && offers[selected].usage.Reserve {
		out.Detail += " Every account with more room is used up or unavailable, so this one is nearly empty."
	}
	if out.Candidate == nil {
		out.Reason, out.Detail = "no_eligible_choice", "No approved choice could be evaluated as available."
		if len(out.Candidates) > 0 {
			out.Detail = "The available approved choices have exhausted their subscriptions."
			out.EarliestResetAt = earliestReset(out.Candidates)
		}
	}
	if len(rejected) > 0 {
		out.Detail += " Skipped: " + strings.Join(rejected, "; ") + "."
	}
	return out, nil
}

// knownUsedUp is the window that applies to model which limits read at 100%
// used and whose reset is still after now, the one that resets last; nil when
// there is none. A known 0% left stays 0% however old the reading is.
func knownUsedUp(limits *domain.AgentAccountLimits, provider domain.AgentAccountProvider, model string, now time.Time) *domain.AgentAccountLimitWindow {
	var last *domain.AgentAccountLimitWindow
	for i := range limits.Windows {
		w := &limits.Windows[i]
		if w.UsedPercent < 100 || w.ResetsAt == nil || !w.ResetsAt.After(now) || !w.AppliesToModel(provider, model) {
			continue
		}
		if last == nil || w.ResetsAt.After(*last.ResetsAt) {
			last = w
		}
	}
	return last
}

// HasUsedUpWindow reports whether limits show any window, for any model, at
// 100% used with its reset still after now.
func HasUsedUpWindow(limits *domain.AgentAccountLimits, now time.Time) bool {
	if limits == nil {
		return false
	}
	for _, w := range limits.Windows {
		if w.UsedPercent >= 100 && w.ResetsAt != nil && w.ResetsAt.After(now) {
			return true
		}
	}
	return false
}

// earliestReset is the soonest time a used-up candidate has room again, or
// nil when none reports one or any candidate still has room.
func earliestReset(candidates []domain.RouteCandidateUsage) *time.Time {
	var first *time.Time
	for _, c := range candidates {
		if c.Weight > 0 {
			return nil
		}
		if c.ResetsAt != nil && (first == nil || c.ResetsAt.Before(*first)) {
			first = c.ResetsAt
		}
	}
	return first
}

func balanceAccounts(ctx context.Context, harness domain.AgentHarness, sources PreviewSources) ([]RoutingAccount, string, error) {
	if sources.Accounts != nil {
		return sources.Accounts(ctx, harness)
	}
	var account RoutingAccount
	if sources.Quota != nil {
		limits, reason := sources.Quota(ctx, harness)
		if reason != "" {
			return nil, reason, ctx.Err()
		}
		account.Limits = limits
	}
	return []RoutingAccount{account}, "", ctx.Err()
}

// reservePercent is the room below which an account is held back: it is
// picked only when every account with more room, or unknown usage, is used
// up or unavailable, because new work there would stop at the limit soon.
const reservePercent = 10

// maxPace caps how much a window that resets soon can raise a score, so
// expiring room is preferred without swamping how much room is left.
const maxPace = 2

// CompareUsage orders scored accounts best first: every account that is not
// held in reserve before every one that is, then the higher weight. Equal
// accounts compare 0, so a stable sort keeps the caller's order for them.
func CompareUsage(a, b domain.RouteCandidateUsage) int {
	switch {
	case a.Reserve && !b.Reserve:
		return 1
	case b.Reserve && !a.Reserve:
		return -1
	}
	return cmp.Compare(b.Weight, a.Weight)
}

// scoredWindow is one usage window that applies to the model, as scored.
type scoredWindow struct {
	window   *domain.AgentAccountLimitWindow
	room     float64 // share of the window left, 0 to 1
	pace     float64 // room against the share of the window's time left
	resetsAt *time.Time
}

// HandoffScore scores account for moving a running session of harness on
// model to it, exactly as a new start is scored. Unlike AccountScore, an
// empty model counts every window, model-specific ones too: a move must not
// land on an account whose window for the session's unknown model is used
// up, while a start must not be refused for it.
func HandoffScore(harness domain.AgentHarness, model string, account RoutingAccount, now time.Time) domain.RouteCandidateUsage {
	return balanceUsage(Choice{Harness: harness, Model: model}, account, now)
}

// balanceUsage scores starting choice on account at now. Each window that
// applies to the model gets a pace: the share of it left divided by the
// share of its time left before it resets, capped at maxPace. Pace 1 means
// the account can run at its plan's full rate until the reset; below 1 the
// window must be stretched (a weekly window that has to last for days);
// above 1 room will expire unused. The account's weight is its lowest pace,
// times its plan factor, divided by its live workers plus one. Unknown,
// stale or incomplete usage weighs 0.5/(live+1); a used-up window weighs 0.
// It reads no clock: now is passed in.
func balanceUsage(choice Choice, account RoutingAccount, now time.Time) domain.RouteCandidateUsage {
	divisor := float64(account.LiveWorkers + 1)
	usage := domain.RouteCandidateUsage{
		RoutePreviewCandidate: PreviewCandidate{Harness: choice.Harness, Model: choice.Model, AccountID: account.ID, AccountName: account.Name},
		LiveWorkers:           account.LiveWorkers, Weight: 0.5 / divisor,
	}
	provider, _ := domain.AgentAccountProviderFor(choice.Harness)
	limits := account.Limits
	if limits == nil || limits.FetchedAt.IsZero() || limits.FetchedAt.After(now) {
		return usage
	}
	if limits.RoutingStale || now.Sub(limits.FetchedAt) > domain.AgentAccountReadingTTL {
		// A stale reading proves nothing about room, but a window it showed
		// used up stays used up until its reset.
		if window := knownUsedUp(limits, provider, choice.Model, now); window != nil {
			remaining := 0.0
			usage.Window, usage.ResetsAt, usage.RemainingPercent, usage.Weight = quotaWindowName(*window), window.ResetsAt, &remaining, 0
		}
		return usage
	}
	// usedUp is the used-up window that resets last: the account has no room
	// for the model until then.
	var limiting, tightest, usedUp *scoredWindow
	accountWide, incomplete := false, limits.Incomplete
	for i := range limits.Windows {
		window := &limits.Windows[i]
		if !window.AppliesToModel(provider, choice.Model) {
			continue
		}
		if math.IsNaN(window.UsedPercent) || window.UsedPercent < 0 || window.UsedPercent > 100 {
			incomplete = true
			continue
		}
		scored := scoredWindow{window: window, room: (100 - window.UsedPercent) / 100}
		timeLeft := 1.0
		switch {
		case window.ResetsAt != nil && window.ResetsAt.After(now):
			scored.resetsAt = window.ResetsAt
			if window.DurationMinutes > 0 {
				timeLeft = min(1, window.ResetsAt.Sub(now).Minutes()/float64(window.DurationMinutes))
			}
		case window.ResetsAt != nil:
			// The window reset after this fresh reading was taken: it is full again.
			scored.room = 1
		case window.UsedPercent == 0:
			// Claude reports a window nothing has used yet at 0% with no reset:
			// its clock starts with the first request, so it is a full window.
		default:
			incomplete = true
			continue
		}
		scored.pace = min(scored.room/timeLeft, maxPace)
		accountWide = accountWide || strings.TrimSpace(window.Scope) == ""
		if scored.room == 0 {
			// Only a window with a future reset can read 0 room here.
			if usedUp == nil || scored.resetsAt.After(*usedUp.resetsAt) {
				usedUp = &scored
			}
			continue
		}
		if limiting == nil || scored.pace < limiting.pace || scored.pace == limiting.pace && scored.room < limiting.room {
			limiting = &scored
		}
		if tightest == nil || scored.room < tightest.room {
			tightest = &scored
		}
	}
	if usedUp != nil {
		remaining := 0.0
		usage.Window, usage.ResetsAt, usage.RemainingPercent, usage.Weight = quotaWindowName(*usedUp.window), usedUp.resetsAt, &remaining, 0
		return usage
	}
	if reached := reachedQuotaWindow(limits, provider, choice.Model, now); reached != "" {
		remaining := 0.0
		usage.Window, usage.RemainingPercent, usage.Weight = reached, &remaining, 0
		return usage
	}
	if limiting == nil || incomplete || !accountWide {
		return usage
	}
	shown := limiting
	if tightest.room*100 < reservePercent {
		shown, usage.Reserve = tightest, true
	}
	remaining := shown.room * 100
	usage.Window, usage.ResetsAt, usage.RemainingPercent = quotaWindowName(*shown.window), shown.resetsAt, &remaining
	size := planSize(provider, account.Plan)
	if size != 1 {
		usage.PlanSize = size
	}
	usage.Weight = planFactor(size) * limiting.pace / divisor
	return usage
}
