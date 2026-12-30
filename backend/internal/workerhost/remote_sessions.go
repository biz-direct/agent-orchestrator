package workerhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/clienttz"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// liveReadTimeout bounds the live read behind a get, so an unreachable host
// answers from the mirror quickly. A variable so tests can shorten it.
var liveReadTimeout = 10 * time.Second

// MirrorStore is the durable index of remote workers with their mirror.
type MirrorStore interface {
	ListMirroredRemoteWorkers(ctx context.Context) ([]domain.MirroredRemoteWorker, error)
	GetMirroredRemoteWorker(ctx context.Context, sessionID string) (domain.MirroredRemoteWorker, bool, error)
	UpdateRemoteWorkerMirror(ctx context.Context, host, sessionID string, mirror domain.RemoteWorkerMirror) error
	RelinkWorkerHostProject(ctx context.Context, link domain.WorkerHostProject) error
}

// lookupRemoteWorker finds the remote worker with a session id. An id that
// more than one host's workers share names none of them and is refused.
func lookupRemoteWorker(ctx context.Context, store MirrorStore, sessionID string) (domain.MirroredRemoteWorker, bool, error) {
	worker, ok, err := store.GetMirroredRemoteWorker(ctx, sessionID)
	if errors.Is(err, domain.ErrRemoteWorkerAmbiguous) {
		return domain.MirroredRemoteWorker{}, false, apierr.Conflict("WORKER_HOST_SESSION_AMBIGUOUS", "More than one server has a worker "+sessionID+", so it cannot be reached by id", nil)
	}
	return worker, ok, err
}

func (s *Service) mirrorStore() (MirrorStore, error) {
	store, ok := s.registry.(MirrorStore)
	if !ok {
		return nil, apierr.NotImplemented("WORKER_HOST_MIRROR_UNAVAILABLE", "This daemon keeps no index of remote workers")
	}
	return store, nil
}

// RemoteSession is a session this daemon placed on a worker host. Session is
// the host's own view of it, as last read.
type RemoteSession struct {
	ID             string
	Host           string
	HostState      domain.WorkerHostState
	Capacity       *CapacityView
	LocalProjectID string
	Session        json.RawMessage
	// PoolChoice is how the server was picked, for a worker placed from a
	// pool.
	PoolChoice *domain.WorkerPoolChoice
	// Account is the server account this computer chose for the worker;
	// nil when the server used its own default.
	Account *SpawnAccount
	// RoutingDecision is how Smart Routing chose the worker's start, when it ran.
	RoutingDecision *domain.RoutePreviewResult
}

// sessionFacts are the fields of a host's session view this package reads.
type sessionFacts struct {
	ID           string             `json:"id"`
	Kind         domain.SessionKind `json:"kind"`
	DisplayName  string             `json:"displayName"`
	IsTerminated bool               `json:"isTerminated"`
}

func factsOf(snapshot json.RawMessage) sessionFacts {
	var facts sessionFacts
	if len(snapshot) > 0 {
		_ = json.Unmarshal(snapshot, &facts)
	}
	return facts
}

func hostState(host domain.WorkerHost) domain.WorkerHostState {
	if host.Health.State == "" {
		return domain.WorkerHostStateUnknown
	}
	return host.Health.State
}

func (s *Service) remoteSessionOf(worker domain.MirroredRemoteWorker, host domain.WorkerHost) RemoteSession {
	snapshot := worker.Mirror.Snapshot
	if len(snapshot) == 0 {
		snapshot, _ = json.Marshal(map[string]any{
			"id": worker.SessionID, "kind": domain.KindWorker, "displayName": worker.DisplayName,
			"createdAt": worker.CreatedAt, "updatedAt": worker.CreatedAt,
		})
	}
	_, capacity := s.counts.of(host.Name).capacityView(host.Settings.AutoLimit, s.now())
	if hostState(host) == domain.WorkerHostStateUnreachable {
		capacity = nil
	}
	return RemoteSession{ID: worker.SessionID, Host: worker.Host, HostState: hostState(host), Capacity: capacity, LocalProjectID: worker.LocalProjectID, Session: snapshot, PoolChoice: worker.PoolChoice, RoutingDecision: worker.RoutingDecision}
}

// OwnsSession reports whether this daemon placed the session on a worker
// host. Every other id is a local session.
func (s *Service) OwnsSession(ctx context.Context, sessionID string) (bool, error) {
	store, err := s.mirrorStore()
	if err != nil {
		return false, nil //nolint:nilerr // without an index no session is remote
	}
	_, ok, err := lookupRemoteWorker(ctx, store, sessionID)
	if err != nil || ok {
		return ok, err
	}
	removed, err := s.removedHostError(ctx, sessionID)
	return removed != nil, err
}

