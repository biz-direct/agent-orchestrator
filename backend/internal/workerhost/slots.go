package workerhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// Variables so tests can shorten them.
var (
	// slotCountTimeout bounds the listing of a host's live workers behind a
	// slot claim.
	slotCountTimeout = 30 * time.Second
	// recountTimeout bounds the listing that refreshes a host's live-worker
	// count after this computer started, restored or stopped a worker there.
	recountTimeout = 5 * time.Second
)

// SlotHolder is a live worker holding one of a full host's slots.
type SlotHolder struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// AgeSeconds is how long the worker has existed; IdleSeconds how long
	// since its agent last did anything, 0 while it is working.
	AgeSeconds  int64 `json:"ageSeconds"`
	IdleSeconds int64 `json:"idleSeconds"`
	HasPR       bool  `json:"hasPr"`
	Parked      bool  `json:"-"`
}

// hostSlots serializes the slot claims on one host and remembers the claims
// still in flight, so a worker is counted once: as a claim until the host
// lists it, then as a listed worker.
type hostSlots struct {
	mu sync.Mutex
	// pending are the claims whose spawn or restore has not returned, oldest
	// first.
	pending []*slotClaim
	// done are the sessions claims started that returned while older claims
	// were still pending. Their rows are not a pending claim's.
	done map[string]bool
}

// slotClaim is one admitted spawn or restore. A restore knows its session id
// up front; a spawn learns it only when the host answers, so it keeps the ids
// the host listed when it was admitted instead.
type slotClaim struct {
	id          string
	seen        map[string]bool
	footprintGB float64
}

// inFlight counts the pending claims the host does not list yet. A restore is
// listed once its id is. A spawn's row can appear on the host before its
// request returns, and its id is unknown, so every listed worker that is new
// since the oldest pending spawn was admitted, and that no finished claim or
// pending restore accounts for, is taken to be one of the pending spawns. That
// can only under-count when something else starts workers on the host at the
// same moment.
func (h *hostSlots) inFlight(holders []SlotHolder) int {
	listed := make(map[string]bool, len(holders))
	for _, holder := range holders {
		listed[holder.ID] = true
	}
	restores := map[string]bool{}
	var spawns []*slotClaim
	unlisted := 0
	for _, claim := range h.pending {
		if claim.id == "" {
			spawns = append(spawns, claim)
			continue
		}
		restores[claim.id] = true
		if !listed[claim.id] {
			unlisted++
		}
	}
	if len(spawns) == 0 {
		return unlisted
	}
	appeared := 0
	for _, holder := range holders {
		if !spawns[0].seen[holder.ID] && !h.done[holder.ID] && !restores[holder.ID] {
			appeared++
		}
	}
	return unlisted + max(0, len(spawns)-appeared)
}

// slots holds each host's claim state, created on first use.
type slots struct {
	mu    sync.Mutex
	hosts map[string]*hostSlots
}

func (s *slots) of(host string) *hostSlots {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hosts == nil {
		s.hosts = map[string]*hostSlots{}
	}
	if s.hosts[host] == nil {
		s.hosts[host] = &hostSlots{}
	}
	return s.hosts[host]
}

// claimSlot admits one new live worker on the host or refuses with
// WORKER_HOST_FULL. Every live worker session on the host counts, whoever
// started it, and so do workers this daemon is still starting there that the
// host does not list yet. The returned release must be called once the spawn
// or restore has returned, with the id of the session it started or "" when
// it started none. self is the session a restore brings back; when it is
// already live it holds its own slot and nothing is claimed.
func (s *Service) claimSlot(ctx context.Context, c *client, host domain.WorkerHost, self string) (func(started string), error) {
	claims := s.slots.of(host.Name)
	claims.mu.Lock()
	defer claims.mu.Unlock()
	// Remove takes this lock too and refuses while a claim is pending, so a
	// host still registered here stays registered until the claim is released.
	// The limit enforced is the one stored now: the caller's copy of the host
	// was read before its checks, and the limit may have changed meanwhile.
	current, err := s.host(ctx, host.Name)
	if err != nil {
		return nil, err
	}
	holders, err := s.liveWorkersOn(ctx, c, host.Name)
	if err != nil {
		return nil, apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not count the workers on server "+host.Name+": "+err.Error())
	}
	for _, holder := range holders {
		if self != "" && holder.ID == self && (!c.autoLimit || current.Settings.AutoLimit.MemoryTarget == 0 || !holder.Parked) {
			return func(string) {}, nil
		}
	}
	capacity, err := s.availableSlots(ctx, c, current, holders, claims, self)
	if err != nil {
		return nil, err
	}
	return claims.admit(self, holders, capacity.footprintGB), nil
}

