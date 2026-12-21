package workerhost_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

type accountMoveReply struct {
	Status     int
	Code       string         `json:"code"`
	Message    string         `json:"message"`
	Details    map[string]any `json:"details"`
	Codex      string         `json:"codex"`
	Transition struct {
		ID              string `json:"id"`
		Phase           string `json:"phase"`
		TargetAccountID string `json:"targetAccountId"`
	} `json:"transition"`
}

func (a *sessionsAPI) accountCall(method, path string, body any) accountMoveReply {
	a.t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, a.url+"/api/v1"+path, reader)
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	reply := accountMoveReply{Status: resp.StatusCode}
	if err := json.Unmarshal(raw, &reply); err != nil {
		a.t.Fatalf("%s %s: decode %s: %v", method, path, raw, err)
	}
	return reply
}

// A remote worker's account is read and moved through the existing session
// routes, which relay to its server: the CLI and the desktop act on a remote
// id exactly as on a local one, and only the server's account ids cross.
func TestAPIMovesARemoteWorkerToAnotherOfItsServersAccounts(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	mac := []domain.AgentAccount{
		{ID: "mac-work", Home: t.TempDir(), Name: "Work", Email: "work@example.test", Provider: domain.AgentAccountProviderCodex},
		{ID: "mac-spare", Home: t.TempDir(), Name: "Spare", Email: "spare@example.test", Provider: domain.AgentAccountProviderCodex},
	}
	api := newSessionsAPI(t, fake, func(d *workerhost.Deps) {
		d.LocalAccounts = func(context.Context) ([]domain.AgentAccount, error) { return mac, nil }
	})
	api.pair(fake)
	id := api.spawn().ID
	fake.SetServerCodexAccounts(id, [2]string{"server-main", "main@example.test"}, [2]string{"server-work", "WORK@example.test"})
	accounts := "/agents/accounts/sessions/" + id

	if got := api.accountCall(http.MethodGet, accounts, nil); got.Status != http.StatusOK || got.Codex != "server-main" {
		t.Fatalf("show must read the server's binding: %+v", got)
	}
	// The Mac's account is found on the server by its email.
	got := api.accountCall(http.MethodPut, accounts, map[string]any{"accountId": "mac-work"})
	if got.Status != http.StatusAccepted || got.Transition.ID != "move-1" || got.Transition.TargetAccountID != "server-work" {
		t.Fatalf("switch must start the server's handoff to its own account: %+v", got)
	}
	if moves := fake.SessionAccountMoves(); !slices.Equal(moves, []string{"server-work"}) {
		t.Fatalf("the server must be asked for its own account id only: %v", moves)
	}
	if got := api.accountCall(http.MethodGet, "/sessions/"+id+"/interface-transition", nil); got.Status != http.StatusOK || got.Transition.Phase != "completed" {
		t.Fatalf("waiting reads the move from the server: %+v", got)
	}
	if got := api.accountCall(http.MethodPut, accounts, map[string]any{"accountId": "server-main"}); got.Status != http.StatusAccepted {
		t.Fatalf("a server account id is used as is: %+v", got)
	}

	// An account only this computer has is refused with the way to add it.
	got = api.accountCall(http.MethodPut, accounts, map[string]any{"accountId": "mac-spare"})
	if got.Status != http.StatusConflict || got.Code != "WORKER_HOST_ACCOUNT_NOT_ON_SERVER" ||
		!strings.Contains(got.Message, "ao worker-host account add vm --account Spare") || got.Details["addToServer"] != true {
		t.Fatalf("a Mac-only account must be refused with Add to server: %+v", got)
	}
	if got := api.accountCall(http.MethodPut, accounts, map[string]any{"accountId": "nobody"}); got.Code != "WORKER_HOST_ACCOUNT_NOT_ON_SERVER" {
		t.Fatalf("an unknown account must be refused: %+v", got)
	}
	if moves := fake.SessionAccountMoves(); len(moves) != 2 {
		t.Fatalf("a refused switch must not reach the server: %v", moves)
	}

	fake.SetSessionAccountRoutesMissing()
	if got := api.accountCall(http.MethodGet, accounts, nil); got.Code != "WORKER_HOST_NEEDS_UPDATE" {
		t.Fatalf("an old server must be named as needing an update: %+v", got)
	}

	fake.Stop()
	if got := api.call(http.MethodPost, "/worker-hosts/vm/check", nil); got.Host.State != "unreachable" {
		t.Fatalf("the stopped host must be unreachable: %+v", got)
	}
	start := time.Now()
	for _, call := range []struct{ method, path string }{{http.MethodGet, accounts}, {http.MethodPut, accounts}, {http.MethodGet, "/sessions/" + id + "/interface-transition"}} {
		got := api.accountCall(call.method, call.path, map[string]any{"accountId": "server-work"})
		if got.Status != http.StatusServiceUnavailable || got.Code != "WORKER_HOST_UNREACHABLE" || !strings.Contains(got.Message, "vm cannot be reached") {
			t.Fatalf("%s %s on an unreachable server: %+v", call.method, call.path, got)
		}
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("an unreachable server must fail fast, took %s", time.Since(start))
	}
}