// owned returns the remote worker with a session id and a client for its host.
func (s *Service) owned(ctx context.Context, sessionID string) (domain.MirroredRemoteWorker, *client, domain.WorkerHost, error) {
	store, err := s.mirrorStore()
	if err != nil {
		return domain.MirroredRemoteWorker{}, nil, domain.WorkerHost{}, err
	}
	worker, ok, err := lookupRemoteWorker(ctx, store, sessionID)
	if err != nil {
		return domain.MirroredRemoteWorker{}, nil, domain.WorkerHost{}, err
	}
	if !ok {
		refusal, err := s.removedHostError(ctx, sessionID)
		if err != nil {
			return domain.MirroredRemoteWorker{}, nil, domain.WorkerHost{}, err
		}
		if refusal != nil {
			return domain.MirroredRemoteWorker{}, nil, domain.WorkerHost{}, refusal
		}
		return domain.MirroredRemoteWorker{}, nil, domain.WorkerHost{}, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	c, host, err := s.clientFor(ctx, worker.Host)
	if err != nil {
		return domain.MirroredRemoteWorker{}, nil, domain.WorkerHost{}, err
	}
	return worker, c, host, nil
}

// GetRemoteSession reads a remote worker from its host and refreshes the
// mirror. While the host cannot be reached it answers from the mirror, with
// the host marked unreachable.
func (s *Service) GetRemoteSession(ctx context.Context, sessionID string) (RemoteSession, error) {
	worker, c, host, err := s.owned(ctx, sessionID)
	if err != nil {
		return RemoteSession{}, err
	}
	if hostState(host) == domain.WorkerHostStateUnreachable {
		return s.remoteSessionOf(worker, host), nil
	}
	live := *c
	live.timeout = liveReadTimeout
	synced, err := s.syncWorker(ctx, &live, worker)
	if err != nil {
		var remote *RemoteError
		if !errors.As(err, &remote) {
			host.Health.State = domain.WorkerHostStateUnreachable
			return s.remoteSessionOf(worker, host), nil
		}
		return RemoteSession{}, forwardFailure(err)
	}
	if synced.Mirror.Gone {
		return RemoteSession{}, apierr.NotFound("SESSION_NOT_FOUND", goneMessage(host, synced))
	}
	return s.remoteSessionOf(synced, host), nil
}

// RemoteListFilter narrows ListRemoteSessions like the session list's query.
type RemoteListFilter struct {
	LocalProjectID string
	// Active nil or true keeps live workers; false keeps only terminated ones.
	Active *bool
	Kind   domain.SessionKind
}

// ListRemoteSessions returns the mirrored remote workers that match. A worker
// the host no longer has is never listed.
func (s *Service) ListRemoteSessions(ctx context.Context, filter RemoteListFilter) ([]RemoteSession, error) {
	store, err := s.mirrorStore()
	if err != nil {
		return nil, nil //nolint:nilerr // without an index there is nothing remote to list
	}
	if filter.Kind == domain.KindOrchestrator {
		return nil, nil
	}
	workers, err := store.ListMirroredRemoteWorkers(ctx)
	if err != nil {
		return nil, err
	}
	hosts, err := s.registry.ListWorkerHosts(ctx)
	if err != nil {
		return nil, err
	}
	hostByName := make(map[string]domain.WorkerHost, len(hosts))
	for _, host := range hosts {
		hostByName[host.Name] = host
	}
	wantTerminated := filter.Active != nil && !*filter.Active
	out := []RemoteSession{}
	for _, worker := range workers {
		host, known := hostByName[worker.Host]
		if !known || worker.Mirror.Gone {
			continue
		}
		if filter.LocalProjectID != "" && worker.LocalProjectID != filter.LocalProjectID {
			continue
		}
		if factsOf(worker.Mirror.Snapshot).IsTerminated != wantTerminated {
			continue
		}
		out = append(out, s.remoteSessionOf(worker, host))
	}
	return out, nil
}

// LiveRemoteWorkers returns the remote workers on a host that are not
// terminated, as last mirrored.
func (s *Service) LiveRemoteWorkers(ctx context.Context, host string) ([]domain.MirroredRemoteWorker, error) {
	store, err := s.mirrorStore()
	if err != nil {
		return nil, err
	}
	workers, err := store.ListMirroredRemoteWorkers(ctx)
	if err != nil {
		return nil, err
	}
	var live []domain.MirroredRemoteWorker
	for _, worker := range workers {
		if worker.Host == host && !worker.Mirror.Gone && !factsOf(worker.Mirror.Snapshot).IsTerminated {
			live = append(live, worker)
		}
	}
	return live, nil
}

// SendInput is a message for a remote worker.
type SendInput struct {
	ClientMessageID string
	Queued          *bool `json:"-"`
	Message         string
	SenderName      string
	UserAuthored    bool
	// Attachment is the send route's attachment object, forwarded unchanged.
	Attachment json.RawMessage
	// SubmissionPending is set when the remote host reports a write without a submission acknowledgement.
	SubmissionPending *bool `json:"-"`
}

// RemotePROwner names the live remote worker whose mirrored view holds an
// open pull request, so this computer does not give the PR a second owner.
func (s *Service) RemotePROwner(ctx context.Context, prURL string) (domain.SessionID, bool) {
	store, err := s.mirrorStore()
	if err != nil {
		return "", false
	}
	workers, err := store.ListMirroredRemoteWorkers(ctx)
	if err != nil {
		return "", false
	}
	want := strings.TrimSuffix(strings.TrimSpace(prURL), "/")
	for _, worker := range workers {
		if worker.Mirror.Gone {
			continue
		}
		var view struct {
			IsTerminated bool `json:"isTerminated"`
			PRs          []struct {
				URL   string `json:"url"`
				State string `json:"state"`
			} `json:"prs"`
		}
		if json.Unmarshal(worker.Mirror.Snapshot, &view) != nil || view.IsTerminated {
			continue
		}
		for _, pr := range view.PRs {
			if pr.State != "merged" && pr.State != "closed" && strings.EqualFold(strings.TrimSuffix(pr.URL, "/"), want) {
				return domain.SessionID(worker.SessionID), true
			}
		}
	}
	return "", false
}

// RemoteSessionHistory reads one page of a remote session's chat history from
// its worker server, refusing when the server is unreachable.
func (s *Service) RemoteSessionHistory(ctx context.Context, sessionID string, offset, limit int) (json.RawMessage, error) {
	_, c, host, err := s.owned(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if err := refuseUnreachable(host); err != nil {
		return nil, err
	}
	call := *c
	call.timeout = liveReadTimeout
	query := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(limit)}}
	var history json.RawMessage
	if err := call.do(ctx, http.MethodGet, sessionPath(sessionID, "history")+"?"+query.Encode(), nil, nil, &history); err != nil {
		return nil, forwardFailure(err)
	}
	return history, nil
}

