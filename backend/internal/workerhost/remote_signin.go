package workerhost

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

var remoteSignInMethods = map[string]string{
	string(domain.HarnessCodex): "device_code",
}

// AgentSignInView is a server's own sign-in to a coding agent, started from
// this computer: the link and code to approve it with, and its status.
type AgentSignInView struct {
	ID         string    `json:"id"`
	Host       string    `json:"host"`
	AgentID    string    `json:"agentId"`
	Status     string    `json:"status"`
	LoginURL   string    `json:"loginUrl,omitempty"`
	DeviceCode string    `json:"deviceCode,omitempty"`
	ExpiresAt  time.Time `json:"expiresAt"`
	Server     *HostView `json:"server,omitempty"`
}

type remoteLoginSnapshot struct {
	ID         string    `json:"id"`
	AgentID    string    `json:"agentId"`
	Status     string    `json:"status"`
	LoginURL   string    `json:"loginUrl"`
	DeviceCode string    `json:"deviceCode"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

func remoteSignInMethod(agent string) (string, error) {
	if method, ok := remoteSignInMethods[agent]; ok {
		return method, nil
	}
	return "", apierr.Invalid("WORKER_HOST_SIGN_IN_AGENT_UNSUPPORTED",
		"Only Codex can be signed in on a server from this computer; sign "+agent+" in on the server itself",
		map[string]any{"agent": agent})
}

// StartAgentSignIn starts agent's own device sign-in on server name, as
// `codex login --device-auth` there would, and returns its link and code.
func (s *Service) StartAgentSignIn(ctx context.Context, name, agent string) (AgentSignInView, error) {
	agent = strings.TrimSpace(agent)
	method, err := remoteSignInMethod(agent)
	if err != nil {
		return AgentSignInView{}, err
	}
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return AgentSignInView{}, err
	}
	var snapshot remoteLoginSnapshot
	body := map[string]string{"method": method}
	if err := c.do(ctx, http.MethodPost, agentAuthPath(agent, ""), nil, body, &snapshot); err != nil {
		return AgentSignInView{}, remoteFailure("WORKER_HOST_SIGN_IN_FAILED", "Server "+host.Name+" could not start the sign-in", err)
	}
	return signInView(host.Name, agent, snapshot), nil
}

// AgentSignIn reads a sign-in started with StartAgentSignIn. Once it has
// succeeded, the server re-checks the agent and this computer re-checks the
// server, so it no longer needs a sign-in.
func (s *Service) AgentSignIn(ctx context.Context, name, agent, operationID string) (AgentSignInView, error) {
	return s.agentSignInCall(ctx, name, agent, operationID, http.MethodGet)
}

// CancelAgentSignIn stops a sign-in started with StartAgentSignIn.
func (s *Service) CancelAgentSignIn(ctx context.Context, name, agent, operationID string) (AgentSignInView, error) {
	return s.agentSignInCall(ctx, name, agent, operationID, http.MethodDelete)
}

func (s *Service) agentSignInCall(ctx context.Context, name, agent, operationID, method string) (AgentSignInView, error) {
	agent = strings.TrimSpace(agent)
	if _, err := remoteSignInMethod(agent); err != nil {
		return AgentSignInView{}, err
	}
	operationID = strings.TrimSpace(operationID)
	if operationID == "" {
		return AgentSignInView{}, apierr.Invalid("WORKER_HOST_SIGN_IN_REQUIRED", "Name the sign-in to read", map[string]any{"field": "operationId"})
	}
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return AgentSignInView{}, err
	}
	snapshot, err := c.readAgentSignIn(ctx, method, agent, operationID)
	if err != nil {
		return AgentSignInView{}, remoteFailure("WORKER_HOST_SIGN_IN_FAILED", "Server "+host.Name+" could not report the sign-in", err)
	}
	view := signInView(host.Name, agent, snapshot)
	if method != http.MethodGet || view.Status != "succeeded" {
		return view, nil
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/agents/"+url.PathEscape(agent)+"/probe", nil, nil, nil); err != nil {
		s.log.Warn("worker hosts: re-check agent after sign-in", "host", host.Name, "agent", agent, "error", err)
	}
	if server, err := s.Refresh(ctx, host.Name); err == nil {
		view.Server = &server
	} else {
		s.log.Warn("worker hosts: refresh after sign-in", "host", host.Name, "error", err)
	}
	return view, nil
}

func (c *client) readAgentSignIn(ctx context.Context, method, agent, id string) (remoteLoginSnapshot, error) {
	var snapshot remoteLoginSnapshot
	err := c.do(ctx, method, agentAuthPath(agent, id), nil, nil, &snapshot)
	return snapshot, err
}

func agentAuthPath(agent, operationID string) string {
	path := "/api/v1/agents/" + url.PathEscape(agent) + "/auth/operations"
	if operationID != "" {
		path += "/" + url.PathEscape(operationID)
	}
	return path
}

func signInView(host, agent string, snapshot remoteLoginSnapshot) AgentSignInView {
	view := AgentSignInView{
		ID: snapshot.ID, Host: host, AgentID: snapshot.AgentID, Status: snapshot.Status,
		LoginURL: snapshot.LoginURL, DeviceCode: snapshot.DeviceCode, ExpiresAt: snapshot.ExpiresAt,
	}
	if view.AgentID == "" {
		view.AgentID = agent
	}
	return view
}
