package workerhost

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// Variables so tests can shorten them.
var (
	// mirrorPollInterval is how often every host's workers are read again, in
	// case an event was missed.
	mirrorPollInterval = 30 * time.Second
	// terminatedRecheckInterval spaces out reads of a terminated worker,
	// which only changes when it is restored.
	terminatedRecheckInterval = 5 * time.Minute
	// eventRetryInterval is the wait before reconnecting a host's event stream.
	eventRetryInterval = 5 * time.Second
	// eventSyncDelay gathers a burst of events into one read per session.
	eventSyncDelay = 500 * time.Millisecond
)

const maxEventLine = 4 << 20

// mirror is the in-memory side of the remote-worker mirror: which hosts have
// a live event stream, and which sessions are waiting to be read again.
type mirror struct {
	mu      sync.Mutex
	streams map[string]context.CancelFunc
	pending map[string]map[string]bool
	kick    chan struct{}
	owned   map[string]map[string]bool
	swept   map[string]time.Time
}

func (s *Service) mirrorState() *mirror {
	s.mirrorOnce.Do(func() {
		s.mirror = &mirror{
			streams: map[string]context.CancelFunc{},
			pending: map[string]map[string]bool{},
			kick:    make(chan struct{}, 1),
			owned:   map[string]map[string]bool{},
			swept:   map[string]time.Time{},
		}
	})
	return s.mirror
}