// A name, an email or a Mac account never guesses between two of the server's
// accounts with one email (two workspaces of one login), and never lands on an
// API key account or the server's own CLI login: those are picked by id.
func TestAPIRemoteAccountSwitchNeverGuessesAnAccountByEmail(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	mac := []domain.AgentAccount{
		{ID: "mac-work", Home: t.TempDir(), Name: "Work", Email: "work@example.test", Provider: domain.AgentAccountProviderCodex},
		{ID: "mac-spare", Home: t.TempDir(), Name: "Spare", Email: "spare@example.test", Provider: domain.AgentAccountProviderCodex},
		{ID: "mac-login", Home: t.TempDir(), Name: "Login", Email: "login@example.test", Provider: domain.AgentAccountProviderCodex},
	}
	api := newSessionsAPI(t, fake, func(d *workerhost.Deps) {
		d.LocalAccounts = func(context.Context) ([]domain.AgentAccount, error) { return mac, nil }
	})
	api.pair(fake)
	id := api.spawn().ID
	fake.SetServerCodexAccounts(id, [2]string{"server-main", "main@example.test"}, [2]string{"workspace-a", "work@example.test"})
	fake.AddServerCodexAccount("workspace-b", "WORK@example.test", false, false)
	fake.AddServerCodexAccount("spare-key", "spare@example.test", true, false)
	fake.AddServerCodexAccount("server-login", "login@example.test", false, true)
	accounts := "/agents/accounts/sessions/" + id
	refused := func(account, code, says string) {
		t.Helper()
		got := api.accountCall(http.MethodPut, accounts, map[string]any{"accountId": account})
		if got.Code != code || !strings.Contains(got.Message, says) {
			t.Fatalf("switch to %s: want %s saying %q, got %+v", account, code, says, got)
		}
	}

	for _, account := range []string{"mac-work", "Work", "work@example.test"} {
		refused(account, "WORKER_HOST_ACCOUNT_AMBIGUOUS", "use the server's account ID (ao worker-host account ls vm)")
	}
	// An API key account with the email is not the Mac's subscription account.
	for _, account := range []string{"mac-spare", "spare@example.test"} {
		refused(account, "WORKER_HOST_ACCOUNT_NOT_ON_SERVER", "ao worker-host account add vm --account Spare")
	}
	// The server's own login stays reachable, by the id the refusal names.
	for _, account := range []string{"mac-login", "login@example.test"} {
		refused(account, "WORKER_HOST_ACCOUNT_SERVER_LOGIN", "ao account switch <session> server-login")
	}
	if moves := fake.SessionAccountMoves(); len(moves) != 0 {
		t.Fatalf("a refused switch must not reach the server: %v", moves)
	}
	for _, account := range []string{"workspace-b", "spare-key", "server-login"} {
		if got := api.accountCall(http.MethodPut, accounts, map[string]any{"accountId": account}); got.Status != http.StatusAccepted || got.Transition.TargetAccountID != account {
			t.Fatalf("an explicit id picks any account: %s %+v", account, got)
		}
	}
}
