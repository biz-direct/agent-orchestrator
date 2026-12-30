package workerhost

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// A worker started on a server with no account named runs on the server's
// signed-in subscription account with the most usage left for its agent and
// model, as Smart Routing ranks this computer's accounts. The server's default
// only breaks a tie, and is what an unknown reading falls back to. This
// computer makes the choice and sends the server's account id, which every
// server since v0.3.0 accepts: no login or token crosses the network, and the
// server needs no update.

// Account sources, for SpawnAccount.Source.
const (
	// SpawnAccountRequested is the account the caller named.
	SpawnAccountRequested = "requested"
	SpawnAccountRouted    = "routed"
	// SpawnAccountMostUsage is the account with the most usage left.
	SpawnAccountMostUsage = "most_usage"
	// SpawnAccountServerDefault is the server's default: usage was unknown,
	// tied, or used up everywhere and the caller started anyway.
	SpawnAccountServerDefault = "server_default"
	// SpawnAccountUnchecked is the server's own default, chosen by the server
	// because its accounts could not be read: the start goes ahead (unknown
	// usage never blocks) and says so. Its ID is empty.
	SpawnAccountUnchecked = "unchecked"
)

// serverAccountListTimeout bounds the read of a server's accounts. The server
// reads every account whose usage reading is stale before it answers, all at
// once and each within 45 seconds, so the answer takes at most about 45
// seconds whatever the number of accounts; 60 leaves room for the network.
const serverAccountListTimeout = 60 * time.Second

// spawnAccountReadTimeout bounds each read of a live worker's account, so a
// slow server cannot hold a start for long. A worker whose account cannot be
// read counts on the account this computer picked for it.
const spawnAccountReadTimeout = 3 * time.Second

// spawnAccountPickMemory is how long a pick whose session is no longer live
// still counts, while the account's usage reading predates it.
const spawnAccountPickMemory = 15 * time.Minute

// SpawnAccount is the server account a remote worker starts on.
type SpawnAccount struct {
	ID               string     `json:"accountId,omitempty"`
	Name             string     `json:"accountName,omitempty"`
	Server           string     `json:"server"`
	Source           string     `json:"source" enum:"requested,routed,most_usage,server_default,unchecked"`
	Window           string     `json:"window,omitempty"`
	RemainingPercent *float64   `json:"remainingPercent,omitempty"`
	ResetsAt         *time.Time `json:"resetsAt,omitempty"`
	LiveWorkers      int        `json:"liveWorkers"`
	subscription     string
}

// serverAccountPick is an account this computer chose for a worker on a
// server. It counts toward the account's load until the server reports the
// worker's account itself, or the usage reading catches up.
type serverAccountPick struct {
	key       string
	sessionID string
	provider  domain.AgentAccountProvider
	accountID string
	at        time.Time
}

// serverAccountPicks holds each server's recent picks. Starts on one server
// choose one at a time, so two back-to-back starts see each other's pick.
type serverAccountPicks struct {
	mu    sync.Mutex
	hosts map[string]*hostAccountPicks
}

type hostAccountPicks struct {
	choose sync.Mutex
	mu     sync.Mutex
	picks  []serverAccountPick
}

func (p *serverAccountPicks) host(name string) *hostAccountPicks {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hosts == nil {
		p.hosts = map[string]*hostAccountPicks{}
	}
	h := p.hosts[name]
	if h == nil {
		h = &hostAccountPicks{}
		p.hosts[name] = h
	}
	return h
}

func (h *hostAccountPicks) snapshot() []serverAccountPick {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]serverAccountPick(nil), h.picks...)
}

func (h *hostAccountPicks) add(pick serverAccountPick) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.picks = append(h.picks, pick)
}

// settle records the session a pick started, or drops the pick when nothing
// started.
func (h *hostAccountPicks) settle(key, sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.picks {
		if h.picks[i].key != key {
			continue
		}
		if sessionID == "" {
			h.picks = append(h.picks[:i], h.picks[i+1:]...)
		} else {
			h.picks[i].sessionID = sessionID
		}
		return
	}
}

