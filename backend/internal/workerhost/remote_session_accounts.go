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

// A remote worker's session id is the same on its server, so the server's own
// session-account and interface-transition routes answer for it. The relay
// sends the server's account id only: no login or token crosses the network.

func remoteSessionAccountsPath(sessionID string) string {
	return remoteAccountsPath + "/sessions/" + url.PathEscape(sessionID)
}

// sessionAccountClient returns a client for a remote worker's server, refusing
// at once while the server is known to be unreachable.
func (s *Service) sessionAccountClient(ctx context.Context, sessionID string) (*client, domain.WorkerHost, error) {
	_, c, host, err := s.owned(ctx, sessionID)
	if err != nil {
		return nil, host, err
	}
	if err := refuseUnreachable(host); err != nil {
		return nil, host, err
	}
	call := *c
	call.timeout = remoteAccountTimeout
	return &call, host, nil
}

// RemoteSessionAccounts reads the accounts a remote worker runs on, per
// provider, from its server. The ids are the server's account ids.
func (s *Service) RemoteSessionAccounts(ctx context.Context, sessionID string) (json.RawMessage, error) {
	c, host, err := s.sessionAccountClient(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var accounts json.RawMessage
	if err := c.do(ctx, http.MethodGet, remoteSessionAccountsPath(sessionID), nil, nil, &accounts); err != nil {
		return nil, sessionAccountFailure(host.Name, err)
	}
	return accounts, nil
}

// SwitchRemoteSessionAccount moves a remote worker to another of its server's
// accounts, through the server's own durable handoff, and returns the
// server's answer with the transition it started. account names a server
// account by id, name or email, or a saved account on this computer that the
// server has under the same email. One the server does not have is refused
// with a hint to add it to the server first.
func (s *Service) SwitchRemoteSessionAccount(ctx context.Context, sessionID, account string, stopTurn bool) (json.RawMessage, error) {
	c, host, err := s.sessionAccountClient(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	target, err := s.serverAccountFor(ctx, c, host.Name, account)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"accountId": target}
	if stopTurn {
		body["stopTurn"] = true
	}
	var started json.RawMessage
	if err := c.do(ctx, http.MethodPut, remoteSessionAccountsPath(sessionID), nil, body, &started); err != nil {
		return nil, sessionAccountFailure(host.Name, err)
	}
	s.requestSync(host.Name, sessionID)
	return started, nil
}

// RemoteInterfaceTransitionStatus reads a remote worker's latest handoff,
// such as an account move, from its server.
func (s *Service) RemoteInterfaceTransitionStatus(ctx context.Context, sessionID string) (json.RawMessage, error) {
	c, host, err := s.sessionAccountClient(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var status json.RawMessage
	if err := c.do(ctx, http.MethodGet, sessionPath(sessionID, "interface-transition"), nil, nil, &status); err != nil {
		return nil, sessionAccountFailure(host.Name, err)
	}
	return status, nil
}

// serverAccountFor resolves what the caller named to one of the server's
// account ids. An id picks any account. A name or email, or a saved account on
// this computer (by its email), picks only the server's own Codex
// subscription sign-ins, as adding an account does: never an API key account
// nor the server's CLI login, and never one of two that match (such as two
// workspaces of one login). Those are picked by id.
func (s *Service) serverAccountFor(ctx context.Context, c *client, host, selector string) (string, error) {
	accounts, err := listServerAccounts(ctx, c, host)
	if err != nil {
		return "", err
	}
	return s.matchServerAccount(ctx, accounts, host, selector, domain.AgentAccountProviderCodex)
}

// listServerAccounts reads every account on a server, of every agent.
func listServerAccounts(ctx context.Context, c *client, host string) ([]remoteCodexAccount, error) {
	var result struct {
		Accounts []remoteCodexAccount `json:"accounts"`
	}
	if err := c.do(ctx, http.MethodGet, remoteAccountsPath, nil, nil, &result); err != nil {
		return nil, sessionAccountFailure(host, err)
	}
	return result.Accounts, nil
}

// matchServerAccount resolves selector among a server's accounts by the
// rules of serverAccountFor, for provider's accounts.
func (s *Service) matchServerAccount(ctx context.Context, accounts []remoteCodexAccount, host, selector string, provider domain.AgentAccountProvider) (string, error) {
	selector = strings.TrimSpace(selector)
	for _, account := range accounts {
		if account.ID == selector {
			return account.ID, nil
		}
	}
	if selector == "" {
		return "", apierr.Invalid("WORKER_HOST_ACCOUNT_REQUIRED", "Name one of server "+host+"'s accounts", nil)
	}
	agent := providerLabel(provider)
	byID := "; use the server's account ID (ao worker-host account ls " + host + ")"
	// pick returns the one subscription sign-in that matches, and the
	// server's CLI login when only that one does.
	pick := func(matches func(remoteCodexAccount) bool) (id, login string, err error) {
		for _, account := range accounts {
			if account.Provider != provider || account.Kind == domain.AgentAccountKindAPIKey || account.Kind == domain.AgentAccountKindMetered || !matches(account) {
				continue
			}
			if account.Device {
				login = account.ID
				continue
			}
			if id != "" {
				return "", "", apierr.Invalid("WORKER_HOST_ACCOUNT_AMBIGUOUS", "More than one "+agent+" account on server "+host+" matches "+selector+byID, nil)
			}
			id = account.ID
		}
		return id, login, nil
	}
	id, login, err := pick(func(account remoteCodexAccount) bool {
		return strings.EqualFold(selector, account.Name) || sameAccountEmail(selector, account.Email)
	})
	if err != nil || id != "" {
		return id, err
	}
	name := selector
	// Only Codex accounts on this computer can be added to a server, so only
	// they are matched to the server's by email.
	if provider == domain.AgentAccountProviderCodex {
		if local, lerr := s.localCodexAccount(ctx, selector); lerr == nil {
			var localLogin string
			id, localLogin, err = pick(func(account remoteCodexAccount) bool { return sameAccountEmail(local.Email, account.Email) })
			if err != nil || id != "" {
				return id, err
			}
			if login == "" {
				login = localLogin
			}
			name = local.Name
			if name == "" {
				name = local.Email
			}
		}
	}
	if login != "" {
		return "", apierr.Invalid("WORKER_HOST_ACCOUNT_SERVER_LOGIN", "Only server "+host+"'s own "+agent+" login matches "+selector+
			". To move the worker to it, use its account ID: ao account switch <session> "+login, map[string]any{"server": host, "accountId": login})
	}
	if provider != domain.AgentAccountProviderCodex {
		return "", apierr.Conflict("WORKER_HOST_ACCOUNT_NOT_ON_SERVER",
			"Server "+host+" has no "+agent+" account "+name+byID, map[string]any{"server": host, "account": name})
	}
	return "", apierr.Conflict("WORKER_HOST_ACCOUNT_NOT_ON_SERVER",
		"Server "+host+" has no account "+name+". Add it to the server first: ao worker-host account add "+host+" --account "+name+
			", or in Settings → Accounts with Add to server.",
		map[string]any{"server": host, "account": name, "addToServer": true})
}

// providerLabel names a provider's accounts for people.
func providerLabel(p domain.AgentAccountProvider) string {
	switch p {
	case domain.AgentAccountProviderCodex:
		return "Codex"
	case domain.AgentAccountProviderClaude:
		return "Claude Code"
	}
	return string(p)
}

// sessionAccountFailure keeps the server's refusal, such as a busy session,
// and names a server too old to relay the action.
func sessionAccountFailure(host string, err error) error {
	var remote *RemoteError
	if errors.As(err, &remote) && (remote.Status == http.StatusMethodNotAllowed || remote.Status == http.StatusNotImplemented ||
		(remote.Status == http.StatusNotFound && (remote.Code == "" || remote.Code == "ROUTE_NOT_FOUND"))) {
		return apierr.Conflict("WORKER_HOST_NEEDS_UPDATE", "Server "+host+" does not support this account action. Run ao worker-host update "+host+" and try again.", nil)
	}
	if !errors.As(err, &remote) {
		return apierr.Unavailable("WORKER_HOST_UNREACHABLE", "The server "+host+" cannot be reached right now; its workers keep running there")
	}
	return forwardFailure(err)
}
