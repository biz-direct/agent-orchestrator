package workerhost

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

const (
	remoteAccountsPath    = "/api/v1/agents/accounts"
	remoteCodex           = string(domain.HarnessCodex)
	remoteAccountLifetime = 15 * time.Minute
	remoteAccountTimeout  = 15 * time.Second
)

var remoteAccountPoll = 2 * time.Second
var remoteCodexDeviceCode = regexp.MustCompile(`^[A-Z0-9]{4}-[A-Z0-9]{4,5}$`)

// CodexAccountView contains only display metadata and limits.
type CodexAccountView struct {
	ID       string                     `json:"id"`
	Name     string                     `json:"name"`
	Email    string                     `json:"email"`
	OrgName  string                     `json:"orgName,omitempty"`
	Kind     domain.AgentAccountKind    `json:"kind,omitempty" enum:"subscription,setup_token,api_key,metered"`
	Device   bool                       `json:"device"`
	SignedIn bool                       `json:"signedIn"`
	LoggedIn bool                       `json:"loggedIn,omitempty"`
	Default  bool                       `json:"default"`
	Limits   *domain.AgentAccountLimits `json:"limits,omitempty"`
}

// AccountAddView is a server sign-in and its verified result.
type AccountAddView struct {
	ID            string            `json:"id"`
	Status        string            `json:"status" enum:"running,succeeded,cancelled"`
	LoginURL      string            `json:"loginUrl,omitempty"`
	DeviceCode    string            `json:"deviceCode,omitempty"`
	ExpiresAt     time.Time         `json:"expiresAt"`
	Account       *CodexAccountView `json:"account,omitempty"`
	SignedInAgain bool              `json:"signedInAgain,omitempty"`
}

type remoteCodexAccount struct {
	CodexAccountView
	Provider domain.AgentAccountProvider `json:"provider"`
}

type remoteAccountLogin struct {
	OperationID     string `json:"operationId"`
	AuthOperationID string `json:"authOperationId"`
}

type accountAdd struct {
	view   AccountAddView
	err    error
	cancel context.CancelFunc
	done   chan struct{}
}

// CodexAccounts lists Codex accounts on a paired server.
func (s *Service) CodexAccounts(ctx context.Context, name string, refresh bool) ([]CodexAccountView, error) {
	c, host, err := s.accountClient(ctx, name)
	if err != nil {
		return nil, err
	}
	accounts, err := listRemoteCodexAccounts(ctx, c, host.Name, refresh)
	if err != nil {
		return nil, err
	}
	out := make([]CodexAccountView, 0, len(accounts))
	for _, account := range accounts {
		out = append(out, account.CodexAccountView)
	}
	return out, nil
}

func (s *Service) accountClient(ctx context.Context, name string) (*client, domain.WorkerHost, error) {
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return nil, host, err
	}
	if hostState(host) == domain.WorkerHostStateUnreachable {
		return nil, host, apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Server "+host.Name+" is unreachable. Refresh it once it is back online.")
	}
	c.timeout = remoteAccountTimeout
	return c, host, nil
}

func listRemoteCodexAccounts(ctx context.Context, c *client, host string, refresh bool) ([]remoteCodexAccount, error) {
	var result struct {
		Accounts []remoteCodexAccount `json:"accounts"`
	}
	var query map[string]string
	if refresh {
		query = map[string]string{"refresh": "true"}
	}
	if err := c.do(ctx, http.MethodGet, remoteAccountsPath, query, nil, &result); err != nil {
		return nil, remoteAccountError(host, err)
	}
	codex := result.Accounts[:0]
	for _, account := range result.Accounts {
		if account.Provider == domain.AgentAccountProviderCodex {
			codex = append(codex, account)
		}
	}
	return codex, nil
}

// StartAccountAdd begins a server-owned sign-in for a saved local account.
func (s *Service) StartAccountAdd(ctx context.Context, name, selector string) (AccountAddView, error) {
	account, err := s.localCodexAccount(ctx, selector)
	if err != nil {
		return AccountAddView{}, err
	}
	c, host, err := s.accountClient(ctx, name)
	if err != nil {
		return AccountAddView{}, err
	}
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	if prev := s.accountAdds[host.Name]; prev != nil {
		select {
		case <-prev.done:
		default:
			return AccountAddView{}, apierr.Conflict("WORKER_HOST_ACCOUNT_ADD_RUNNING", "An account sign-in is already running on server "+host.Name, nil)
		}
	}
	if s.accountAdds == nil {
		s.accountAdds = make(map[string]*accountAdd)
	}
	view := AccountAddView{ID: uuid.NewString(), Status: "running", ExpiresAt: time.Now().Add(remoteAccountLifetime)}
	runCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), view.ExpiresAt)
	op := &accountAdd{view: view, cancel: cancel, done: make(chan struct{})}
	s.accountAdds[host.Name] = op
	go s.runAccountAdd(runCtx, c, host.Name, op, account)
	return view, nil
}

