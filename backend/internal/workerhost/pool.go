package workerhost

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// poolRotation remembers the server each pool picked last, so ties rotate.
type poolRotation struct {
	mu   sync.Mutex
	last map[string]string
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
	free    int
	limit   int
}

// claimFromPool picks the pool server for a new worker and claims a slot on
// it. Servers that are unreachable, need sign-in or an update, or are full
// are skipped; of the rest the one with the largest share of free slots
// wins, and a tie goes to the next server after the one picked last. The
// claims of every candidate are held while the counts are read and the slot
// is taken, so concurrent spawns see each other and never overfill a server.
func (s *Service) claimFromPool(ctx context.Context, in SpawnInput) (*client, domain.WorkerHost, func(string), *domain.WorkerPoolChoice, error) {
	pool := poolMembers(in.Pool)
	var skipped []domain.WorkerPoolSkip
	skip := func(host string, err error) {
		skipped = append(skipped, poolSkip(host, err))
	}
	var candidates []*poolCandidate
	for _, name := range pool {
		c, host, err := s.clientFor(ctx, name)
		if err == nil {
			err = s.refuseHostState(ctx, host)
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

	key := strings.Join(pool, ",")
	chosen, tied := pickLeastLoaded(eligible, s.rotation.lastOf(key))
	release := chosen.claims.admit("", chosen.holders)
	unlock()
	s.rotation.record(key, chosen.host.Name)
	rule := domain.PoolRuleLeastLoaded
	if tied {
		rule = domain.PoolRuleRoundRobin
	}
	choice := &domain.WorkerPoolChoice{Pool: pool, Rule: rule, FreeSlots: chosen.free, WorkerLimit: chosen.limit, Skipped: skipped}
	return chosen.client, chosen.host, release, choice, nil
}

// countSlots reads a candidate's live workers and free slots, with its
// claims locked by the caller. A full server is an error.
func (s *Service) countSlots(ctx context.Context, candidate *poolCandidate) error {
	// Remove takes the claims lock too, so a host still registered here stays
	// registered until the claim is released.
	if _, err := s.host(ctx, candidate.host.Name); err != nil {
		return err
	}
	holders, err := s.liveWorkersOn(ctx, candidate.client)
	if err != nil {
		return apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not count the workers on server "+candidate.host.Name+": "+err.Error())
	}
	limit := workerLimitOf(candidate.host)
	starting := candidate.claims.inFlight(holders)
	if len(holders)+starting >= limit {
		return hostFullError(candidate.host.Name, limit, holders, starting)
	}
	candidate.holders, candidate.limit, candidate.free = holders, limit, limit-len(holders)-starting
	return nil
}

// pickLeastLoaded returns the candidate with the largest share of free
// slots. Among equals it takes the first, in name order, after last, and
// reports the tie.
func pickLeastLoaded(candidates []*poolCandidate, last string) (*poolCandidate, bool) {
	top := candidates[0]
	for _, candidate := range candidates[1:] {
		if loadCompare(candidate, top) > 0 {
			top = candidate
		}
	}
	best := make([]*poolCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if loadCompare(candidate, top) == 0 {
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

// loadCompare is above zero when a has the larger share of free slots,
// compared without division.
func loadCompare(a, b *poolCandidate) int {
	return a.free*b.limit - b.free*a.limit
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