// syncWorker reads one remote worker from its host and records the result:
// its view, or that the host no longer has it. A host that cannot be reached
// leaves the mirror as it was and returns the error.
func (s *Service) syncWorker(ctx context.Context, c *client, worker domain.MirroredRemoteWorker) (domain.MirroredRemoteWorker, error) {
	var got struct {
		Session json.RawMessage `json:"session"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/sessions/"+url.PathEscape(worker.SessionID), nil, nil, &got)
	var remote *RemoteError
	if errors.As(err, &remote) && remote.Status == http.StatusNotFound {
		return s.recordGone(ctx, worker), nil
	}
	if err != nil {
		return worker, err
	}
	return s.recordSnapshot(ctx, worker, got.Session), nil
}

func (s *Service) recordSnapshot(ctx context.Context, worker domain.MirroredRemoteWorker, snapshot json.RawMessage) domain.MirroredRemoteWorker {
	if len(snapshot) == 0 || factsOf(snapshot).ID != worker.SessionID || worker.Mirror.GoneReason != "" {
		return worker
	}
	now := s.now().UTC()
	worker.Mirror = domain.RemoteWorkerMirror{Snapshot: snapshot, SyncedAt: &now}
	s.saveMirror(ctx, worker)
	return worker
}

func (s *Service) recordGone(ctx context.Context, worker domain.MirroredRemoteWorker) domain.MirroredRemoteWorker {
	now := s.now().UTC()
	worker.Mirror.Gone = true
	worker.Mirror.SyncedAt = &now
	s.saveMirror(ctx, worker)
	return worker
}

func (s *Service) saveMirror(ctx context.Context, worker domain.MirroredRemoteWorker) {
	store, err := s.mirrorStore()
	if err != nil {
		return
	}
	if err := store.UpdateRemoteWorkerMirror(ctx, worker.Host, worker.SessionID, worker.Mirror); err != nil {
		s.log.Warn("worker hosts: record remote worker", "host", worker.Host, "session", worker.SessionID, "error", err)
	}
}

// SyncHost reads again every worker this daemon placed on the host. With
// full set it also reads terminated workers, as after a reconnect.
func (s *Service) SyncHost(ctx context.Context, name string, full bool) error {
	store, err := s.mirrorStore()
	if err != nil {
		return err
	}
	c, _, err := s.clientFor(ctx, name)
	if err != nil {
		return err
	}
	workers, err := store.ListMirroredRemoteWorkers(ctx)
	if err != nil {
		return err
	}
	owned := map[string]bool{}
	for _, worker := range workers {
		if worker.Host == name && !worker.Mirror.Gone {
			owned[worker.SessionID] = true
		}
	}
	// The owned set is recorded before any read, so a worker that fails to
	// read cannot stop the host's events from being followed.
	m := s.mirrorState()
	m.mu.Lock()
	m.owned[name] = owned
	m.mu.Unlock()
	now := s.now()
	for _, worker := range workers {
		if !owned[worker.SessionID] || worker.Host != name {
			continue
		}
		recent := worker.Mirror.SyncedAt != nil && now.Sub(*worker.Mirror.SyncedAt) < terminatedRecheckInterval
		if !full && recent && factsOf(worker.Mirror.Snapshot).IsTerminated {
			continue
		}
		if _, err := s.syncWorker(ctx, c, worker); err != nil {
			// The server answered for this worker alone; the others are still
			// read. Anything else means the server itself is out of reach.
			var remote *RemoteError
			if !errors.As(err, &remote) {
				return err
			}
			s.log.Warn("worker hosts: mirror session", "host", name, "session", worker.SessionID, "error", err)
		}
	}
	return nil
}

// RunMirror keeps the mirror of every host's workers current until ctx ends:
// each host's event stream triggers reads of the sessions it names, a poll
// reads every worker again, and a host that comes back is reconciled in full.
func (s *Service) RunMirror(ctx context.Context) {
	m := s.mirrorState()
	poll := time.NewTicker(mirrorPollInterval)
	defer poll.Stop()
	flush := time.NewTimer(eventSyncDelay)
	defer flush.Stop()
	lastState := map[string]domain.WorkerHostState{}
	s.pollHosts(ctx, lastState)
	for {
		select {
		case <-ctx.Done():
			m.mu.Lock()
			for _, cancel := range m.streams {
				cancel()
			}
			m.streams = map[string]context.CancelFunc{}
			m.mu.Unlock()
			return
		case <-poll.C:
			s.pollHosts(ctx, lastState)
		case <-m.kick:
			flush.Reset(eventSyncDelay)
		case <-flush.C:
			s.syncPending(ctx)
		}
	}
}

// pollHosts starts or stops event streams to match the registry and reads
// every reachable host's workers, in full for one that was not connected.
func (s *Service) pollHosts(ctx context.Context, lastState map[string]domain.WorkerHostState) {
	hosts, err := s.registry.ListWorkerHosts(ctx)
	if err != nil {
		s.log.Warn("worker hosts: list hosts for the mirror", "error", err)
		return
	}
	m := s.mirrorState()
	present := map[string]bool{}
	for _, host := range hosts {
		present[host.Name] = true
		m.mu.Lock()
		_, streaming := m.streams[host.Name]
		if !streaming {
			streamCtx, cancel := context.WithCancel(ctx)
			m.streams[host.Name] = cancel
			go s.followEvents(streamCtx, host.Name)
		}
		m.mu.Unlock()
		state := hostState(host)
		previous, seen := lastState[host.Name]
		lastState[host.Name] = state
		if state == domain.WorkerHostStateUnreachable {
			continue
		}
		full := !seen || previous != domain.WorkerHostStateConnected
		if err := s.SyncHost(ctx, host.Name, full); err != nil {
			s.log.Debug("worker hosts: mirror host", "host", host.Name, "error", err)
			continue
		}
		s.sweepRetention(ctx, host.Name)
	}
	m.mu.Lock()
	for name, cancel := range m.streams {
		if present[name] {
			continue
		}
		cancel()
		delete(m.streams, name)
		delete(m.owned, name)
		delete(m.swept, name)
		delete(lastState, name)
	}
	m.mu.Unlock()
}

// followEvents reads a host's event stream, reconnecting until ctx ends. Each
// connection starts at the stream's head and reconciles the host in full, so
// nothing changed while it was disconnected is missed.
func (s *Service) followEvents(ctx context.Context, name string) {
	for ctx.Err() == nil {
		err := s.readEvents(ctx, name)
		if ctx.Err() != nil {
			return
		}
		s.log.Debug("worker hosts: event stream ended", "host", name, "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(eventRetryInterval):
		}
	}
}

func (s *Service) readEvents(ctx context.Context, name string) error {
	c, _, err := s.clientFor(ctx, name)
	if err != nil {
		return err
	}
	stream := *c
	stream.timeout = 0
	resp, err := stream.send(ctx, http.MethodGet, "/api/v1/events?after=latest", map[string]string{"Accept": "text/event-stream"}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return &RemoteError{Status: resp.StatusCode}
	}
	if err := s.SyncHost(ctx, name, true); err != nil {
		s.log.Debug("worker hosts: reconcile after connect", "host", name, "error", err)
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64<<10), maxEventLine)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		var event struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(data)), &event) == nil && event.SessionID != "" {
			s.requestSync(name, event.SessionID)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errors.New("event stream closed")
}

// watchSession adds a session this daemon just placed to the host's owned set.
func (s *Service) watchSession(host, sessionID string) {
	m := s.mirrorState()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.owned[host] == nil {
		m.owned[host] = map[string]bool{}
	}
	m.owned[host][sessionID] = true
}

// requestSync queues a read of one session, if it is a worker this daemon
// placed on that host.
func (s *Service) requestSync(host, sessionID string) {
	m := s.mirrorState()
	m.mu.Lock()
	if !m.owned[host][sessionID] {
		m.mu.Unlock()
		return
	}
	if m.pending[host] == nil {
		m.pending[host] = map[string]bool{}
	}
	m.pending[host][sessionID] = true
	m.mu.Unlock()
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

func (s *Service) syncPending(ctx context.Context) {
	m := s.mirrorState()
	m.mu.Lock()
	pending := m.pending
	m.pending = map[string]map[string]bool{}
	m.mu.Unlock()
	store, err := s.mirrorStore()
	if err != nil {
		return
	}
	workers, err := store.ListMirroredRemoteWorkers(ctx)
	if err != nil {
		s.log.Debug("worker hosts: list remote workers", "error", err)
		return
	}
	byHost := map[string]map[string]domain.MirroredRemoteWorker{}
	for _, worker := range workers {
		if byHost[worker.Host] == nil {
			byHost[worker.Host] = map[string]domain.MirroredRemoteWorker{}
		}
		byHost[worker.Host][worker.SessionID] = worker
	}
	for host, ids := range pending {
		c, _, err := s.clientFor(ctx, host)
		if err != nil {
			continue
		}
		for id := range ids {
			worker, ok := byHost[host][id]
			if !ok {
				continue
			}
			if _, err := s.syncWorker(ctx, c, worker); err != nil {
				s.log.Debug("worker hosts: mirror session", "host", host, "session", id, "error", err)
			}
		}
	}
}
