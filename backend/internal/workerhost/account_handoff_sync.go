package workerhost

import (
	"context"
	"net/http"
	"sync"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const accountHandoffPath = "/api/v1/remote-host/account-handoff"

// The states of a host's copy of this computer's usage-limit handoff setting,
// as HostView.AccountHandoff shows them.
const (
	// HandoffFollows: the host has this computer's current setting.
	HandoffFollows = "follows"
	// HandoffPending: the host follows the setting but has not taken the
	// current one yet; it is sent again at the next check.
	HandoffPending = "pending"
	// HandoffNeedsUpdate: the host's release follows only its own setting.
	HandoffNeedsUpdate = "needs_update"
)

// handoffSyncs is what this computer last knows of each host's copy of its
// handoff setting. It is kept in memory: after a restart every host is sent
// the setting at its first check.
type handoffSyncs struct {
	mu    sync.Mutex
	hosts map[string]handoffSync
	// sending holds, per host, each send with the read of the setting it
	// sends, so two quick changes never reach a host in the wrong order and a
	// stalled host does not hold up the others.
	sending map[string]*sync.Mutex
}

func (h *handoffSyncs) sendLock(name string) *sync.Mutex {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sending == nil {
		h.sending = map[string]*sync.Mutex{}
	}
	lock, ok := h.sending[name]
	if !ok {
		lock = &sync.Mutex{}
		h.sending[name] = lock
	}
	return lock
}

type handoffSync struct {
	supported bool
	sent      *bool
}

func (h *handoffSyncs) get(name string) (handoffSync, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state, ok := h.hosts[name]
	return state, ok
}

// forget drops what this computer knows of a host's copy, after the host is
// removed or paired again, so it is sent the setting at its next check.
func (h *handoffSyncs) forget(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.hosts, name)
}

func (h *handoffSyncs) set(name string, state handoffSync) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hosts == nil {
		h.hosts = map[string]handoffSync{}
	}
	h.hosts[name] = state
}

// accountHandoffSetting is this computer's setting; false when it has no
// settings to read, in which case nothing is sent.
func (s *Service) accountHandoffSetting(ctx context.Context) (on, known bool) {
	if s.workerRules == nil {
		return false, false
	}
	settings, err := s.workerRules.Get(ctx)
	if err != nil {
		return false, false
	}
	return settings.AccountHandoff, true
}

// syncAccountHandoff gives a host that follows this computer's handoff
// setting the current one, for every live worker this computer placed there,
// also those placed before the host could take it. It is sent when the host
// does not have it yet, as far as this computer knows.
func (s *Service) syncAccountHandoff(ctx context.Context, c *client, name string, supported bool) {
	if !supported {
		s.handoffs.set(name, handoffSync{})
		return
	}
	lock := s.handoffs.sendLock(name)
	lock.Lock()
	defer lock.Unlock()
	on, known := s.accountHandoffSetting(ctx)
	if !known {
		return
	}
	state, _ := s.handoffs.get(name)
	if state.supported && state.sent != nil && *state.sent == on {
		return
	}
	state.supported, state.sent = true, nil
	if err := c.do(ctx, http.MethodPut, accountHandoffPath, nil, map[string]bool{"enabled": on}, nil); err != nil {
		s.log.Warn("worker hosts: could not send the handoff setting", "host", name, "error", err)
	} else {
		state.sent = &on
	}
	s.handoffs.set(name, state)
}

// settleAccountHandoff runs after a spawn or restore that sent the handoff
// setting in its headers, whatever its outcome. A setting that changed
// meanwhile may have reached the host before the new worker existed, so the
// host is sent the current one again.
func (s *Service) settleAccountHandoff(ctx context.Context, c *client, name string, headers map[string]string) {
	sent, ok := headers[domain.WorkerAccountHandoffHeader]
	if !ok {
		return
	}
	ctx = context.WithoutCancel(ctx)
	on, known := s.accountHandoffSetting(ctx)
	if !known || handoffHeader(on) == sent {
		return
	}
	s.handoffs.forget(name)
	s.syncAccountHandoff(ctx, c, name, true)
}

// PushAccountHandoff sends this computer's handoff setting to every host that
// follows it, after the setting changed. A host it cannot reach takes it at
// its next check.
func (s *Service) PushAccountHandoff(ctx context.Context) {
	hosts, err := s.registry.ListWorkerHosts(ctx)
	if err != nil {
		s.log.Warn("worker hosts: list hosts", "error", err)
		return
	}
	for _, host := range hosts {
		if ctx.Err() != nil {
			return
		}
		c, _, err := s.clientFor(ctx, host.Name)
		if err != nil {
			continue
		}
		c.timeout = healthTimeout
		identity, err := readHostIdentity(ctx, c)
		if err != nil {
			continue
		}
		s.syncAccountHandoff(ctx, c, host.Name, identity.WorkerHostLimitRecovery >= LimitRecoveryCapability)
	}
}

// accountHandoffView is the host's state for HostView.AccountHandoff; empty
// before this computer has checked the host.
func (s *Service) accountHandoffView(ctx context.Context, name string) string {
	state, checked := s.handoffs.get(name)
	switch {
	case !checked:
		return ""
	case !state.supported:
		return HandoffNeedsUpdate
	}
	on, known := s.accountHandoffSetting(ctx)
	if known && state.sent != nil && *state.sent == on {
		return HandoffFollows
	}
	return HandoffPending
}
