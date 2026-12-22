package workerhost

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// SetDefaultCodexAccount sets the paired server's default for new Codex workers.
func (s *Service) SetDefaultCodexAccount(ctx context.Context, name, selector string) error {
	return s.changeCodexAccount(ctx, name, selector, http.MethodPost)
}

// RemoveCodexAccount removes a saved Codex account from a paired server.
func (s *Service) RemoveCodexAccount(ctx context.Context, name, selector string) error {
	return s.changeCodexAccount(ctx, name, selector, http.MethodDelete)
}

func (s *Service) changeCodexAccount(ctx context.Context, name, selector, method string) error {
	c, host, err := s.accountClient(ctx, name)
	if err != nil {
		return err
	}
	accounts, err := listRemoteCodexAccounts(ctx, c, host.Name, false)
	if err != nil {
		return err
	}
	account, err := selectServerCodexAccount(host.Name, selector, accounts)
	if err != nil {
		return err
	}
	path := remoteAccountsPath + "/" + url.PathEscape(account.ID)
	if method == http.MethodPost {
		path += "/default"
	} else if account.Device {
		return apierr.Conflict("WORKER_HOST_ACCOUNT_IS_DEVICE", "The main Codex login on server "+host.Name+" is managed by the Codex CLI there", nil)
	}
	if err := c.do(ctx, method, path, nil, nil, nil); err != nil {
		switch {
		case remoteAccountCode(err, "AGENT_ACCOUNT_IN_USE"):
			return apierr.Conflict("AGENT_ACCOUNT_IN_USE", "Server "+host.Name+" could not stop a worker using this account, so it kept the account. Stop that worker and try again.", nil)
		case remoteAccountCode(err, "AGENT_ACCOUNT_NOT_FOUND"):
			return apierr.NotFound("WORKER_HOST_ACCOUNT_NOT_FOUND", "That Codex account is no longer on server "+host.Name)
		default:
			return remoteAccountError(host.Name, err)
		}
	}
	return nil
}

func selectServerCodexAccount(host, selector string, accounts []remoteCodexAccount) (CodexAccountView, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return CodexAccountView{}, apierr.Invalid("WORKER_HOST_ACCOUNT_REQUIRED", "Choose a Codex account by its ID, name or email", nil)
	}
	for _, account := range accounts {
		if account.ID == selector {
			return account.CodexAccountView, nil
		}
	}
	var match CodexAccountView
	for _, account := range accounts {
		if account.ID == "" || (!strings.EqualFold(selector, account.Name) && !sameAccountEmail(selector, account.Email)) {
			continue
		}
		if match.ID != "" {
			return CodexAccountView{}, apierr.Conflict("WORKER_HOST_ACCOUNT_AMBIGUOUS", "More than one Codex account on server "+host+" matches; use its account ID", nil)
		}
		match = account.CodexAccountView
	}
	if match.ID == "" {
		return CodexAccountView{}, apierr.NotFound("WORKER_HOST_ACCOUNT_NOT_FOUND", "No matching Codex account on server "+host)
	}
	if match.Device || match.Kind == domain.AgentAccountKindAPIKey || match.Kind == domain.AgentAccountKindMetered {
		return CodexAccountView{}, apierr.Invalid("WORKER_HOST_ACCOUNT_ID_REQUIRED", "Use the server's account ID for its main CLI login or a per-token account (ao worker-host account ls "+host+")", nil)
	}
	return match, nil
}
