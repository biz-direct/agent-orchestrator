package workerhost

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// Variables so tests can shorten them.
var (
	// healthTimeout bounds each call of a health check.
	healthTimeout = 10 * time.Second
	// readinessTimeout bounds the host's agent sign-in check, which may run
	// the agents' own checks when its cached results are stale.
	readinessTimeout = 45 * time.Second
)

// CheckAll checks every paired host and records the result.
func (s *Service) CheckAll(ctx context.Context) {
	hosts, err := s.registry.ListWorkerHosts(ctx)
	if err != nil {
		s.log.Warn("worker hosts: list hosts", "error", err)
		return
	}
	for _, host := range hosts {
		if ctx.Err() != nil {
			return
		}
		s.recordHealth(ctx, host, s.checkHealth(ctx, host))
	}
}

// Check checks one host now and returns it with the result.
func (s *Service) Check(ctx context.Context, name string) (HostView, error) {
	host, err := s.host(ctx, name)
	if err != nil {
		return HostView{}, err
	}
	host.Health = s.checkHealth(ctx, host)
	if err := s.registry.RecordWorkerHostHealth(ctx, host.Name, host.Health); err != nil {
		return HostView{}, err
	}
	return s.view(ctx, host), nil
}

func (s *Service) recordHealth(ctx context.Context, host domain.WorkerHost, health domain.WorkerHostHealth) {
	if health.State != host.Health.State {
		s.log.Info("worker hosts: state changed", "host", host.Name, "from", host.Health.State, "to", health.State, "reason", health.Reason)
	}
	if err := s.registry.RecordWorkerHostHealth(ctx, host.Name, health); err != nil {
		s.log.Warn("worker hosts: record health", "host", host.Name, "error", err)
	}
}

// checkHealth asks the host who it is, whether it still accepts this
// computer's credential, how many live workers it runs, whether it speaks a
// supported worker-host protocol, and whether GitHub and a coding agent are
// signed in on it.
func (s *Service) checkHealth(ctx context.Context, host domain.WorkerHost) domain.WorkerHostHealth {
	health, _ := s.checkHealthCause(ctx, host)
	return health
}

// unreachableCause says why a health check found a host unreachable.
type unreachableCause int

const (
	reachable unreachableCause = iota
	// noAnswer: nothing answered, another installation answers at the
	// address, or the host failed mid-check.
	noAnswer
	// credentialMissing: the host answers as itself, but this computer has no
	// credential for it.
	credentialMissing
	// credentialRejected: the host answers as itself but no longer accepts
	// this computer's credential.
	credentialRejected
)

// checkHealthCause is checkHealth that also says why a host is unreachable.
func (s *Service) checkHealthCause(ctx context.Context, host domain.WorkerHost) (domain.WorkerHostHealth, unreachableCause) {
	health, cause := s.probeHealth(ctx, host)
	if health.State == domain.WorkerHostStateUnreachable {
		s.counts.of(host.Name).setCapacity(false, nil, s.now())
	} else {
		cause = reachable
	}
	return health, cause
}

func (s *Service) probeHealth(ctx context.Context, host domain.WorkerHost) (domain.WorkerHostHealth, unreachableCause) {
	checkedAt := s.now().UTC()
	health := domain.WorkerHostHealth{State: domain.WorkerHostStateUnreachable, LiveWorkers: host.Health.LiveWorkers, CheckedAt: &checkedAt}
	// The sign-ins this check observed; none when it stopped before them, so
	// a host that cannot be checked shows no stale sign-ins.
	var signIns []SignIn
	defer func() { s.setSignIns(host.Name, signIns) }()

	var identity identityResponse
	probe := &client{http: s.http, base: host.URL, timeout: healthTimeout}
	if err := probe.do(ctx, http.MethodGet, "/api/v1/identity", nil, nil, &identity); err != nil {
		health.Reason = "Could not reach the server at " + host.URL
		return health, noAnswer
	}
	if identity.HostID != host.HostID {
		health.Reason = "A different AO installation answers at " + host.URL + "; pair the server again at its current address"
		return health, noAnswer
	}
	token, err := s.credentials.get(host.Name)
	if err != nil || token == "" {
		health.Reason = "This computer has no credential for the server; pair it again"
		return health, credentialMissing
	}
	c := &client{http: s.http, base: host.URL, bearer: token, hostID: host.HostID, timeout: healthTimeout}
	s.probeRelease(ctx, c, host.Name)

	workers, err := s.listLiveWorkers(ctx, c, s.counts.of(host.Name), healthTimeout)
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) && (remote.Status == http.StatusUnauthorized || remote.Status == http.StatusForbidden) {
			health.Reason = "The server no longer accepts this computer's credential (it may have been paired from another computer); pair it again"
			return health, credentialRejected
		}
		health.Reason = "The server did not answer: " + err.Error()
		return health, noAnswer
	}
	health.LiveWorkers = len(workers)

	// A host on a protocol this computer does not speak takes no new workers;
	// that comes before any missing sign-in, which it cannot act on anyway.
	health.ProtocolVersion = identity.WorkerHostProtocol
	if !ProtocolSupported(identity.WorkerHostProtocol) {
		s.counts.of(host.Name).setCapacity(false, nil, s.now())
		health.State = domain.WorkerHostStateNeedsUpdate
		health.Reason = needsUpdateReason(identity.WorkerHostProtocol)
		return health, noAnswer
	}

	s.checkCapacity(ctx, c, host, identity.WorkerHostCapacity == CapacityCapability)
	s.syncAccountHandoff(ctx, c, host.Name, identity.WorkerHostLimitRecovery >= LimitRecoveryCapability)

	github := s.githubSignIn(ctx, c)
	agent, agents := s.agentSignIn(ctx, c)
	signIns = append([]SignIn{{ID: githubSignInID, Label: "GitHub", State: github.state(), Fix: signInFixes[githubSignInID]}}, agents...)
	var unconfirmed []string
	if github == signInUnconfirmed {
		unconfirmed = append(unconfirmed, "GitHub")
	}
	if agent == signInUnconfirmed {
		unconfirmed = append(unconfirmed, "a coding agent")
	}
	switch {
	case github == signedOut || agent == signedOut:
		health.State = domain.WorkerHostStateNeedsSignIn
		health.Reason = signInReason(github, agent, agents)
	case len(unconfirmed) > 0:
		// A failed or inconclusive check proves nothing: keep the last sign-in
		// observation rather than promote the host to connected.
		if host.Health.State == domain.WorkerHostStateConnected || host.Health.State == domain.WorkerHostStateNeedsSignIn {
			health.State = host.Health.State
			health.Reason = host.Health.Reason
		} else {
			health.State = domain.WorkerHostStateUnknown
			health.Reason = "Could not confirm the sign-in to " + strings.Join(unconfirmed, " and ") + " on the server"
		}
	default:
		health.State = domain.WorkerHostStateConnected
		health.Reason = ""
	}
	return health, reachable
}