func (s *Service) localCodexAccount(ctx context.Context, selector string) (domain.AgentAccount, error) {
	if s.localAccounts == nil {
		return domain.AgentAccount{}, apierr.Unavailable("WORKER_HOST_ACCOUNTS_UNAVAILABLE", "Saved accounts are not available on this computer")
	}
	accounts, err := s.localAccounts(ctx)
	if err != nil {
		return domain.AgentAccount{}, err
	}
	selector = strings.TrimSpace(selector)
	var match domain.AgentAccount
	for _, account := range accounts {
		if account.Provider != domain.AgentAccountProviderCodex || account.Device() || account.APIKey() || strings.TrimSpace(account.Email) == "" {
			continue
		}
		if selector == account.ID {
			return account, nil
		}
		if selector != "" && (strings.EqualFold(selector, account.Email) || strings.EqualFold(selector, account.Name)) {
			if match.ID != "" {
				return domain.AgentAccount{}, apierr.Invalid("WORKER_HOST_ACCOUNT_AMBIGUOUS", "More than one saved Codex account matches; use its account ID", nil)
			}
			match = account
		}
	}
	if match.ID == "" {
		return match, apierr.NotFound("WORKER_HOST_ACCOUNT_NOT_FOUND", "Choose a saved Codex subscription account on this computer with a known email")
	}
	return match, nil
}

// AccountAdd reads an operation or cancels it and waits for cleanup.
func (s *Service) AccountAdd(ctx context.Context, name, id string, cancel bool) (AccountAddView, error) {
	s.accountMu.Lock()
	op := s.accountAdds[name]
	if op == nil || op.view.ID != id {
		s.accountMu.Unlock()
		return AccountAddView{}, apierr.NotFound("WORKER_HOST_ACCOUNT_ADD_NOT_FOUND", "Unknown server account sign-in")
	}
	if cancel {
		op.cancel()
		s.accountMu.Unlock()
		select {
		case <-op.done:
		case <-ctx.Done():
			return AccountAddView{}, ctx.Err()
		}
		s.accountMu.Lock()
	}
	defer s.accountMu.Unlock()
	return op.view, op.err
}

func (s *Service) runAccountAdd(ctx context.Context, c *client, host string, op *accountAdd, local domain.AgentAccount) {
	defer op.cancel()
	account, signedInAgain, err := s.addRemoteAccount(ctx, c, host, op, local)
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	op.view.LoginURL, op.view.DeviceCode = "", ""
	op.view.Account = account
	switch {
	case errors.Is(err, context.Canceled):
		op.view.Status = "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		op.err = accountCodeExpired()
	case err != nil:
		op.err = err
	default:
		op.view.Status = "succeeded"
		op.view.SignedInAgain = signedInAgain
	}
	close(op.done)
}