// SendRemoteSession delivers a message to a remote worker through its host.
func (s *Service) SendRemoteSession(ctx context.Context, sessionID string, in SendInput) error {
	_, c, host, err := s.owned(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := refuseUnreachable(host); err != nil {
		return err
	}
	body := map[string]any{"message": in.Message}
	if in.ClientMessageID != "" {
		body["clientMessageId"] = in.ClientMessageID
	}
	if in.SenderName != "" {
		body["senderName"] = in.SenderName
	}
	if in.UserAuthored {
		body["userAuthored"] = true
	}
	if len(in.Attachment) > 0 {
		body["attachment"] = in.Attachment
	}
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodPost, sessionPath(sessionID, "send"), nil, body, &raw); err != nil {
		return forwardFailure(err)
	}
	var receipt struct {
		SubmissionPending bool `json:"submissionPending"`
		Queued            bool `json:"queued"`
	}
	if json.Unmarshal(raw, &receipt) == nil {
		if in.SubmissionPending != nil {
			*in.SubmissionPending = receipt.SubmissionPending
		}
		if in.Queued != nil {
			*in.Queued = receipt.Queued
		}
	}
	s.requestSync(host.Name, sessionID)
	return nil
}

// ClaimRemotePR attaches a pull request to a remote worker through its host,
// which resolves the PR against its own clone of the project. It returns the
// host's claim response unchanged.
func (s *Service) ClaimRemotePR(ctx context.Context, sessionID, pr string, allowTakeover bool) (json.RawMessage, error) {
	_, c, host, err := s.owned(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if err := refuseUnreachable(host); err != nil {
		return nil, err
	}
	var claimed json.RawMessage
	body := map[string]any{"pr": pr, "allowTakeover": allowTakeover}
	if err := c.do(ctx, http.MethodPost, sessionPath(sessionID, "pr/claim"), nil, body, &claimed); err != nil {
		return nil, forwardFailure(err)
	}
	s.requestSync(host.Name, sessionID)
	return claimed, nil
}

// KillRemoteSession terminates a remote worker on its host. Its branch stays
// there, so it can be restored.
func (s *Service) KillRemoteSession(ctx context.Context, sessionID string) error {
	worker, c, host, err := s.owned(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := refuseUnreachable(host); err != nil {
		return err
	}
	if err := c.do(ctx, http.MethodPost, sessionPath(sessionID, "kill"), nil, struct{}{}, nil); err != nil {
		return forwardFailure(err)
	}
	s.recount(ctx, c, host.Name, sessionID, false)
	if _, err := s.syncWorker(ctx, c, worker); err != nil {
		s.log.Debug("worker hosts: read killed worker", "session", sessionID, "error", err)
	}
	return nil
}

// longHostActions restart the worker's agent on the host, so like restore they are not bound by requestTimeout.
var longHostActions = map[string]bool{"resume-agent": true, "wake": true}

// UpdateRemoteSession forwards a session mutation to the worker's host and returns the updated worker and the host's answer.
func (s *Service) UpdateRemoteSession(ctx context.Context, sessionID, method, action string, body any) (RemoteSession, json.RawMessage, error) {
	worker, c, host, err := s.owned(ctx, sessionID)
	if err != nil {
		return RemoteSession{}, nil, err
	}
	if err := refuseUnreachable(host); err != nil {
		return RemoteSession{}, nil, err
	}
	if action == "park" || action == "wake" {
		identity, err := readHostIdentity(ctx, c)
		if err != nil {
			return RemoteSession{}, nil, forwardFailure(err)
		}
		if identity.WorkerHostProtocol < parkingProtocolVersion {
			return RemoteSession{}, nil, apierr.Conflict("SESSION_ON_WORKER_HOST",
				action+" is not supported for server workers on this host. Use ao send to reach the worker.",
				map[string]any{"action": action})
		}
		c.autoLimit = identity.WorkerHostCapacity == CapacityCapability
		c.limitRecovery = identity.WorkerHostLimitRecovery >= LimitRecoveryCapability
		if action == "wake" && c.autoLimit && host.Settings.AutoLimit.MemoryTarget > 0 {
			release, err := s.claimSlot(ctx, c, host, sessionID)
			if err != nil {
				return RemoteSession{}, nil, err
			}
			defer release(sessionID)
		}
	}
	path := "/api/v1/sessions/" + url.PathEscape(sessionID)
	if action != "" {
		path = sessionPath(sessionID, action)
	}
	call := c
	if longHostActions[action] {
		call = c.setupCall()
	}
	var answer json.RawMessage
	if err := call.do(ctx, method, path, nil, body, &answer); err != nil {
		return RemoteSession{}, nil, forwardFailure(err)
	}
	var updated struct {
		Session json.RawMessage `json:"session"`
	}
	_ = json.Unmarshal(answer, &updated)
	if len(updated.Session) > 0 && factsOf(updated.Session).ID == sessionID {
		worker = s.recordSnapshot(ctx, worker, updated.Session)
	} else if synced, err := s.syncWorker(ctx, c, worker); err == nil {
		worker = synced
	} else {
		s.log.Debug("worker hosts: read updated worker", "session", sessionID, "error", err)
	}
	return s.remoteSessionOf(worker, host), answer, nil
}

// RestoreInput carries the restore route's optional model and effort picks.
type RestoreInput struct {
	Model  string
	Effort string
	// AccountUsage guards a restore on a server account with no usage left.
	AccountUsage domain.AccountUsagePolicy
}

// RestoreRemoteSession brings a terminated remote worker back on the host it
// ran on, never another, while that host still keeps it. It is refused like a
// spawn when the host cannot take a worker, and counts against its limit.
func (s *Service) RestoreRemoteSession(ctx context.Context, sessionID string, in RestoreInput) (RemoteSession, string, error) {
	worker, c, host, err := s.owned(ctx, sessionID)
	if err != nil {
		return RemoteSession{}, "", err
	}
	if err := s.refuseHostState(ctx, host); err != nil {
		return RemoteSession{}, "", err
	}
	if err := s.requireProtocol(ctx, c, host.Name); err != nil {
		return RemoteSession{}, "", err
	}
	if err := s.refuseRevival(ctx, c, host, worker); err != nil {
		return RemoteSession{}, "", err
	}
	if in.AccountUsage == domain.AccountUsageGuard {
		if err := s.checkServerRestoreAccount(ctx, c, host.Name, worker, in.Model); err != nil {
			return RemoteSession{}, "", err
		}
	}
	release, err := s.claimSlot(ctx, c, host, sessionID)
	if err != nil {
		return RemoteSession{}, "", err
	}
	defer release(sessionID)
	headers, err := s.syncWorkerRules(ctx, c, host.Name, worker.LocalProjectID, worker.RemoteProjectID)
	if err != nil {
		return RemoteSession{}, "", err
	}
	defer s.settleAccountHandoff(ctx, c, host.Name, headers)
	body := map[string]any{}
	if in.AccountUsage != domain.AccountUsageGuard {
		body["allowExhaustedAccount"] = true
	}
	if in.Model != "" {
		body["model"] = in.Model
	}
	if in.Effort != "" {
		body["effort"] = in.Effort
	}
	var restored struct {
		RestoreMode string          `json:"restoreMode"`
		Session     json.RawMessage `json:"session"`
	}
	if err := c.setupCall().do(ctx, http.MethodPost, sessionPath(sessionID, "restore"), headers, body, &restored); err != nil {
		if remoteSessionNotFound(err) {
			return RemoteSession{}, "", goneRefusal(host, s.recordGone(ctx, worker))
		}
		return RemoteSession{}, "", serverRestoreUsageFailure(host.Name, forwardFailure(err))
	}
	worker = s.recordSnapshot(ctx, worker, restored.Session)
	s.recount(ctx, c, host.Name, sessionID, !factsOf(restored.Session).IsTerminated)
	return s.remoteSessionOf(worker, host), restored.RestoreMode, nil
}

func remoteSessionNotFound(err error) bool {
	var remote *RemoteError
	return errors.As(err, &remote) && remote.Status == http.StatusNotFound && remote.Code == "SESSION_NOT_FOUND"
}

func refuseUnreachable(host domain.WorkerHost) error {
	if host.Health.State == domain.WorkerHostStateUnreachable {
		return apierr.Unavailable("WORKER_HOST_UNREACHABLE", "The server "+host.Name+" cannot be reached right now; its workers keep running there")
	}
	return nil
}

// forwardFailure turns a host's answer into the same error for this
// daemon's caller, keeping its status and code. A host that could not be
// reached is reported as such.
func forwardFailure(err error) error {
	var remote *RemoteError
	if !errors.As(err, &remote) {
		return apierr.Unavailable("WORKER_HOST_UNREACHABLE", "The server cannot be reached right now: "+err.Error())
	}
	code := remote.Code
	if code == "" {
		code = "WORKER_HOST_REQUEST_FAILED"
	}
	message := remote.Message
	if message == "" {
		message = "The server refused the request"
	}
	switch remote.Status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return apierr.Invalid(code, message, remote.Details)
	case http.StatusNotFound:
		return apierr.NotFound(code, message)
	case http.StatusConflict:
		return apierr.Conflict(code, message, remote.Details)
	case http.StatusForbidden:
		return apierr.Forbidden(code, message)
	case http.StatusTooManyRequests:
		return apierr.TooManyRequests(code, message)
	case http.StatusUnauthorized:
		return apierr.Unavailable("WORKER_HOST_CREDENTIAL_REJECTED", "The server no longer accepts this computer's credential; pair it again")
	default:
		return apierr.Unavailable(code, message)
	}
}

// placementHeaders mark a call that starts a worker on the host and carry the
// user's time zone, which the host records for its agent prompts.
func (s *Service) placementHeaders(ctx context.Context, projectID string) map[string]string {
	headers := map[string]string{domain.WorkerPlacementHeader: "1"}
	if finder, ok := s.orchestrators.(interface {
		ActiveOrchestrator(context.Context, string) (domain.SessionID, error)
	}); ok {
		orchestrator, err := finder.ActiveOrchestrator(ctx, projectID)
		if err == nil && orchestrator != "" {
			headers[domain.WorkerOrchestratorHeader] = string(orchestrator)
		}
	}
	if s.userTimeZone != nil {
		if zone := s.userTimeZone(ctx); zone != "" {
			headers[clienttz.Header] = zone
		}
	}
	return headers
}

// SpawnInput describes a worker to start on a host for a local project.
type SpawnInput struct {
	// Sending, when set, is given the server and the exact session request
	// just before it is sent; an error stops the send. Unsent is told the
	// server refused in a way that proves no worker was made there.
	Sending func(host domain.WorkerHost, body []byte) error
	Unsent  func(host string) error
	// Host is the server to start on; with Host empty, Pool lists the
	// servers to pick the least-loaded one from.
	Host            string
	Pool            []string
	LocalProjectID  string
	ClientRequestID string
	DisplayName     string
	Prompt          string
	Harness         string
	Model           string
	Effort          string
	Mode            string
	Branch          string
	BaseBranch      string
	IssueID         string
	ApprovalMode    string
	TrackerProvider string
	// TerminateOnPRMerge nil follows this computer's project setting, then its
	// daemon-wide default, then ends the worker once its PR work is over (see
	// remoteTerminateOnPRMerge).
	TerminateOnPRMerge *bool
	FastMode           bool
	AutoCompactWindow  string
	// Account names a server account by id, name or email; empty lets this
	// computer pick the one with the most usage left.
	Account string
	// AccountUsage says what a start on an account with no usage left does.
	AccountUsage domain.AccountUsagePolicy
	// Route, when set, routes the worker against the server it starts on.
	Route ServerRoute `json:"-"`
}

// SpawnRemoteSession starts a worker on the host. On first use for a project
// it clones the project's origin repository there. The worker branches from
// what origin has: commits that exist only on this computer are not visible
// to it.
func (s *Service) SpawnRemoteSession(ctx context.Context, in SpawnInput) (RemoteSession, error) {
	if strings.TrimSpace(in.LocalProjectID) == "" {
		return RemoteSession{}, apierr.Invalid("WORKER_HOST_PROJECT_REQUIRED", "A project is required to start a worker on a server", nil)
	}
	if strings.TrimSpace(in.Host) == "" && len(in.Pool) > 0 {
		return s.spawnInPool(ctx, in)
	}
	c, host, release, err := s.claimForSpawn(ctx, in)
	if err != nil {
		return RemoteSession{}, err
	}
	rs, _, err := s.startWorker(ctx, c, host, release, nil, in, nil)
	return rs, err
}

// startWorker starts the worker on a server whose slot is claimed, and
// releases the claim. retryable is true when the server refused before any
// worker can exist there, so another pool server may take it. sending, when
// set, is called just before the session request goes out.
func (s *Service) startWorker(ctx context.Context, c *client, host domain.WorkerHost, release func(string), choice *domain.WorkerPoolChoice, in SpawnInput, sending func()) (rs RemoteSession, retryable bool, err error) {
	started := ""
	defer func() { release(started) }()
	// The account is chosen, and a start on one with no usage left refused,
	// before anything is cloned or started on the server.
	account, decision, settleAccount, err := s.chooseServerAccount(ctx, c, host, &in)
	if err != nil {
		return RemoteSession{}, true, err
	}
	defer func() { settleAccount(started) }()
	remoteProjectID, err := s.ensureRemoteProject(ctx, c, host, in.LocalProjectID)
	if err != nil {
		return RemoteSession{}, true, err
	}
	headers, err := s.syncWorkerRules(ctx, c, host.Name, in.LocalProjectID, remoteProjectID)
	if err != nil {
		return RemoteSession{}, true, err
	}
	defer s.settleAccountHandoff(ctx, c, host.Name, headers)
	clientRequestID := in.ClientRequestID
	if clientRequestID == "" {
		clientRequestID = uuid.NewString()
	}
	request := map[string]any{"clientRequestId": clientRequestID, "projectId": remoteProjectID, "kind": domain.KindWorker}
	for key, value := range map[string]string{
		"displayName": in.DisplayName, "prompt": in.Prompt, "harness": in.Harness, "model": in.Model,
		"effort": in.Effort, "mode": in.Mode, "branch": in.Branch, "baseBranch": in.BaseBranch,
		"issueId": in.IssueID, "approvalMode": in.ApprovalMode, "trackerProvider": in.TrackerProvider,
		"autoCompactWindow": in.AutoCompactWindow,
	} {
		if strings.TrimSpace(value) != "" {
			request[key] = value
		}
	}
	if in.DisplayName != "" {
		request["displayNameExplicit"] = true
	}
	terminate, err := s.remoteTerminateOnPRMerge(ctx, in)
	if err != nil {
		return RemoteSession{}, false, err
	}
	request["terminateOnPrMerge"] = terminate
	if in.FastMode {
		request["fastMode"] = true
	}
	if account != nil && account.ID != "" {
		request["accountId"] = account.ID
	}
	// The caller chose to start on a used-up account: a server that checks
	// usage itself must not refuse it again. An older server ignores the field.
	if in.AccountUsage != domain.AccountUsageGuard {
		request["allowExhaustedAccount"] = true
	}
	// A pipeline never runs on a server, so the host's default pipeline must not take the worker over.
	request["pipeline"] = domain.PipelineSelection{Mode: domain.PipelineModeNormalWorker}
	body, err := json.Marshal(request)
	if err != nil {
		return RemoteSession{}, false, err
	}
	var spawned struct {
		Session json.RawMessage `json:"session"`
	}
	if sending != nil {
		sending()
	}
	// A start that waits records the exact body and server before it is
	// sent, so an answer lost on the way is asked again there with the same.
	if in.Sending != nil {
		if err := in.Sending(host, body); err != nil {
			return RemoteSession{}, false, err
		}
	}
	if err := c.setupCall().do(ctx, http.MethodPost, "/api/v1/sessions", headers, json.RawMessage(body), &spawned); err != nil {
		// A refusal that proves no worker was made forgets the record, on a
		// named server as in a pool.
		if in.Unsent != nil && provesNoSession(err) {
			if uerr := in.Unsent(host.Name); uerr != nil {
				return RemoteSession{}, false, uerr
			}
		}
		if translated, refusal := hostAccountRefusal(host.Name, in.Harness, err); translated {
			return RemoteSession{}, true, refusal
		}
		return RemoteSession{}, refusedBeforeStart(err), spawnAnswer(host.Name, err, serverUsageFailure(host.Name, forwardFailure(err)))
	}
	facts := factsOf(spawned.Session)
	if facts.ID == "" {
		return RemoteSession{}, false, &SpawnUnknownError{Host: host.Name, Err: apierr.Unavailable("WORKER_HOST_SPAWN_FAILED", "The server did not return a session")}
	}
	started = facts.ID
	rs, err = s.adoptSpawned(ctx, c, host, choice, decision, account.subscriptionKey(), in.LocalProjectID, in.DisplayName, remoteProjectID, spawned.Session)
	if err != nil {
		return RemoteSession{}, false, err
	}
	rs.Account, rs.RoutingDecision = account, decision
	return rs, false, nil
}

// adoptSpawned records a worker a server made for this computer and starts
// following it. One already recorded is returned as it is.
func (s *Service) adoptSpawned(ctx context.Context, c *client, host domain.WorkerHost, choice *domain.WorkerPoolChoice, decision *domain.RoutePreviewResult, accountKey, localProjectID, displayName, remoteProjectID string, session json.RawMessage) (RemoteSession, error) {
	facts := factsOf(session)
	if facts.ID == "" {
		return RemoteSession{}, apierr.Unavailable("WORKER_HOST_SPAWN_FAILED", "The server did not return a session")
	}
	if known, err := s.GetRemoteSession(ctx, facts.ID); err == nil && known.Host == host.Name {
		return known, nil
	}
	worker := domain.MirroredRemoteWorker{RemoteWorker: domain.RemoteWorker{
		Host: host.Name, SessionID: facts.ID, RemoteProjectID: remoteProjectID,
		LocalProjectID: localProjectID, DisplayName: displayName, CreatedAt: s.now().UTC(),
		PoolChoice: choice, RoutingDecision: decision, AccountKey: accountKey,
	}}
	if err := s.registry.AddRemoteWorker(ctx, worker.RemoteWorker); err != nil {
		return RemoteSession{}, err
	}
	worker = s.recordSnapshot(ctx, worker, session)
	s.watchSession(host.Name, facts.ID)
	s.recount(ctx, c, host.Name, facts.ID, !facts.IsTerminated)
	return s.remoteSessionOf(worker, host), nil
}

// refusedBeforeStart reports a session request the server answered with a
// refusal that proves no worker exists there, so another pool server may
// take it: refused before the spawn was processed (credential, guard,
// unknown project, rate limit) or a workspace the server rolled back. Any
// other answer, no answer at all, or a refused input every server would
// refuse, is reported as it is: the worker may already run there.
func refusedBeforeStart(err error) bool {
	var remote *RemoteError
	if !errors.As(err, &remote) {
		return false
	}
	switch remote.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests:
		return true
	case http.StatusConflict:
		// The server's own refusal for an account with no usage left comes
		// before anything starts there; another pool server may have room.
		return remote.Code == "WORKSPACE_CREATE_FAILED" || remote.Code == "WORKSPACE_PROVISION_FAILED" || remote.Code == accountusage.Code
	}
	return false
}

