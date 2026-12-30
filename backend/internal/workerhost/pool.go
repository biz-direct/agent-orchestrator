package workerhost

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// Variables so tests can shorten them.
var (
	// poolFailureCooldown is how long a server that failed to start a
	// project's pool worker is picked only when no other server can be.
	poolFailureCooldown = 2 * time.Minute
	// poolRequestTTL is how long a pool spawn's request id keeps its server.
	poolRequestTTL = time.Hour
)

// poolRotation remembers the server each pool picked last, so ties rotate,
// and the servers that recently failed to start a project's worker.
type poolRotation struct {
	mu     sync.Mutex
	last   map[string]string
	failed map[string]time.Time
}

func failureKey(host, projectID string) string { return host + "\x00" + projectID }

func (r *poolRotation) recordFailure(host, projectID string, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed == nil {
		r.failed = map[string]time.Time{}
	}
	r.failed[failureKey(host, projectID)] = at
}

func (r *poolRotation) coolingDown(host, projectID string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.failed[failureKey(host, projectID)]
	return ok && now.Sub(at) < poolFailureCooldown
}

// poolRequests keeps each pool spawn's server by client request id, so a
// retried request reaches the server the first attempt went to, which
// dedupes it, and never starts a second worker elsewhere.
type poolRequests struct {
	mu      sync.Mutex
	entries map[string]*poolRequest
}

type poolRequest struct {
	mu sync.Mutex
	at time.Time
	// host is set once a session request may have reached it; sessionID
	// once the worker started there.
	host      string
	sessionID string
}

// lock returns the request's entry, held until unlock, so attempts with one
// id run one at a time.
func (r *poolRequests) lock(id string, now time.Time) (*poolRequest, func()) {
	r.mu.Lock()
	if r.entries == nil {
		r.entries = map[string]*poolRequest{}
	}
	for key, entry := range r.entries {
		if now.Sub(entry.at) > poolRequestTTL {
			delete(r.entries, key)
		}
	}
	entry := r.entries[id]
	if entry == nil {
		entry = &poolRequest{at: now}
		r.entries[id] = entry
	}
	r.mu.Unlock()
	entry.mu.Lock()
	return entry, entry.mu.Unlock
}

// spawnInPool starts a worker on a pool server. A server that refuses before
// any worker exists there (it cannot clone the project, take the rules, or
// start the session) is skipped and the next one is tried; the refusal of a
// pool where every server failed lists each reason. A request id the pool
// placed before goes back to the same server.
func (s *Service) spawnInPool(ctx context.Context, in SpawnInput) (RemoteSession, error) {
	var request *poolRequest
	if id := strings.TrimSpace(in.ClientRequestID); id != "" {
		entry, unlock := s.requests.lock(id, s.now())
		defer unlock()
		request = entry
		switch {
		case entry.sessionID != "":
			return s.GetRemoteSession(ctx, entry.sessionID)
		case entry.host != "":
			retry := in
			retry.Host, retry.Pool = entry.host, nil
			return s.SpawnRemoteSession(ctx, retry)
		}
	}
	var failed []domain.WorkerPoolSkip
	// usedUp is the first server's refusal for an account with no usage left.
	// When every server that was tried refused so, it is the answer, so the
	// caller can still start anyway or wait for the reset.
	var usedUp error
	usedUpEverywhere := true
	for {
		c, host, release, choice, err := s.claimFromPool(ctx, in, failed)
		if err != nil {
			if usedUp != nil && usedUpEverywhere {
				return RemoteSession{}, usedUp
			}
			return RemoteSession{}, err
		}
		sending := func() {
			if request != nil {
				request.host = host.Name
			}
		}
		rs, retryable, err := s.startWorker(ctx, c, host, release, choice, in, sending)
		if err == nil {
			if request != nil {
				request.sessionID = rs.ID
			}
			return rs, nil
		}
		if !retryable {
			return RemoteSession{}, err
		}
		if request != nil {
			request.host = ""
		}
		if accountUsedUp(err) || routingRefused(err) {
			// The server is healthy: its accounts for this agent are used up,
			// or no approved choice can run there, so it is not rotated away
			// from as a failing server.
			if usedUp == nil {
				usedUp = err
			}
		} else {
			usedUpEverywhere = false
			s.rotation.recordFailure(host.Name, in.LocalProjectID, s.now())
		}
		s.log.Warn("worker hosts: pool server could not start the worker; trying the next", "host", host.Name, "project", in.LocalProjectID, "error", err)
		failed = append(failed, poolSkip(host.Name, err))
	}
}