func (s *Service) addRemoteAccount(ctx context.Context, c *client, host string, op *accountAdd, local domain.AgentAccount) (_ *CodexAccountView, _ bool, err error) {
	accounts, err := listRemoteCodexAccounts(ctx, c, host, false)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, err
	}
	path := remoteAccountsPath + "/login"
	body := map[string]string{"method": remoteSignInMethods[remoteCodex], "provider": remoteCodex, "name": local.Name}
	var existing string
	var deviceMatch bool
	for _, account := range accounts {
		if account.ID == "" || !sameAccountEmail(account.Email, local.Email) || account.Kind == domain.AgentAccountKindAPIKey || account.Kind == domain.AgentAccountKindMetered {
			continue
		}
		if account.Device {
			deviceMatch = true
			continue
		}
		if existing != "" {
			return nil, false, apierr.Conflict("WORKER_HOST_ACCOUNT_AMBIGUOUS", "More than one saved account on server "+host+" has that email", nil)
		}
		existing = account.ID
		path = remoteAccountsPath + "/" + url.PathEscape(existing) + "/login"
		body = map[string]string{"method": remoteSignInMethods[remoteCodex]}
	}
	if existing != "" && deviceMatch {
		return nil, false, apierr.Conflict("WORKER_HOST_ACCOUNT_AMBIGUOUS", "A saved account and the main Codex login on server "+host+" both have that email", nil)
	}
	if deviceMatch {
		return nil, false, apierr.Conflict("WORKER_HOST_ACCOUNT_IS_DEVICE", "That email belongs to the server's main Codex login; use ao worker-host sign-in "+host+" instead", nil)
	}
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	var login remoteAccountLogin
	if err := c.do(context.WithoutCancel(ctx), http.MethodPost, path, nil, body, &login); err != nil {
		return nil, false, remoteAccountError(host, err)
	}
	if login.OperationID == "" {
		return nil, false, remoteAccountError(host, &RemoteError{Status: http.StatusNotImplemented})
	}
	loginPath := remoteAccountsPath + "/login/" + url.PathEscape(login.OperationID)
	defer func() {
		if err == nil {
			return
		}
		cleanup := *c
		cleanup.timeout = 5 * time.Second
		cleanupCtx := context.WithoutCancel(ctx)
		if cleanupErr := cleanup.do(cleanupCtx, http.MethodPost, loginPath+"/cancel", nil, nil, nil); cleanupErr != nil && !remoteAccountCode(cleanupErr, "AGENT_ACCOUNT_LOGIN_NOT_FOUND") {
			if login.AuthOperationID != "" {
				_ = cleanup.do(cleanupCtx, http.MethodDelete, agentAuthPath(remoteCodex, login.AuthOperationID), nil, nil, nil)
			}
			if errors.Is(err, context.Canceled) {
				err = apierr.Unavailable("WORKER_HOST_ACCOUNT_CANCEL_UNCONFIRMED", "Could not confirm cancellation on server "+host+"; the pending code expires on the server")
			}
		}
	}()
	if login.AuthOperationID == "" {
		return nil, false, remoteAccountError(host, &RemoteError{Status: http.StatusNotImplemented})
	}
	if err := s.waitForRemoteAccountAuth(ctx, c, host, op, login.AuthOperationID); err != nil {
		return nil, false, err
	}
	account, err := verifyRemoteAccount(ctx, c, host, loginPath, login.OperationID, existing, local.Email)
	return account, existing != "", err
}

func (s *Service) waitForRemoteAccountAuth(ctx context.Context, c *client, host string, op *accountAdd, id string) error {
	for {
		snapshot, err := c.readAgentSignIn(ctx, http.MethodGet, remoteCodex, id)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return remoteAccountError(host, err)
		}
		switch snapshot.Status {
		case "succeeded":
			return nil
		case "timed_out":
			return accountCodeExpired()
		case "cancelled":
			return context.Canceled
		case "running":
			if !snapshot.ExpiresAt.IsZero() && !time.Now().Before(snapshot.ExpiresAt) {
				return accountCodeExpired()
			}
			s.accountMu.Lock()
			if !snapshot.ExpiresAt.IsZero() && snapshot.ExpiresAt.Before(op.view.ExpiresAt) {
				op.view.ExpiresAt = snapshot.ExpiresAt
			}
			op.view.LoginURL, op.view.DeviceCode = "", ""
			if snapshot.LoginURL == "https://auth.openai.com/codex/device" && remoteCodexDeviceCode.MatchString(snapshot.DeviceCode) {
				op.view.LoginURL, op.view.DeviceCode = snapshot.LoginURL, snapshot.DeviceCode
			}
			s.accountMu.Unlock()
		default:
			return apierr.Conflict("WORKER_HOST_ACCOUNT_SIGN_IN_FAILED", "The Codex sign-in did not finish on server "+host, nil)
		}
		if err := waitAccountPoll(ctx); err != nil {
			return err
		}
	}
}