// prune drops picks of sessions no longer live once they are old.
func (h *hostAccountPicks) prune(live map[string]bool, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := h.picks[:0]
	for _, pick := range h.picks {
		if live[pick.sessionID] || now.Sub(pick.at) <= spawnAccountPickMemory {
			kept = append(kept, pick)
		}
	}
	h.picks = kept
}

// spawnAgent is the agent and model a remote start runs, filling what the
// caller left out from the local project's worker settings, which the
// server's copy of the project follows.
func (s *Service) spawnAgent(ctx context.Context, in SpawnInput) (domain.AgentHarness, string) {
	harness, model := domain.AgentHarness(strings.TrimSpace(in.Harness)), strings.TrimSpace(in.Model)
	if (harness != "" && model != "") || s.projects == nil {
		return harness, model
	}
	local, err := s.projects.WorkerHostProject(ctx, in.LocalProjectID)
	if err != nil {
		return harness, model
	}
	if harness == "" {
		harness = local.Config.Worker.Harness
	}
	if model == "" {
		model = strings.TrimSpace(local.Config.Worker.AgentConfig.Model)
	}
	if model == "" {
		model = strings.TrimSpace(local.Config.AgentConfig.Model)
	}
	return harness, model
}

// chooseServerAccount picks the server account a worker starts on, before
// anything is cloned or started there. A nil account lets the server use its
// own default: the agent has no accounts, or the server's accounts cannot be
// read (unknown usage never blocks a start). settle records the session the
// start made, "" when none.
func (s *Service) chooseServerAccount(ctx context.Context, c *client, host domain.WorkerHost, in *SpawnInput) (account *SpawnAccount, decision *domain.RoutePreviewResult, settle func(sessionID string), err error) {
	settle = func(string) {}
	picks := s.accountPicks.host(host.Name)
	picks.choose.Lock()
	defer picks.choose.Unlock()
	var accounts []remoteCodexAccount
	var clock serverClock
	var listErr error
	read := false
	readAccounts := func() {
		if !read {
			accounts, clock, listErr = s.listServerAccountsTimed(ctx, c, host.Name)
			read = true
		}
	}
	routed := false
	if in.Route != nil {
		readAccounts()
		decision, err = in.Route(ctx, host.Name, s.routeSources(c, host, accounts, clock, listErr, picks))
		if err != nil {
			return nil, nil, settle, err
		}
		if decision != nil && decision.Applied && decision.Candidate != nil {
			in.Harness, in.Model, in.Effort = string(decision.Candidate.Harness), decision.Candidate.Model, decision.EffectiveEffort
			if decision.Candidate.AccountID != "" {
				in.Account, routed = decision.Candidate.AccountID, true
			}
		}
	}
	selector := strings.TrimSpace(in.Account)
	harness, model := s.spawnAgent(ctx, *in)
	provider, ok := domain.AgentAccountProviderFor(harness)
	if !ok {
		if selector != "" {
			return nil, decision, settle, apierr.Invalid("WORKER_HOST_ACCOUNT_AGENT_REQUIRED",
				"Name the agent (--agent) to start on one of server "+host.Name+"'s accounts", map[string]any{"server": host.Name})
		}
		return nil, decision, settle, nil
	}
	readAccounts()
	if err := listErr; err != nil {
		if selector != "" && !routed {
			return nil, decision, settle, err
		}
		s.log.Warn("worker hosts: cannot read the server's accounts; starting on its default", "host", host.Name, "error", err)
		return &SpawnAccount{Server: host.Name, Source: SpawnAccountUnchecked}, decision, settle, nil
	}
	now := s.now()
	var candidates []accountusage.Candidate
	for _, a := range accounts {
		if !serverSubscription(a, provider) || !a.SignedIn {
			continue
		}
		candidates = append(candidates, accountusage.Candidate{
			ID: a.ID, Name: serverAccountName(a), Default: a.Default, Limits: serverLimits(provider, a.Limits, clock), Plan: a.Plan,
		})
	}
	loads := s.serverAccountLoads(ctx, c, host.Name, harness, provider, accounts, candidates, picks, now)
	for i := range candidates {
		candidates[i].LiveWorkers = loads[candidates[i].ID]
	}
	ranked := accountusage.Rank(harness, model, candidates, now)

	var target accountusage.Option
	source := SpawnAccountMostUsage
	if selector != "" {
		id, err := s.matchServerAccount(ctx, accounts, host.Name, selector, provider)
		if err != nil {
			return nil, decision, settle, err
		}
		for _, a := range accounts {
			if a.ID == id && a.Provider != provider {
				return nil, decision, settle, apierr.Invalid("WORKER_HOST_ACCOUNT_AGENT_MISMATCH",
					"Account "+serverAccountName(a)+" on server "+host.Name+" is not a "+providerLabel(provider)+" account", map[string]any{"server": host.Name, "accountId": id})
			}
		}
		source = SpawnAccountRequested
		if routed {
			source = SpawnAccountRouted
		}
		if in.AccountUsage == domain.AccountUsageGuard {
			if exhausted := accountusage.CheckRanked(harness, model, host.Name, id, ranked); exhausted != nil {
				return nil, decision, settle, exhausted.Error()
			}
		}
		target = accountusage.Option{AccountID: id}
		for _, o := range ranked {
			if o.AccountID == id {
				target = o
			}
		}
		if target.AccountName == "" {
			for _, a := range accounts {
				if a.ID == id {
					target.AccountName = serverAccountName(a)
				}
			}
		}
	} else {
		if len(ranked) == 0 {
			return nil, decision, settle, nil
		}
		best, ok := accountusage.Best(ranked)
		if !ok {
			fallback := ranked[0]
			for _, o := range ranked {
				if o.Default {
					fallback = o
					break
				}
			}
			if in.AccountUsage == domain.AccountUsageGuard {
				return nil, decision, settle, accountusage.CheckRanked(harness, model, host.Name, fallback.AccountID, ranked).Error()
			}
			best, source = fallback, SpawnAccountServerDefault
		} else if best.Default && best.RemainingPercent == nil {
			source = SpawnAccountServerDefault
		}
		target = best
	}
	key := uuid.NewString()
	picks.add(serverAccountPick{key: key, provider: provider, accountID: target.AccountID, at: now})
	s.log.Info("worker hosts: chose the server account", "host", host.Name, "agent", harness, "account", target.AccountID, "source", source)
	return &SpawnAccount{
		ID: target.AccountID, Name: target.AccountName, Server: host.Name, Source: source, Window: target.Window,
		RemainingPercent: target.RemainingPercent, ResetsAt: target.ResetsAt, LiveWorkers: target.LiveWorkers,
		subscription: subscriptionOf(accounts, target.AccountID),
	}, decision, func(sessionID string) { picks.settle(key, sessionID) }, nil
}