func (r *poolRotation) lastOf(pool string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last[pool]
}

func (r *poolRotation) record(pool, host string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = map[string]string{}
	}
	r.last[pool] = host
}

// poolCandidate is a pool server that passed the checks made before its
// slots are counted.
type poolCandidate struct {
	host   domain.WorkerHost
	client *client
	claims *hostSlots
	// Filled while the claims are locked.
	holders []SlotHolder
	slotCapacity
}

// claimFromPool picks the pool server for a new worker and claims a slot on
// it. Servers that are unreachable, need sign-in or an update, or are full
// are skipped; of the rest the one with the largest share of free slots
// wins, and a tie goes to the next server after the one picked last. The
// claims of every candidate are held while the counts are read and the slot
// is taken, so concurrent spawns see each other and never overfill a server.
func (s *Service) claimFromPool(ctx context.Context, in SpawnInput, failed []domain.WorkerPoolSkip) (*client, domain.WorkerHost, func(string), *domain.WorkerPoolChoice, error) {
	pool := poolMembers(in.Pool)
	skipped := slices.Clone(failed)
	skip := func(host string, err error) {
		skipped = append(skipped, poolSkip(host, err))
	}
	var candidates []*poolCandidate
	for _, name := range pool {
		if slices.ContainsFunc(failed, func(f domain.WorkerPoolSkip) bool { return f.Host == name }) {
			continue
		}
		c, host, err := s.clientFor(ctx, name)
		if err == nil {
			err = s.refuseHostState(ctx, host)
		}
		if err == nil {
			err = s.refuseAgentSignIn(ctx, host, in.Harness)
		}
		if err == nil {
			err = s.requireProtocol(ctx, c, host.Name)
		}
		if err != nil {
			skip(name, err)
			continue
		}
		candidates = append(candidates, &poolCandidate{host: host, client: c, claims: s.slots.of(name)})
	}
	if len(candidates) == 0 {
		return nil, domain.WorkerHost{}, nil, nil, poolRefusal(pool, skipped)
	}
	var routes map[string]*domain.RoutePreviewResult
	if in.Route != nil {
		kept, routed, refusal := s.routePool(ctx, in, candidates, skip)
		if refusal != nil {
			return nil, domain.WorkerHost{}, nil, nil, refusal
		}
		candidates, routes = kept, routed
	}
	// The project checks do not depend on the server: a failure refuses the
	// spawn on every one of them.
	if err := s.preflightProject(ctx, candidates[0].host.Name, in); err != nil {
		return nil, domain.WorkerHost{}, nil, nil, err
	}

	for _, candidate := range candidates {
		candidate.claims.mu.Lock()
	}
	unlocked := false
	unlock := func() {
		if unlocked {
			return
		}
		unlocked = true
		for _, candidate := range candidates {
			candidate.claims.mu.Unlock()
		}
	}
	defer unlock()

	errs := make([]error, len(candidates))
	var wg sync.WaitGroup
	for i, candidate := range candidates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.countSlots(ctx, candidate)
		}()
	}
	wg.Wait()
	var eligible []*poolCandidate
	for i, candidate := range candidates {
		if errs[i] != nil {
			skip(candidate.host.Name, errs[i])
			continue
		}
		eligible = append(eligible, candidate)
	}
	slices.SortFunc(skipped, func(a, b domain.WorkerPoolSkip) int { return strings.Compare(a.Host, b.Host) })
	if len(eligible) == 0 {
		return nil, domain.WorkerHost{}, nil, nil, poolRefusal(pool, skipped)
	}

	// A server that just failed to start this project's worker is picked
	// only when no other server can take it.
	now := s.now()
	fresh := slices.DeleteFunc(slices.Clone(eligible), func(c *poolCandidate) bool {
		return s.rotation.coolingDown(c.host.Name, in.LocalProjectID, now)
	})
	if len(fresh) > 0 {
		eligible = fresh
	}
	key := strings.Join(pool, ",")
	rule := domain.PoolRuleLeastLoaded
	if best := bestRouted(eligible, routes); len(routes) > 0 && len(best) < len(eligible) {
		eligible, rule = best, domain.PoolRuleMostUsage
	}
	chosen, tied := pickLeastLoaded(eligible, s.rotation.lastOf(key))
	release := chosen.claims.admit("", chosen.holders, chosen.footprintGB)
	unlock()
	s.rotation.record(key, chosen.host.Name)
	if tied && rule == domain.PoolRuleLeastLoaded {
		rule = domain.PoolRuleRoundRobin
	}
	choice := &domain.WorkerPoolChoice{Pool: pool, Rule: rule, FreeSlots: chosen.free, WorkerLimit: chosen.limit, Skipped: skipped}
	if chosen.budgetGB > 0 {
		choice.HeadroomGB = &chosen.headroomGB
	}
	return chosen.client, chosen.host, release, choice, nil
}