func verifyRemoteAccount(ctx context.Context, c *client, host, loginPath, loginID, existing, expected string) (*CodexAccountView, error) {
	for ctx.Err() == nil {
		var result struct {
			Status         string             `json:"status"`
			Account        remoteCodexAccount `json:"account"`
			AttemptedEmail string             `json:"attemptedEmail"`
			MismatchReason string             `json:"mismatchReason"`
		}
		verify := *c
		verify.timeout = requestTimeout
		if err := verify.do(context.WithoutCancel(ctx), http.MethodPost, loginPath+"/verify", nil, nil, &result); err != nil {
			var refusal *RemoteError
			if existing != "" || (errors.As(err, &refusal) && refusal.Status != http.StatusInternalServerError) {
				return nil, remoteAccountError(host, err)
			}
			rows, listErr := listRemoteCodexAccounts(context.WithoutCancel(ctx), c, host, false)
			for _, row := range rows {
				if row.ID == loginID && !row.Device {
					result.Status, result.Account = "complete", row
					break
				}
			}
			if listErr != nil || result.Status == "" {
				return nil, apierr.Unavailable("WORKER_HOST_ACCOUNT_VERIFY_UNCONFIRMED", "Could not confirm the Codex account sign-in on server "+host+"; check its accounts before retrying")
			}
		}
		account := result.Account
		switch result.Status {
		case "waiting":
			if err := waitAccountPoll(ctx); err != nil {
				return nil, err
			}
			continue
		case "complete", "duplicate", "mismatch":
			actual := account.Email
			if result.Status == "mismatch" {
				// The same email in another ChatGPT workspace is not a second
				// email: name the workspace as the cause.
				if result.MismatchReason == "workspace" || sameAccountEmail(result.AttemptedEmail, expected) {
					return nil, apierr.Conflict("WORKER_HOST_ACCOUNT_MISMATCH", fmt.Sprintf("Server %s signed in %q to a different ChatGPT workspace; choose the account's workspace on the sign-in page and try again", host, expected), map[string]any{"expectedEmail": expected, "workspaceMismatch": true})
				}
				message := fmt.Sprintf("Server %s refused to sign in the existing account for %q with a different identity", host, expected)
				if result.AttemptedEmail != "" {
					message = fmt.Sprintf("Server %s refused to sign in the existing account for %q after verifying %q", host, expected, result.AttemptedEmail)
				}
				return nil, apierr.Conflict("WORKER_HOST_ACCOUNT_MISMATCH", message, map[string]any{"expectedEmail": expected, "actualEmail": result.AttemptedEmail})
			}
			if !sameAccountEmail(expected, actual) {
				removed := true
				if existing == "" && result.Status == "complete" {
					removed = false
					if account.ID == loginID && !account.Device && account.Provider == domain.AgentAccountProviderCodex {
						removed = removeMismatchedAccount(ctx, c, account.ID)
					}
				}
				message := fmt.Sprintf("Expected Codex email %q but server %s verified %q", expected, host, actual)
				if !removed {
					message += "; could not confirm removal of the new server account"
				}
				return nil, apierr.Conflict("WORKER_HOST_ACCOUNT_MISMATCH", message, map[string]any{"expectedEmail": expected, "actualEmail": actual, "cleanupUnconfirmed": !removed})
			}
			if account.Provider == domain.AgentAccountProviderCodex && account.SignedIn &&
				((existing == "" && (account.ID == loginID || result.Status == "duplicate")) || (existing != "" && account.ID == existing)) {
				return &account.CodexAccountView, nil
			}
		}
		return nil, apierr.Conflict("WORKER_HOST_ACCOUNT_SIGN_IN_FAILED", "Server "+host+" did not save the verified Codex sign-in", nil)
	}
	return nil, ctx.Err()
}

func waitAccountPoll(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(remoteAccountPoll):
		return nil
	}
}

func sameAccountEmail(a, b string) bool {
	return strings.TrimSpace(a) != "" && strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func accountCodeExpired() error {
	return apierr.Conflict("WORKER_HOST_ACCOUNT_CODE_EXPIRED", "The Codex sign-in code expired. Try again.", nil)
}

func remoteAccountCode(err error, code string) bool {
	var remote *RemoteError
	return errors.As(err, &remote) && remote.Code == code
}

func remoteAccountError(host string, err error) error {
	var remote *RemoteError
	if !errors.As(err, &remote) {
		return apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not reach server "+host+" to manage Codex accounts")
	}
	switch {
	case remote.Status == http.StatusMethodNotAllowed || remote.Status == http.StatusNotImplemented ||
		(remote.Status == http.StatusNotFound && (remote.Code == "" || remote.Code == "ROUTE_NOT_FOUND")) ||
		remote.Code == "AGENT_ACCOUNT_METHOD_INVALID" || remote.Code == "AGENT_AUTH_METHOD_UNSUPPORTED":
		return apierr.Conflict("WORKER_HOST_NEEDS_UPDATE", "Server "+host+" does not support this account action. Run ao worker-host update "+host+" and try again.", nil)
	default:
		return apierr.Conflict("WORKER_HOST_ACCOUNT_SIGN_IN_FAILED", fmt.Sprintf("Server %s refused the Codex account action (HTTP %d)", host, remote.Status), nil)
	}
}

func removeMismatchedAccount(ctx context.Context, c *client, id string) bool {
	err := c.do(context.WithoutCancel(ctx), http.MethodDelete, remoteAccountsPath+"/"+url.PathEscape(id), nil, nil, nil)
	return err == nil || remoteAccountCode(err, "AGENT_ACCOUNT_NOT_FOUND")
}