// serverAccountLoads counts, per server account of provider, the live workers
// this computer placed there, and the starts whose usage the account's
// reading cannot show yet. The server reports each live worker's account; a
// worker it does not report counts on the account this computer picked.
func (s *Service) serverAccountLoads(ctx context.Context, c *client, host string, harness domain.AgentHarness, provider domain.AgentAccountProvider, accounts []remoteCodexAccount, candidates []accountusage.Candidate, picks *hostAccountPicks, now time.Time) map[string]int {
	loads := s.sharedLoads(ctx, host, harness, accounts)
	live, err := s.LiveRemoteWorkers(ctx, host)
	if err != nil {
		s.log.Debug("worker hosts: cannot list live workers for account loads", "host", host, "error", err)
	}
	liveIDs := make(map[string]bool, len(live))
	for _, worker := range live {
		liveIDs[worker.SessionID] = true
	}
	picks.prune(liveIDs, now)
	recorded := picks.snapshot()
	pickedFor := map[string]string{}
	for _, pick := range recorded {
		if pick.sessionID != "" && pick.provider == provider {
			pickedFor[pick.sessionID] = pick.accountID
		}
	}
	reported := s.liveWorkerAccounts(ctx, c, live, provider)
	for _, worker := range live {
		account := reported[worker.SessionID]
		if account == "" {
			account = pickedFor[worker.SessionID]
		}
		if account != "" {
			loads[account]++
		}
	}
	readAt := map[string]time.Time{}
	for _, candidate := range candidates {
		if candidate.Limits != nil {
			readAt[candidate.ID] = candidate.Limits.FetchedAt
		}
	}
	for _, pick := range recorded {
		if pick.provider != provider || liveIDs[pick.sessionID] {
			continue
		}
		// Still starting, or ended since: its usage counts until a reading
		// taken after the pick shows it.
		if read, ok := readAt[pick.accountID]; !ok || !read.After(pick.at) {
			loads[pick.accountID]++
		}
	}
	return loads
}

