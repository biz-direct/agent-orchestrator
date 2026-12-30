package workerhost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// RequestLookupCapability is the identity value of a host that answers
// GET /api/v1/remote-host/client-requests/{id}: whether a session request id
// made a session there, without making one.
const RequestLookupCapability = 1

// SpawnUnknownError is a session request the server may have acted on: no
// answer came, or the answer does not prove that no worker was made. The
// worker may run there, so the start must not be sent anywhere else.
type SpawnUnknownError struct {
	Host string
	// Uncertain is an answer that the request id already holds another or
	// an unfinished start there.
	Uncertain bool
	Err       error
}

func (e *SpawnUnknownError) Error() string { return e.Err.Error() }
func (e *SpawnUnknownError) Unwrap() error { return e.Err }

// NoWorkerError is a refusal of a request sent again that proves the server
// holds no worker under its request id: it may be sent anew, or elsewhere.
type NoWorkerError struct{ Err error }

func (e *NoWorkerError) Error() string { return e.Err.Error() }
func (e *NoWorkerError) Unwrap() error { return e.Err }

// ErrSentHostChanged is a start sent to a server that was since removed, paired
// again or replaced by another machine under the same name.
var ErrSentHostChanged = errors.New("the server the start was sent to was removed or paired again")

// spawnAnswer wraps forwarded, the caller's error for a failed session
// request, as a SpawnUnknownError unless the answer proves no worker exists.
func spawnAnswer(host string, err, forwarded error) error {
	if provesNoSession(err) {
		return forwarded
	}
	return &SpawnUnknownError{Host: host, Uncertain: uncertainAnswer(err), Err: forwarded}
}

// provesNoSession reports a refusal of a session request that the server
// gave before or instead of making a session: any 4xx but a timeout and the
// answers that the request id already holds a start.
func provesNoSession(err error) bool {
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Status < 400 || remote.Status > 499 || remote.Status == http.StatusRequestTimeout {
		return false
	}
	return !uncertainAnswer(err)
}

func uncertainAnswer(err error) bool {
	var remote *RemoteError
	if !errors.As(err, &remote) {
		return false
	}
	switch remote.Code {
	case "CLIENT_REQUEST_CONFLICT", "CLIENT_REQUEST_INCOMPLETE", "SPAWN_TIMEOUT":
		return true
	}
	return false
}

// SetHostResetHook is told when a server is paired again or removed.
func (s *Service) SetHostResetHook(fn func(ctx context.Context, host string, removed bool)) {
	s.onHostReset = fn
}

func (s *Service) hostReset(ctx context.Context, host string, removed bool) {
	if s.onHostReset != nil {
		s.onHostReset(context.WithoutCancel(ctx), host, removed)
	}
}

// SentTarget is the server a start was sent to, as it was then.
type SentTarget struct {
	Host           string
	HostID         string
	LocalProjectID string
	DisplayName    string
}

func (s *Service) sentClient(ctx context.Context, to SentTarget) (*client, domain.WorkerHost, error) {
	c, host, err := s.clientFor(ctx, to.Host)
	if err != nil {
		var api *apierr.Error
		if errors.As(err, &api) && api.Code == "WORKER_HOST_NOT_FOUND" {
			return nil, domain.WorkerHost{}, ErrSentHostChanged
		}
		return nil, domain.WorkerHost{}, err
	}
	if host.HostID != to.HostID {
		return nil, domain.WorkerHost{}, ErrSentHostChanged
	}
	if err := refuseUnreachable(host); err != nil {
		return nil, domain.WorkerHost{}, err
	}
	return c, host, nil
}