// claimForSpawn checks the spawn's server and claims a slot there. A full
// or failing server refuses before anything is cloned or started; the worker
// is never run on this computer instead.
func (s *Service) claimForSpawn(ctx context.Context, in SpawnInput) (*client, domain.WorkerHost, func(string), error) {
	c, host, err := s.clientFor(ctx, in.Host)
	if err != nil {
		return nil, domain.WorkerHost{}, nil, err
	}
	if err := s.preflightRemoteSpawn(ctx, c, host, in); err != nil {
		return nil, domain.WorkerHost{}, nil, err
	}
	release, err := s.claimSlot(ctx, c, host, "")
	if err != nil {
		return nil, domain.WorkerHost{}, nil, err
	}
	return c, host, release, nil
}

// RemoteProjectID is the id of a local project's clone on a worker host. A
// session id is its project id and a number, so naming the clone after the
// host keeps remote session ids apart from local ones and from other hosts'.
func RemoteProjectID(host, localProjectID string) string {
	return host + "-" + localProjectID
}

// ensureRemoteProject returns the host's project for a local project, cloning
// the origin repository on the host the first time. A link made before host
// projects carried the host's name gives session ids that can collide with
// local ones, so it is replaced by the named project; the workers already in
// the old project keep their ids.
func (s *Service) ensureRemoteProject(ctx context.Context, c *client, host domain.WorkerHost, localProjectID string) (string, error) {
	links, err := s.registry.ListWorkerHostProjects(ctx)
	if err != nil {
		return "", err
	}
	remoteID := RemoteProjectID(host.Name, localProjectID)
	linked, stale := false, false
	for _, link := range links {
		if link.Host == host.Name && link.LocalProjectID == localProjectID {
			if link.RemoteProjectID == remoteID {
				linked = true
			} else {
				stale = true
			}
		}
	}
	local, err := s.localProject(ctx, localProjectID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(local.Repo) == "" {
		return "", apierr.Invalid("WORKER_HOST_PROJECT_HAS_NO_REMOTE", "The project has no origin repository, so a server cannot clone it", nil)
	}
	if _, err := s.projects.WorkerHostProject(ctx, remoteID); err == nil && !linked {
		return "", apierr.Conflict("WORKER_HOST_PROJECT_ID_TAKEN", "A project on this computer is already called "+remoteID+", so workers on "+host.Name+" could not get ids of their own", nil)
	}

	var existing struct {
		Project struct {
			ID              string `json:"id"`
			Repo            string `json:"repo"`
			CanonicalRepoID int64  `json:"canonicalRepoId"`
		} `json:"project"`
	}
	err = c.do(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(remoteID), nil, nil, &existing)
	var remote *RemoteError
	switch {
	case err == nil && existing.Project.ID == remoteID:
		if err := s.checkHostProjectRepo(ctx, host.Name, remoteID, existing.Project.Repo, existing.Project.CanonicalRepoID, local); err != nil {
			return "", err
		}
	case err == nil || (errors.As(err, &remote) && remote.Status == http.StatusNotFound):
		if err := s.cloneOnHost(ctx, c, host, remoteID, local); err != nil {
			return "", err
		}
	case linked:
		s.log.Debug("worker hosts: read linked host project", "project", remoteID, "error", err)
	default:
		return "", remoteFailure("WORKER_HOST_PROJECT_FAILED", "Could not read the server's project", err)
	}
	if linked {
		return remoteID, nil
	}
	link := domain.WorkerHostProject{Host: host.Name, LocalProjectID: localProjectID, RemoteProjectID: remoteID}
	if stale {
		store, err := s.mirrorStore()
		if err != nil {
			return "", err
		}
		if err := store.RelinkWorkerHostProject(ctx, link); err != nil {
			return "", err
		}
		return remoteID, nil
	}
	if err := s.registry.AddWorkerHostProject(ctx, link); err != nil {
		return "", err
	}
	return remoteID, nil
}

// checkHostProjectRepo accepts the host's existing project for a local
// project when it is a clone of the same repository as the current origin:
// the same URL in any transport, or, on GitHub, the same repository id, which
// a rename or transfer keeps (the host's clone still reaches it through
// GitHub's redirect). Anything else is refused, naming both URLs and how to
// recover, since workers would otherwise push to the wrong repository.
func (s *Service) checkHostProjectRepo(ctx context.Context, hostName, remoteID, hostRepo string, hostRepoID int64, local LocalProject) error {
	if sameRepo(hostRepo, local.Repo) {
		return nil
	}
	if identities, ok := s.projects.(RepoIdentities); ok && hostRepoID != 0 {
		if id := identities.GitHubRepoID(ctx, local.Repo); id == hostRepoID {
			s.log.Info("worker hosts: origin moved to the same GitHub repository; using the host project", "host", hostName, "project", remoteID, "hostRepo", hostRepo, "origin", local.Repo)
			return nil
		}
	}
	return apierr.Conflict("WORKER_HOST_PROJECT_MISMATCH",
		fmt.Sprintf("Server %s already has project %s cloned from %s, but this project's origin is now %s, and AO cannot tell they are the same repository. "+
			"If the origin change was a mistake, set it back (git remote set-url origin %s). "+
			"Otherwise, once no worker of this project runs on %s, reset the server's copy from this computer so the next spawn clones the new origin: ao worker-host project reset %s --project %s (or Reset project copy in Settings > Servers).",
			hostName, remoteID, hostRepo, local.Repo, hostRepo, hostName, hostName, local.ID),
		map[string]any{"host": hostName, "projectId": local.ID, "hostProjectId": remoteID, "hostRepo": hostRepo, "origin": local.Repo, "resetCommand": "ao worker-host project reset " + hostName + " --project " + local.ID})
}

// cloneOnHost clones a local project's origin as the host's project remoteID,
// trying each URL of cloneURLs in turn while git itself refuses one. The host
// stages the checkout and removes it, and a folder it created, when a clone
// fails, so a failed attempt leaves nothing to clean up and can be retried.
func (s *Service) cloneOnHost(ctx context.Context, c *client, host domain.WorkerHost, remoteID string, local LocalProject) error {
	urls := cloneURLs(local.Repo)
	var failures []string
	for i, remoteURL := range urls {
		var cloned struct {
			Project struct {
				ID string `json:"id"`
			} `json:"project"`
		}
		body := map[string]any{
			"remoteUrl":         remoteURL,
			"destinationParent": RemoteProjectsDir + "/" + remoteID,
			"projectId":         remoteID,
			"config":            map[string]any{"sessionPrefix": remoteID},
		}
		if local.Name != "" {
			body["name"] = local.Name
		}
		err := c.setupCall().do(ctx, http.MethodPost, "/api/v1/projects/clone", nil, body, &cloned)
		if err == nil {
			if cloned.Project.ID != remoteID {
				return apierr.Unavailable("WORKER_HOST_PROJECT_FAILED", "The server registered the project under an unexpected id")
			}
			if i > 0 {
				s.log.Info("worker hosts: cloned project over its fallback URL", "host", host.Name, "project", remoteID, "url", remoteURL)
			}
			return nil
		}
		var remote *RemoteError
		if !errors.As(err, &remote) || remote.Code != "GIT_CLONE_FAILED" {
			return remoteFailure("WORKER_HOST_PROJECT_FAILED", "The server could not clone the project", err)
		}
		reason := strings.TrimSuffix(remote.Message, ".")
		if reason == "" {
			reason = "git refused the clone"
		}
		failures = append(failures, remoteURL+": "+reason)
		s.log.Info("worker hosts: host could not clone project", "host", host.Name, "project", remoteID, "url", remoteURL, "reason", reason)
		if i == len(urls)-1 {
			message := "The server could not clone the project from " + strings.Join(failures, ". From ") + "."
			if hint := cloneFailureHint(host.Name, urls, remote.Message); hint != "" {
				message += " " + hint
			}
			return apierr.Conflict("WORKER_HOST_PROJECT_FAILED", message, map[string]any{"host": host.Name, "projectId": local.ID, "tried": urls})
		}
	}
	return nil
}

// sameRepo reports whether two origin URLs name the same repository. Case, a
// trailing ".git" or slash, the transport (https, ssh, scp-style git@host:path)
// and credentials or ports in the address are ignored.
func sameRepo(a, b string) bool {
	na, nb := repoKey(a), repoKey(b)
	return na != "" && na == nb
}

// defaultGitPorts maps each Git URL scheme to its default port.
var defaultGitPorts = map[string]string{"https": "443", "http": "80", "ssh": "22", "git": "9418"}

// repoKey reduces an origin URL to "host/path" in lower case, keeping a
// non-default port as "host:port/path".
func repoKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var host, path string
	if parsed, err := url.Parse(raw); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		host, path = parsed.Hostname(), parsed.Path
		// Only a scheme's default port is dropped, so ssh://host:22 and
		// https://host:443 still match git@host:, while two services on the
		// same host name with explicit ports stay distinct.
		if port := parsed.Port(); port != "" && port != defaultGitPorts[strings.ToLower(parsed.Scheme)] {
			host += ":" + port
		}
	} else if at := strings.Index(raw, "@"); at >= 0 && strings.Contains(raw[at:], ":") && !strings.Contains(raw, "://") {
		host, path, _ = strings.Cut(raw[at+1:], ":")
	} else {
		return strings.ToLower(strings.TrimSuffix(strings.TrimRight(raw, "/"), ".git"))
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	return strings.ToLower(host + "/" + path)
}