// liveWorkerAccounts asks the server which account each live worker runs on,
// for provider. A worker it cannot answer for is left out.
func (s *Service) liveWorkerAccounts(ctx context.Context, c *client, live []domain.MirroredRemoteWorker, provider domain.AgentAccountProvider) map[string]string {
	out := map[string]string{}
	if len(live) == 0 {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	call := *c
	call.timeout = spawnAccountReadTimeout
	for _, worker := range live {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			var accounts map[domain.AgentAccountProvider]string
			if err := call.do(ctx, http.MethodGet, remoteSessionAccountsPath(worker.SessionID), nil, nil, &accounts); err != nil {
				return
			}
			if id := strings.TrimSpace(accounts[provider]); id != "" {
				mu.Lock()
				out[worker.SessionID] = id
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return out
}

// serverAccountName names a server account for people.
func serverAccountName(a remoteCodexAccount) string {
	if strings.TrimSpace(a.Name) != "" {
		return a.Name
	}
	if a.Device {
		return "Server login"
	}
	return a.Email
}

// serverLimits is a server account's usage reading with each window's model
// scope, which the server's JSON leaves out, recovered from the window's id
// and label.
func serverLimits(p domain.AgentAccountProvider, limits *domain.AgentAccountLimits, clock serverClock) *domain.AgentAccountLimits {
	if limits == nil {
		return nil
	}
	out := *limits
	out.FetchedAt = clock.local(limits.FetchedAt)
	if !out.FetchedAt.IsZero() && out.FetchedAt.After(clock.received) {
		// The reading predates the answer that carried it; what is left is
		// the Date header's rounding to the second.
		out.FetchedAt = clock.received
	}
	out.Windows = make([]domain.AgentAccountLimitWindow, len(limits.Windows))
	for i, w := range limits.Windows {
		// Reset times are the provider's own absolute times (Claude's
		// resets_at, Codex's resetsAt), not the server's clock: they stay.
		w.Scope = serverWindowScope(p, w)
		out.Windows[i] = w
	}
	return &out
}

// serverClock turns times a server stamped by its own clock (a reading's
// FetchedAt) into this computer's: a server clock a second ahead would otherwise make every fresh
// reading look as if it came from the future (unknown usage), and one minutes
// behind would make it look stale, leaving the server's default to win even
// at 0%.
type serverClock struct {
	// offset is this computer's clock minus the server's.
	offset time.Duration
	// received is when the answer arrived, by this computer's clock.
	received time.Time
}

func (c serverClock) local(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.Add(c.offset)
}

// clockFromDate measures a server's clock from its answer's Date header,
// which every Go HTTP server sends. The header has whole seconds, so the
// server's time is taken as the middle of that second. Without a header the
// times are kept as they are.
func clockFromDate(date string, received time.Time) serverClock {
	clock := serverClock{received: received}
	if at, err := http.ParseTime(date); err == nil {
		clock.offset = received.Sub(at.Add(500 * time.Millisecond))
	}
	return clock
}

// listServerAccountsTimed reads a server's accounts and its clock.
func (s *Service) listServerAccountsTimed(ctx context.Context, c *client, host string) ([]remoteCodexAccount, serverClock, error) {
	ctx, cancel := context.WithTimeout(ctx, serverAccountListTimeout)
	defer cancel()
	resp, err := c.send(ctx, http.MethodGet, remoteAccountsPath, nil, nil)
	if err != nil {
		return nil, serverClock{}, sessionAccountFailure(host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	clock := clockFromDate(resp.Header.Get("Date"), s.now())
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, serverClock{}, sessionAccountFailure(host, errors.Errorf("read worker host response: %w", err))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, serverClock{}, sessionAccountFailure(host, remoteErrorFrom(resp.StatusCode, raw))
	}
	var result struct {
		Accounts []remoteCodexAccount `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, serverClock{}, sessionAccountFailure(host, err)
	}
	return result.Accounts, clock, nil
}

// serverWindowScope is the model a window meters, "" for an account-wide
// window. Claude names model windows by id (seven_day_opus, model:<name>) and
// labels them "Weekly · <model>"; Codex and Antigravity label them
// "<scope> · <window>".
func serverWindowScope(p domain.AgentAccountProvider, w domain.AgentAccountLimitWindow) string {
	const sep = " · "
	if p == domain.AgentAccountProviderClaude {
		switch {
		case strings.HasPrefix(w.ID, "model:"):
			return strings.TrimPrefix(w.ID, "model:")
		case w.ID == "seven_day_opus":
			return "opus"
		case w.ID == "seven_day_sonnet":
			return "sonnet"
		case w.ID == "five_hour" || w.ID == "seven_day":
			return ""
		}
		if i := strings.LastIndex(w.Label, sep); i >= 0 {
			return strings.TrimSpace(w.Label[i+len(sep):])
		}
		return ""
	}
	if i := strings.Index(w.Label, sep); i > 0 {
		return strings.TrimSpace(w.Label[:i])
	}
	return ""
}

// checkServerRestoreAccount refuses to restore a remote worker on a server
// account with no usage left for its model. A session or account the server
// does not report is not checked.
func (s *Service) checkServerRestoreAccount(ctx context.Context, c *client, host string, worker domain.MirroredRemoteWorker, model string) error {
	var facts struct {
		Harness domain.AgentHarness `json:"harness"`
		Model   string              `json:"model"`
	}
	if len(worker.Mirror.Snapshot) > 0 {
		_ = json.Unmarshal(worker.Mirror.Snapshot, &facts)
	}
	provider, ok := domain.AgentAccountProviderFor(facts.Harness)
	if !ok {
		return nil
	}
	if strings.TrimSpace(model) == "" {
		model = facts.Model
	}
	call := *c
	call.timeout = spawnAccountReadTimeout
	var bound map[domain.AgentAccountProvider]string
	if err := call.do(ctx, http.MethodGet, remoteSessionAccountsPath(worker.SessionID), nil, nil, &bound); err != nil || bound[provider] == "" {
		return nil //nolint:nilerr // an unreadable account never blocks a restore
	}
	accounts, clock, err := s.listServerAccountsTimed(ctx, c, host)
	if err != nil {
		return nil //nolint:nilerr // unreadable usage never blocks a restore
	}
	var candidates []accountusage.Candidate
	for _, a := range accounts {
		if !serverSubscription(a, provider) || (!a.SignedIn && a.ID != bound[provider]) {
			continue
		}
		candidates = append(candidates, accountusage.Candidate{ID: a.ID, Name: serverAccountName(a), Default: a.Default, Limits: serverLimits(provider, a.Limits, clock), Plan: a.Plan})
	}
	if exhausted := accountusage.Check(facts.Harness, model, host, bound[provider], candidates, s.now()); exhausted != nil {
		return exhausted.Error()
	}
	return nil
}

// serverUsageFailure names the server in a refusal for an account with no
// usage left that the server raised itself (its own check runs when this
// computer's could not read the usage): its accounts and alternatives are
// the server's, so callers must keep the start on that server.
func serverUsageFailure(host string, err error) error {
	return relayServerUsageFailure(host, err, false)
}

// serverRestoreUsageFailure is serverUsageFailure for a restore. A session on
// a server restores on the account it has (this computer refuses --account
// for it), so the server's hint to start on another account is left out and
// what does work is named instead.
func serverRestoreUsageFailure(host string, err error) error {
	return relayServerUsageFailure(host, err, true)
}

func relayServerUsageFailure(host string, err error, restore bool) error {
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != accountusage.Code {
		return err
	}
	details := make(map[string]any, len(api.Details)+1)
	for k, v := range api.Details {
		details[k] = v
	}
	if server, _ := details["server"].(string); server == "" {
		details["server"] = host
	}
	message := api.Message
	if restore {
		// The server's own refusal ends with what to start on instead.
		if i := strings.Index(message, ". Start "); i >= 0 {
			message = message[:i+1]
		}
		message = strings.TrimSpace(message)
		if !strings.HasSuffix(message, ".") {
			message += "."
		}
		message += " A session on a server restores on the account it has: restore it anyway with " + accountusage.OverrideFlag + ", or wait for the reset."
	} else if !strings.Contains(message, "server "+host) {
		message += " Accounts there are named with --worker-host " + host + " --account <id>."
	}
	if !strings.Contains(message, "server "+host) {
		message = "On server " + host + ": " + message
	}
	return apierr.Conflict(api.Code, message, details)
}

// accountUsedUp reports a refusal for an account with no usage left.
func accountUsedUp(err error) bool {
	var api *apierr.Error
	return errors.As(err, &api) && api.Code == accountusage.Code
}

func routingRefused(err error) bool {
	var api *apierr.Error
	return errors.As(err, &api) && api.Code == "ROUTING_MANUAL_CHOICE_REQUIRED"
}

// serverSubscription reports a server account of provider that a start may
// run on without one being named: a subscription allowance. API keys,
// per-token sign-ins and usage-based plans bill by use, so they are never
// picked or offered automatically (an explicit --account still names them).
func serverSubscription(a remoteCodexAccount, provider domain.AgentAccountProvider) bool {
	return a.Provider == provider && a.Kind != domain.AgentAccountKindAPIKey && a.Kind != domain.AgentAccountKindMetered &&
		!smartrouting.MeteredPlan(a.Plan)
}

func subscriptionOf(accounts []remoteCodexAccount, id string) string {
	for _, a := range accounts {
		if a.ID == id {
			return domain.SubscriptionKey(a.Provider, a.Email)
		}
	}
	return ""
}

// sharedLoads counts, per account of host, the live workers that run on the
// same subscription elsewhere: on this computer and on the other servers.
func (s *Service) sharedLoads(ctx context.Context, host string, harness domain.AgentHarness, accounts []remoteCodexAccount) map[string]int {
	loads := map[string]int{}
	elsewhere := s.SubscriptionLoads(ctx, host)
	if s.localSubscriptionLoads != nil {
		local, err := s.localSubscriptionLoads(ctx, harness)
		if err != nil {
			s.log.Debug("worker hosts: cannot count this computer's workers by subscription", "error", err)
		}
		for key, n := range local {
			elsewhere[key] += n
		}
	}
	for _, a := range accounts {
		if key := domain.SubscriptionKey(a.Provider, a.Email); key != "" {
			loads[a.ID] += elsewhere[key]
		}
	}
	return loads
}

// SubscriptionLoads counts the live server workers per subscription key,
// leaving out those on except.
func (s *Service) SubscriptionLoads(ctx context.Context, except string) map[string]int {
	loads := map[string]int{}
	store, err := s.mirrorStore()
	if err != nil {
		return loads
	}
	workers, err := store.ListMirroredRemoteWorkers(ctx)
	if err != nil {
		s.log.Debug("worker hosts: cannot count server workers by subscription", "error", err)
		return loads
	}
	for _, worker := range workers {
		if worker.AccountKey != "" && worker.Host != except && !worker.Mirror.Gone && !factsOf(worker.Mirror.Snapshot).IsTerminated {
			loads[worker.AccountKey]++
		}
	}
	return loads
}

func (a *SpawnAccount) subscriptionKey() string {
	if a == nil {
		return ""
	}
	return a.subscription
}