// workerLimitOf is the most live workers the host may run. Its one source of
// truth is this computer's registry (the host's settings, set when it is
// paired or with `ao worker-host set` / Settings > Servers); the host itself
// keeps no limit and does not enforce one. Every live worker session the
// host lists counts against it, whoever started it.
func workerLimitOf(host domain.WorkerHost) int {
	if host.Settings.WorkerLimit < 1 {
		return domain.DefaultWorkerHostWorkerLimit
	}
	return host.Settings.WorkerLimit
}

// admit records a claim against holders, the host's listed workers. The
// caller holds h.mu and has checked the host has a free slot.
func (claims *hostSlots) admit(self string, holders []SlotHolder, footprintGB float64) func(started string) {
	claim := &slotClaim{id: self, footprintGB: footprintGB, seen: make(map[string]bool, len(holders))}
	for _, holder := range holders {
		claim.seen[holder.ID] = true
	}
	claims.pending = append(claims.pending, claim)
	var once sync.Once
	return func(started string) {
		once.Do(func() {
			claims.mu.Lock()
			defer claims.mu.Unlock()
			for i, pending := range claims.pending {
				if pending == claim {
					claims.pending = append(claims.pending[:i], claims.pending[i+1:]...)
					break
				}
			}
			if len(claims.pending) == 0 {
				claims.done = nil
				return
			}
			if started != "" {
				if claims.done == nil {
					claims.done = map[string]bool{}
				}
				claims.done[started] = true
			}
		})
	}
}

// liveCounts tracks each host's last observed live workers and applies confirmed changes between listings.
type liveCounts struct {
	mu    sync.Mutex
	hosts map[string]*liveCount
}

type liveCount struct {
	mu               sync.Mutex
	ids              map[string]struct{}
	requested        uint64
	applied          uint64
	supportsCapacity bool
	resources        domain.WorkerHostResources
	footprints       []footprintSample
}

func (l *liveCounts) of(host string) *liveCount {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hosts == nil {
		l.hosts = map[string]*liveCount{}
	}
	if l.hosts[host] == nil {
		l.hosts[host] = &liveCount{}
	}
	return l.hosts[host]
}

func (l *liveCount) beginListing() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requested++
	return l.requested
}

func (l *liveCount) record(holders []SlotHolder, listing uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if listing < l.applied {
		return
	}
	l.applied = listing
	l.ids = make(map[string]struct{}, len(holders))
	for _, holder := range holders {
		l.ids[holder.ID] = struct{}{}
	}
}

func (l *liveCount) confirm(id string, live bool) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requested++
	l.applied = l.requested
	if live && l.ids != nil {
		l.ids[id] = struct{}{}
	} else {
		delete(l.ids, id)
	}
	return l.applied
}

func (l *liveCount) total() (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.ids), l.ids != nil
}

func (l *liveCounts) forget(host string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hosts, host)
}

func (s *Service) recount(ctx context.Context, c *client, host, id string, live bool) {
	count := s.counts.of(host)
	listing := count.confirm(id, live)
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recountTimeout)
		defer cancel()
		holders, err := s.readLiveWorkers(ctx, c, recountTimeout)
		if err != nil {
			s.log.Debug("worker hosts: recount live workers", "host", host, "error", err)
			return
		}
		if slices.ContainsFunc(holders, func(holder SlotHolder) bool { return holder.ID == id }) == live {
			count.record(holders, listing)
		}
	}()
}

// liveWorkersOn lists the host's live worker sessions as slot holders.
func (s *Service) liveWorkersOn(ctx context.Context, c *client, host string) ([]SlotHolder, error) {
	return s.listLiveWorkers(ctx, c, s.counts.of(host), slotCountTimeout)
}