// countSlots reads a candidate's live workers and free slots, with its
// claims locked by the caller. A full server is an error.
func (s *Service) countSlots(ctx context.Context, candidate *poolCandidate) error {
	// Remove takes the claims lock too, so a host still registered here stays
	// registered until the claim is released.
	current, err := s.host(ctx, candidate.host.Name)
	if err != nil {
		return err
	}
	holders, err := s.liveWorkersOn(ctx, candidate.client, candidate.host.Name)
	if err != nil {
		return apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not count the workers on server "+candidate.host.Name+": "+err.Error())
	}
	candidate.holders = holders
	candidate.slotCapacity, err = s.availableSlots(ctx, candidate.client, current, holders, candidate.claims, "")
	return err
}

// pickLeastLoaded returns the candidate with the largest share of free
// slots. Among equals it takes the first, in name order, after last, and
// reports the tie.
func pickLeastLoaded(candidates []*poolCandidate, last string) (*poolCandidate, bool) {
	mixed := slices.ContainsFunc(candidates, func(c *poolCandidate) bool { return c.budgetGB > 0 }) &&
		slices.ContainsFunc(candidates, func(c *poolCandidate) bool { return c.limit > 0 })
	top := candidates[0]
	for _, candidate := range candidates[1:] {
		if loadCompare(candidate, top, mixed) > 0 {
			top = candidate
		}
	}
	best := make([]*poolCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if loadCompare(candidate, top, mixed) == 0 {
			best = append(best, candidate)
		}
	}
	slices.SortFunc(best, func(a, b *poolCandidate) int { return strings.Compare(a.host.Name, b.host.Name) })
	if len(best) == 1 {
		return best[0], false
	}
	for _, candidate := range best {
		if candidate.host.Name > last {
			return candidate, true
		}
	}
	return best[0], true
}

func loadCompare(a, b *poolCandidate, mixed bool) int {
	if mixed {
		return cmp.Compare(headroomShare(a), headroomShare(b))
	}
	if a.budgetGB > 0 {
		return cmp.Compare(a.headroomGB, b.headroomGB)
	}
	return cmp.Compare(a.free*b.limit, b.free*a.limit)
}

func headroomShare(c *poolCandidate) float64 {
	if c.budgetGB > 0 {
		return c.headroomGB / c.budgetGB
	}
	return float64(c.free) / float64(c.limit)
}

// poolMembers is the pool's distinct server names in name order.
func poolMembers(pool []string) []string {
	members := make([]string, 0, len(pool))
	for _, name := range pool {
		name = strings.TrimSpace(name)
		if name != "" && !slices.Contains(members, name) {
			members = append(members, name)
		}
	}
	slices.Sort(members)
	return members
}

func poolSkip(host string, err error) domain.WorkerPoolSkip {
	skip := domain.WorkerPoolSkip{Host: host, Code: "WORKER_HOST_UNAVAILABLE", Reason: err.Error()}
	var api *apierr.Error
	if errors.As(err, &api) {
		skip.Code, skip.Reason = api.Code, api.Message
	}
	return skip
}

// poolRefusal is the refusal of a worker no pool server can take. It gives
// every server's reason; the worker is not started anywhere.
func poolRefusal(pool []string, skipped []domain.WorkerPoolSkip) error {
	reasons := make([]string, 0, len(skipped))
	for _, skip := range skipped {
		reasons = append(reasons, fmt.Sprintf("%s: %s", skip.Host, strings.TrimSuffix(skip.Reason, ".")))
	}
	message := "No server in the pool can take this worker"
	if len(reasons) > 0 {
		message += ". " + strings.Join(reasons, ". ")
	}
	message += ". The worker was not started, here or on this computer."
	return apierr.Conflict("WORKER_HOST_POOL_UNAVAILABLE", message, map[string]any{"pool": pool, "servers": skipped})
}
