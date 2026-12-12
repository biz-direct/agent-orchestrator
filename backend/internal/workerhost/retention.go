package workerhost

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// retentionSweepInterval is how often each connected host is asked to delete
// the workers past its retention period. A variable so tests can shorten it.
var retentionSweepInterval = time.Hour

// expiredWorker is a host's answer for one worker past its retention period.
type expiredWorker struct {
	SessionID    string    `json:"sessionId"`
	TerminatedAt time.Time `json:"terminatedAt"`
	Deleted      bool      `json:"deleted"`
	Reason       string    `json:"reason"`
}

// RemovedWorkerStore remembers the workers of hosts this computer removed.
type RemovedWorkerStore interface {
	GetRemovedRemoteWorker(ctx context.Context, sessionID string) (domain.RemovedRemoteWorker, bool, error)
}

func retentionDays(host domain.WorkerHost) int {
	if host.Settings.RetentionDays > 0 {
		return host.Settings.RetentionDays
	}
	return domain.DefaultWorkerHostRetentionDays
}

// expireOnHost has the host delete the workers it keeps past its retention
// period, with their conversation and local branch, and records the deleted
// ones this computer placed as gone. It returns every expired worker by id,
// including ones the host could not delete yet.
func (s *Service) expireOnHost(ctx context.Context, c *client, host domain.WorkerHost) (map[string]expiredWorker, error) {
	var answer struct {
		Expired []expiredWorker `json:"expired"`
	}
	body := map[string]any{"retentionDays": retentionDays(host)}
	if err := c.do(ctx, http.MethodPost, "/api/v1/sessions/expire-delegated", nil, body, &answer); err != nil {
		return nil, err
	}
	expired := make(map[string]expiredWorker, len(answer.Expired))
	for _, worker := range answer.Expired {
		expired[worker.SessionID] = worker
		if worker.Reason != "" {
			s.log.Info("worker hosts: expired worker or its branch kept", "host", host.Name, "session", worker.SessionID, "deleted", worker.Deleted, "reason", worker.Reason)
		}
	}
	if len(expired) == 0 {
		return expired, nil
	}
	store, err := s.mirrorStore()
	if err != nil {
		return expired, nil //nolint:nilerr // without an index there is nothing to mark
	}
	workers, err := store.ListMirroredRemoteWorkers(ctx)
	if err != nil {
		return expired, err
	}
	for _, worker := range workers {
		if worker.Host == host.Name && !worker.Mirror.Gone && expired[worker.SessionID].Deleted {
			s.recordGone(ctx, worker)
		}
	}
	return expired, nil
}

// sweepRetention asks a connected host to expire its workers, at most once
// per retentionSweepInterval.
func (s *Service) sweepRetention(ctx context.Context, name string) {
	m := s.mirrorState()
	now := s.now()
	m.mu.Lock()
	if last, ok := m.swept[name]; ok && now.Sub(last) < retentionSweepInterval {
		m.mu.Unlock()
		return
	}
	m.swept[name] = now
	m.mu.Unlock()
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return
	}
	if _, err := s.expireOnHost(ctx, c, host); err != nil {
		s.log.Debug("worker hosts: expire workers past retention", "host", name, "error", err)
	}
}

// refuseRevival refuses to restore a worker its host no longer keeps: one the
// host has deleted, or one past the host's retention period.
func (s *Service) refuseRevival(ctx context.Context, c *client, host domain.WorkerHost, worker domain.MirroredRemoteWorker) error {
	details := map[string]any{"host": host.Name, "sessionId": worker.SessionID, "retentionDays": retentionDays(host)}
	expired, err := s.expireOnHost(ctx, c, host)
	if err != nil {
		var remote *RemoteError
		if !errors.As(err, &remote) && !timedOut(err) {
			return forwardFailure(err)
		}
		s.log.Debug("worker hosts: expire before restore", "host", host.Name, "error", err)
	}
	if past, ok := expired[worker.SessionID]; ok {
		details["deleted"] = past.Deleted
		message := fmt.Sprintf("Worker %s was destroyed on server %s more than %d days ago, the server's retention period, so it is no longer available to restore.",
			worker.SessionID, host.Name, retentionDays(host))
		if past.Reason != "" {
			details["reason"] = past.Reason
			message += fmt.Sprintf(" The server reported %q.", past.Reason)
		}
		return apierr.New(apierr.KindNotFound, "WORKER_HOST_SESSION_EXPIRED", message+" Start a new worker instead.", details)
	}
	if worker.Mirror.Gone {
		return goneRefusal(host, worker)
	}
	return nil
}

func goneRefusal(host domain.WorkerHost, worker domain.MirroredRemoteWorker) error {
	details := map[string]any{"host": host.Name, "sessionId": worker.SessionID, "retentionDays": retentionDays(host)}
	if worker.Mirror.GoneReason != "" {
		details["reason"] = worker.Mirror.GoneReason
	}
	return apierr.New(apierr.KindNotFound, "WORKER_HOST_SESSION_GONE", goneMessage(host, worker), details)
}

func goneMessage(host domain.WorkerHost, worker domain.MirroredRemoteWorker) string {
	if reason := worker.Mirror.GoneReason; reason != "" {
		return fmt.Sprintf("Server %s no longer has worker %s, so it is no longer available to restore: %s. Start a new worker instead.", host.Name, worker.SessionID, reason)
	}
	sessionID := worker.SessionID
	return fmt.Sprintf("Server %s no longer has worker %s, so it is no longer available to restore: a destroyed worker is kept there for %d days and then deleted. Start a new worker instead.",
		host.Name, sessionID, retentionDays(host))
}

// removedHostError is the refusal for a worker whose host this computer
// removed, so it can no longer be reached or restored from here; nil for any
// other id.
func (s *Service) removedHostError(ctx context.Context, sessionID string) (refusal, err error) {
	store, ok := s.registry.(RemovedWorkerStore)
	if !ok {
		return nil, nil
	}
	removed, found, err := store.GetRemovedRemoteWorker(ctx, sessionID)
	if err != nil || !found {
		return nil, err
	}
	return apierr.New(apierr.KindNotFound, "WORKER_HOST_REMOVED",
		fmt.Sprintf("Worker %s ran on server %s, which was removed from this computer, so it can no longer be reached or restored from here. Start a new worker instead.", sessionID, removed.Host),
		map[string]any{"host": removed.Host, "sessionId": sessionID}), nil
}

func timedOut(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout()
}