// listLiveWorkers is the one count of a host's live workers, used by slot
// claims, pool placement and health checks alike: every session the host
// lists as a live worker, whatever it is doing (working, idle, waiting,
// parked, with or without a PR), and nothing else. It records the count as
// the host's newest.
func (s *Service) listLiveWorkers(ctx context.Context, c *client, live *liveCount, timeout time.Duration) ([]SlotHolder, error) {
	listing := live.beginListing()
	holders, err := s.readLiveWorkers(ctx, c, timeout)
	if err == nil {
		live.record(holders, listing)
	}
	return holders, err
}

func (s *Service) readLiveWorkers(ctx context.Context, c *client, timeout time.Duration) ([]SlotHolder, error) {
	count := *c
	count.timeout = timeout
	var listed struct {
		Sessions []struct {
			ID           string             `json:"id"`
			Kind         domain.SessionKind `json:"kind"`
			DisplayName  string             `json:"displayName"`
			IsTerminated bool               `json:"isTerminated"`
			CreatedAt    time.Time          `json:"createdAt"`
			Activity     struct {
				State          domain.ActivityState `json:"state"`
				LastActivityAt time.Time            `json:"lastActivityAt"`
			} `json:"activity"`
			PRs    []json.RawMessage      `json:"prs"`
			Parked *domain.SessionParking `json:"parked"`
		} `json:"sessions"`
	}
	if err := count.do(ctx, http.MethodGet, "/api/v1/sessions?kind=worker&active=true", nil, nil, &listed); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	holders := make([]SlotHolder, 0, len(listed.Sessions))
	for _, session := range listed.Sessions {
		if session.IsTerminated || (session.Kind != "" && session.Kind != domain.KindWorker) {
			continue
		}
		holder := SlotHolder{ID: session.ID, Name: session.DisplayName, HasPR: len(session.PRs) > 0, Parked: session.Parked != nil}
		holder.AgeSeconds = secondsSince(now, session.CreatedAt)
		if session.Activity.State != domain.ActivityActive {
			since := session.Activity.LastActivityAt
			if since.IsZero() {
				since = session.CreatedAt
			}
			holder.IdleSeconds = secondsSince(now, since)
		}
		holders = append(holders, holder)
	}
	return holders, nil
}

func secondsSince(now, then time.Time) int64 {
	if then.IsZero() || then.After(now) {
		return 0
	}
	return int64(now.Sub(then) / time.Second)
}

// hostFullError is the refusal of a new worker on a host whose live workers
// fill its limit. It names every slot holder so the caller can wait, stop
// one, or raise a stuck one; the worker is not started anywhere else.
func hostFullError(hostName string, limit int, holders []SlotHolder, starting int) error {
	parts := make([]string, 0, len(holders))
	for _, holder := range holders {
		label := holder.ID
		if holder.Name != "" && holder.Name != holder.ID {
			label += fmt.Sprintf(" %q", holder.Name)
		}
		pr := "no PR"
		if holder.HasPR {
			pr = "has a PR"
		}
		parts = append(parts, fmt.Sprintf("%s (alive %s, idle %s, %s)", label,
			shortDuration(time.Duration(holder.AgeSeconds)*time.Second),
			shortDuration(time.Duration(holder.IdleSeconds)*time.Second), pr))
	}
	taken := len(holders) + starting
	message := fmt.Sprintf("Server %s is full: %d of %d worker slots are taken", hostName, taken, limit)
	if len(parts) > 0 {
		message += " by " + strings.Join(parts, "; ")
	}
	if starting > 0 {
		message += fmt.Sprintf(", and %d more being started", starting)
	}
	message += ". The worker was not started, here or on this computer. Wait for a worker to finish or stop one, then try again."
	return apierr.Conflict("WORKER_HOST_FULL", message, map[string]any{
		"host": hostName, "workerLimit": limit, "liveWorkers": len(holders), "starting": starting, "workers": holders,
	})
}

// shortDuration renders a duration as "3d4h", "2h05m" or "7m".
func shortDuration(d time.Duration) string {
	if d < time.Minute {
		return "under 1m"
	}
	minutes := int64(d / time.Minute)
	days, hours, mins := minutes/(24*60), minutes/60%24, minutes%60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd%dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh%02dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}