// signInResult is what a sign-in check observed on the host.
type signInResult int

const (
	// signInUnconfirmed means the check failed or the host could not tell.
	signInUnconfirmed signInResult = iota
	signedIn
	signedOut
)

// githubSignIn checks GitHub on the host. connected means a stored token;
// login is also resolved from the gh CLI.
func (s *Service) githubSignIn(ctx context.Context, c *client) signInResult {
	var github struct {
		Connected bool   `json:"connected"`
		Login     string `json:"login"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/github/status", nil, nil, &github); err != nil {
		s.log.Debug("worker hosts: github status", "host", c.base, "error", err)
		return signInUnconfirmed
	}
	if github.Connected || github.Login != "" {
		return signedIn
	}
	return signedOut
}

// agentSignIn checks the coding agents on the host with the same rules as
// domain.EffectiveAgentReadiness: one ready agent is enough, an agent whose
// readiness is unknown (including a configured but unverified credential)
// leaves the answer open, and otherwise none is signed in.
//
// One configured credential counts as signed in: a stored login whose access
// token has expired but whose refresh token is still valid. The host reads
// that from the credential's expiry metadata, and the agent renews it on its
// next run; the host does not renew it itself, because the refresh token is
// single-use and a check racing a running agent would sign the account out.
// Without this, a freshly paired host whose agent is signed in reads unknown
// until a worker has run there.
func (s *Service) agentSignIn(ctx context.Context, c *client) (signInResult, []SignIn) {
	slow := *c
	slow.timeout = readinessTimeout
	var readiness struct {
		Agents []struct {
			ID           string `json:"id"`
			Label        string `json:"label"`
			Installation struct {
				State string `json:"state"`
			} `json:"installation"`
			Authentication struct {
				State       string                       `json:"state"`
				Diagnostics []domain.AgentAuthDiagnostic `json:"diagnostics"`
			} `json:"authentication"`
		} `json:"agents"`
	}
	body := map[string]any{"purpose": string(domain.AgentReadinessPurposeDisplay)}
	if err := slow.do(ctx, http.MethodPost, "/api/v1/agents/readiness/ensure", nil, body, &readiness); err != nil {
		s.log.Debug("worker hosts: agent readiness", "host", c.base, "error", err)
		return signInUnconfirmed, nil
	}
	result := signedOut
	var agents []SignIn
	for _, agent := range readiness.Agents {
		installation := domain.AgentInstallationState(agent.Installation.State)
		authentication := domain.AgentAuthenticationState(agent.Authentication.State)
		if installation == domain.AgentInstallationNotInstalled {
			continue
		}
		observed := signInUnconfirmed
		switch domain.EffectiveAgentReadiness(installation, authentication) {
		case domain.AgentReadinessReady:
			observed = signedIn
		case domain.AgentReadinessNotReady:
			observed = signedOut
		}
		if installation == domain.AgentInstallationInstalled && authentication == domain.AgentAuthenticationConfigured &&
			domain.AgentAuthRenewalPending(agent.Authentication.Diagnostics) {
			observed = signedIn
		}
		agents = append(agents, agentSignInOf(agent.ID, agent.Label, observed))
		switch {
		case observed == signedIn:
			result = signedIn
		case observed == signInUnconfirmed && result == signedOut:
			result = signInUnconfirmed
		}
	}
	return result, agents
}

// probeRelease records the release the host runs, which decides whether this
// computer offers to update it. A host that does not say keeps the last one.
func (s *Service) probeRelease(ctx context.Context, c *client, name string) {
	var status hostUpdateStatus
	if err := c.do(ctx, http.MethodGet, "/api/v1/remote-host/update", nil, nil, &status); err != nil {
		s.log.Debug("worker hosts: read release", "host", name, "error", err)
		return
	}
	s.setRelease(name, strings.TrimPrefix(status.Version, "v"))
}
