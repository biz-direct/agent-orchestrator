package workerhost

import (
	"context"
	"fmt"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// LiveWorker is a live worker that keeps its server from being removed.
type LiveWorker struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
}

// Remove forgets a host: its registry entry, its credential and what this
// daemon recorded about it. It does not contact the host to change anything.
//
// It is refused while the host has live workers this daemon placed there, or
// is still starting one, since removing it would leave them running with
// nothing on this computer tracking them. The mirror is read again first, so
// a worker that already finished does not block. A host that cannot be
// reached is judged by what it last reported.
//
// Destroyed workers do not block. Removal forgets this computer's record of
// them, so they can no longer be listed or revived from here; their
// conversation and branch stay on the host, which this computer no longer
// cleans up. Projects and the global default that named the host fall back to
// this computer (the placement's host is set to NULL on delete).
func (s *Service) Remove(ctx context.Context, name string) error {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	if _, err := s.host(ctx, name); err != nil {
		return err
	}
	unreachable := false
	if live, err := s.liveMirrored(ctx, name); err != nil {
		return err
	} else if len(live) > 0 {
		refresh, cancel := context.WithTimeout(ctx, liveReadTimeout)
		unreachable = s.SyncHost(refresh, name, false) != nil
		cancel()
	}
	// Holding the host's slot lock keeps a spawn from being admitted between
	// the check and the delete; claimSlot sees the host gone afterwards.
	claims := s.slots.of(name)
	claims.mu.Lock()
	defer claims.mu.Unlock()
	live, err := s.liveMirrored(ctx, name)
	if err != nil {
		return err
	}
	if len(live) > 0 || len(claims.pending) > 0 {
		return liveWorkersError(name, live, len(claims.pending), unreachable)
	}
	removed, err := s.registry.DeleteWorkerHost(ctx, name)
	if err != nil {
		return err
	}
	if !removed {
		return apierr.NotFound("WORKER_HOST_NOT_FOUND", "Unknown worker host")
	}
	m := s.mirrorState()
	m.mu.Lock()
	delete(m.owned, name)
	delete(m.pending, name)
	m.mu.Unlock()
	return s.credentials.remove(name)
}

// liveMirrored lists the host's live workers as the mirror last saw them. A
// daemon that keeps no index of remote workers has none to protect.
func (s *Service) liveMirrored(ctx context.Context, name string) ([]LiveWorker, error) {
	if _, ok := s.registry.(MirrorStore); !ok {
		return nil, nil
	}
	workers, err := s.LiveRemoteWorkers(ctx, name)
	if err != nil {
		return nil, err
	}
	out := make([]LiveWorker, 0, len(workers))
	for _, worker := range workers {
		out = append(out, liveWorkerOf(worker))
	}
	return out, nil
}

func liveWorkerOf(worker domain.MirroredRemoteWorker) LiveWorker {
	name := worker.DisplayName
	if snapshot := factsOf(worker.Mirror.Snapshot); snapshot.DisplayName != "" {
		name = snapshot.DisplayName
	}
	if name == worker.SessionID {
		name = ""
	}
	return LiveWorker{ID: worker.SessionID, Name: name, ProjectID: worker.LocalProjectID}
}

// liveWorkersError refuses the removal of a host that still runs workers,
// naming each one so they can be stopped first.
func liveWorkersError(hostName string, live []LiveWorker, starting int, unreachable bool) error {
	parts := make([]string, 0, len(live))
	for _, worker := range live {
		label := worker.ID
		if worker.Name != "" {
			label += fmt.Sprintf(" %q", worker.Name)
		}
		parts = append(parts, label)
	}
	var message string
	switch {
	case len(live) == 1:
		message = fmt.Sprintf("Server %s still has a live worker: %s", hostName, parts[0])
	case len(live) > 1:
		message = fmt.Sprintf("Server %s still has %d live workers: %s", hostName, len(live), strings.Join(parts, ", "))
	default:
		message = fmt.Sprintf("Server %s is starting a worker", hostName)
	}
	if len(live) > 0 && starting > 0 {
		message += fmt.Sprintf(", and %d more being started", starting)
	}
	message += ". Removing it would leave them running with nothing on this computer tracking them."
	if unreachable {
		message += " The server cannot be reached right now, so this is what it last reported."
	}
	message += " Stop each worker (ao session kill <id>) or wait for it to finish, then remove the server."
	if live == nil {
		live = []LiveWorker{}
	}
	return apierr.Conflict("WORKER_HOST_HAS_LIVE_WORKERS", message, map[string]any{
		"host": hostName, "liveWorkers": len(live), "starting": starting, "workers": live, "unreachable": unreachable,
	})
}