// ResendRemoteSession sends body, a session request sent before whose answer
// was lost, to the same server again. The server answers a request id it has
// seen with the session it made, so this never makes a second worker.
func (s *Service) ResendRemoteSession(ctx context.Context, to SentTarget, body []byte) (RemoteSession, error) {
	c, host, err := s.sentClient(ctx, to)
	if err != nil {
		return RemoteSession{}, err
	}
	var sent struct {
		ProjectID string `json:"projectId"`
	}
	if err := json.Unmarshal(body, &sent); err != nil || sent.ProjectID == "" {
		return RemoteSession{}, errors.New("the stored session request names no project")
	}
	headers, err := s.syncWorkerRules(ctx, c, host.Name, to.LocalProjectID, sent.ProjectID)
	if err != nil {
		return RemoteSession{}, &SpawnUnknownError{Host: host.Name, Err: err}
	}
	defer s.settleAccountHandoff(ctx, c, host.Name, headers)
	var spawned struct {
		Session json.RawMessage `json:"session"`
	}
	if err := c.setupCall().do(ctx, http.MethodPost, "/api/v1/sessions", headers, json.RawMessage(body), &spawned); err != nil {
		answer := spawnAnswer(host.Name, err, serverUsageFailure(host.Name, forwardFailure(err)))
		if provesNoSession(err) {
			return RemoteSession{}, &NoWorkerError{Err: answer}
		}
		return RemoteSession{}, answer
	}
	return s.adoptSpawned(ctx, c, host, nil, nil, "", to.LocalProjectID, to.DisplayName, sent.ProjectID, spawned.Session)
}

// RequestLookup is what a server said about a session request id.
type RequestLookup struct {
	// Supported is false for a server that cannot be asked.
	Supported bool
	// Exists says a session holds the id there; Session is set when it is
	// this computer's to follow, Committed when its start finished, Ended
	// when that session ended. InProgress is a request with this id the
	// server is still handling, which may yet make a session.
	Exists     bool
	Committed  bool
	Ended      bool
	InProgress bool
	Session    *RemoteSession
	// RetentionDays is how long the server surely keeps an ended session's
	// request id: the shorter of its own retention and this computer's for it.
	RetentionDays int
}

// LookupRemoteRequest asks the server to say whether clientRequestID made a
// session there, without making one.
func (s *Service) LookupRemoteRequest(ctx context.Context, to SentTarget, clientRequestID string) (RequestLookup, error) {
	c, host, err := s.sentClient(ctx, to)
	if err != nil {
		return RequestLookup{}, err
	}
	identity, err := readHostIdentity(ctx, c)
	if err != nil {
		return RequestLookup{}, apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not reach server "+host.Name+": "+err.Error())
	}
	if identity.WorkerHostRequestLookup < RequestLookupCapability {
		return RequestLookup{}, nil
	}
	var out struct {
		Exists        bool            `json:"exists"`
		Committed     bool            `json:"committed"`
		Ended         bool            `json:"ended"`
		InProgress    bool            `json:"inProgress"`
		Session       json.RawMessage `json:"session"`
		RetentionDays int             `json:"retentionDays"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/remote-host/client-requests/"+url.PathEscape(clientRequestID), nil, nil, &out); err != nil {
		return RequestLookup{}, forwardFailure(err)
	}
	// This computer also has the server delete the ended sessions it placed,
	// after its own retention for that server: the shorter of the two is how
	// long a request id surely stays known there.
	days := out.RetentionDays
	if own := retentionDays(host); days <= 0 || own < days {
		days = own
	}
	result := RequestLookup{Supported: true, Exists: out.Exists, Committed: out.Committed, Ended: out.Ended, InProgress: out.InProgress, RetentionDays: days}
	if out.Exists && len(out.Session) > 0 && strings.TrimSpace(string(out.Session)) != "null" {
		var project struct {
			ProjectID string `json:"projectId"`
		}
		_ = json.Unmarshal(out.Session, &project)
		rs, err := s.adoptSpawned(ctx, c, host, nil, nil, "", to.LocalProjectID, to.DisplayName, project.ProjectID, out.Session)
		if err != nil {
			return RequestLookup{}, err
		}
		result.Session = &rs
	}
	return result, nil
}
