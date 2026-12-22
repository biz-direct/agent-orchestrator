package workerhost

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A remote Codex spawn relies on the server's own Codex sign-in: this
// computer's Codex accounts never take part (none exist in these tests), and
// a server signed in to Codex takes the worker.
func TestRemoteCodexSpawnReliesOnTheServersSignIn(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	host.set(func(h *fakeHost) { h.codexAuth = "authorized" })
	if _, err := svc.Check(ctx, "vm"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"}); err != nil {
		t.Fatalf("a server signed in to Codex must take a Codex worker: %v", err)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.spawned) != 1 || host.spawned[0]["harness"] != "codex" {
		t.Fatalf("spawned %+v", host.spawned)
	}
}

// A server whose Codex is signed out refuses a Codex worker naming Codex and
// the command that signs it in there, even though another agent is signed in
// so the server itself is connected.
func TestRemoteSpawnRefusesAnAgentSignedOutOnTheServer(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	host.set(func(h *fakeHost) { h.codexAuth = "unauthorized" })
	view, err := svc.Check(ctx, "vm")
	if err != nil {
		t.Fatal(err)
	}
	if view.State != "connected" {
		t.Fatalf("Claude Code is signed in, so the server is connected: %+v", view)
	}
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"})
	if apiCode(err) != "WORKER_HOST_NEEDS_SIGN_IN" ||
		!strings.Contains(apiMessage(err), "Codex CLI") || !strings.Contains(apiMessage(err), "codex login --device-auth") {
		t.Fatalf("want a refusal naming Codex, got %v", err)
	}
	assertNothingStarted(t, svc, host)

	// Signed in on the server since: the spawn checks again and goes through.
	host.set(func(h *fakeHost) { h.codexAuth = "authorized" })
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"}); err != nil {
		t.Fatalf("a server signed in since must take the worker: %v", err)
	}
}

// A pool skips a server whose Codex is signed out for a Codex worker, and
// says why when no server can take it.
func TestPoolSkipsAServerWhoseAgentIsSignedOut(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	hosts["a"].fake.set(func(h *fakeHost) { h.codexAuth = "unauthorized" })
	hosts["b"].fake.set(func(h *fakeHost) { h.codexAuth = "authorized" })
	for _, name := range []string{"a", "b"} {
		host, err := svc.host(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		svc.recordHealth(ctx, host, svc.checkHealth(ctx, host))
	}
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if rs.Host != "b" || len(rs.PoolChoice.Skipped) != 1 || rs.PoolChoice.Skipped[0].Code != "WORKER_HOST_NEEDS_SIGN_IN" ||
		!strings.Contains(rs.PoolChoice.Skipped[0].Reason, "Codex") {
		t.Fatalf("%+v on %s", rs.PoolChoice, rs.Host)
	}

	hosts["b"].fake.set(func(h *fakeHost) { h.codexAuth = "unauthorized" })
	b, err := svc.host(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	svc.recordHealth(ctx, b, svc.checkHealth(ctx, b))
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex"})
	_, servers := poolRefusalOf(t, err)
	if len(servers) != 2 || servers[0].Code != "WORKER_HOST_NEEDS_SIGN_IN" || servers[1].Code != "WORKER_HOST_NEEDS_SIGN_IN" {
		t.Fatalf("every server needs Codex signed in: %+v", servers)
	}
}

// A server whose AO still runs the desktop Codex account check answers
// CODEX_ACCOUNT_AUTH_UNVERIFIED, whose message points at Settings on the
// server. It is reported as the server needing Codex signed in, and a pool
// tries the next server, since no worker exists on the one that refused.
func TestHostCodexAccountRefusalIsReportedAsTheServerNeedingSignIn(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	host.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "CODEX_ACCOUNT_AUTH_UNVERIFIED", Message: "Add or sign in to a Codex account in Settings before starting a Codex session"}
	})
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"})
	if apiCode(err) != "WORKER_HOST_NEEDS_SIGN_IN" || !strings.Contains(apiMessage(err), "Codex") ||
		!strings.Contains(apiMessage(err), "codex login --device-auth") || strings.Contains(apiMessage(err), "Settings") {
		t.Fatalf("got %v", err)
	}

	pool, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	hosts["a"].fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "CODEX_ACCOUNT_AUTH_UNVERIFIED", Message: "Add or sign in to a Codex account in Settings"}
	})
	hosts["b"].fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "CODEX_ACCOUNT_AUTH_UNVERIFIED", Message: "Add or sign in to a Codex account in Settings"}
	})
	_, err = pool.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex"})
	_, servers := poolRefusalOf(t, err)
	if len(servers) != 2 || servers[0].Code != "WORKER_HOST_NEEDS_SIGN_IN" || servers[1].Code != "WORKER_HOST_NEEDS_SIGN_IN" {
		t.Fatalf("both servers were tried and each needs Codex signed in: %+v", servers)
	}
}

// A server is signed in to Codex from this computer through its own device
// sign-in: this computer relays the link and code, and once the sign-in has
// succeeded the server re-checks Codex and leaves needs sign-in.
func TestServerSignsInToCodexFromThisComputer(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	host.set(func(h *fakeHost) { h.agentSignedOut, h.codexAuth = true, "unauthorized" })
	if view, err := svc.Check(ctx, "vm"); err != nil || view.State != "needs_sign_in" {
		t.Fatalf("no agent is signed in: %+v %v", view, err)
	}

	if _, err := svc.StartAgentSignIn(ctx, "vm", "claude-code"); apiCode(err) != "WORKER_HOST_SIGN_IN_AGENT_UNSUPPORTED" {
		t.Fatalf("only Codex is supported, got %v", err)
	}
	started, err := svc.StartAgentSignIn(ctx, "vm", "codex")
	if err != nil {
		t.Fatal(err)
	}
	if started.ID != "op-1" || started.Status != "running" || started.DeviceCode != "" {
		t.Fatalf("a server answers the start before Codex prints its code: %+v", started)
	}
	running, err := svc.AgentSignIn(ctx, "vm", "codex", started.ID)
	if err != nil || running.Status != "running" || running.DeviceCode != "ABCD-1234" || running.LoginURL == "" || running.Server != nil {
		t.Fatalf("a running sign-in carries the code and re-checks nothing: %+v %v", running, err)
	}

	host.set(func(h *fakeHost) { h.signInStatus, h.codexAuth = "succeeded", "authorized" })
	done, err := svc.AgentSignIn(ctx, "vm", "codex", started.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != "succeeded" || done.DeviceCode != "" || done.Server == nil || done.Server.State != "connected" {
		t.Fatalf("a succeeded sign-in returns the re-checked server: %+v", done)
	}
	host.mu.Lock()
	methods, probed := host.signInMethods, host.probed
	host.mu.Unlock()
	if len(methods) != 1 || methods[0] != "codex:device_code" || len(probed) != 1 || probed[0] != "codex" {
		t.Fatalf("started %v, probed %v", methods, probed)
	}

	cancelled, err := svc.CancelAgentSignIn(ctx, "vm", "codex", started.ID)
	if err != nil || cancelled.Status != "cancelled" {
		t.Fatalf("cancel: %+v %v", cancelled, err)
	}
}

type fakeSavedAccounts struct {
	rows            []remoteCodexAccount
	existing, name  string
	actualEmail     string
	startRefusal    string
	cancelled       bool
	pollUnreachable bool
	dropVerify      bool
	otherWorkspace  bool
	// clockSkew sets the account list's Date header that far from this
	// computer's clock; listFails answers it 500.
	clockSkew time.Duration
	listFails bool
}

func (f *fakeHost) registerSavedAccounts(t *testing.T, mux *http.ServeMux, authed func(http.HandlerFunc) http.HandlerFunc, write func(http.ResponseWriter, int, any)) {
	mux.HandleFunc("GET "+remoteAccountsPath, authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.savedAccounts.listFails {
			write(w, http.StatusInternalServerError, map[string]string{"code": "INTERNAL", "message": "accounts unavailable"})
			return
		}
		if skew := f.savedAccounts.clockSkew; skew != 0 {
			w.Header().Set("Date", time.Now().Add(skew).UTC().Format(http.TimeFormat))
		}
		write(w, http.StatusOK, map[string]any{"accounts": f.savedAccounts.rows})
	}))
	start := authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		a := &f.savedAccounts
		if a.startRefusal != "" {
			status := http.StatusBadRequest
			if a.startRefusal == "ROUTE_NOT_FOUND" {
				status = http.StatusNotFound
			}
			write(w, status, map[string]string{"code": a.startRefusal})
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		existing := r.PathValue("account")
		if body["method"] != "device_code" || (existing == "" && (len(body) != 3 || body["provider"] != "codex")) || (existing != "" && len(body) != 1) {
			t.Error("expected only the remote sign-in method and new account metadata")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		a.existing, a.name = existing, body["name"]
		write(w, http.StatusAccepted, remoteAccountLogin{OperationID: "saved-op", AuthOperationID: "op-1"})
	})
	mux.HandleFunc("POST "+remoteAccountsPath+"/login", start)
	mux.HandleFunc("POST "+remoteAccountsPath+"/{account}/login", start)
	mux.HandleFunc("POST "+remoteAccountsPath+"/login/saved-op/cancel", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.savedAccounts.cancelled, f.signInStatus = true, "cancelled"
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST "+remoteAccountsPath+"/login/saved-op/verify", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		a := &f.savedAccounts
		if f.signInStatus != "succeeded" {
			write(w, http.StatusOK, map[string]string{"status": "waiting"})
			return
		}
		for i := range a.rows {
			row := &a.rows[i]
			if a.existing != "" && row.ID == a.existing {
				if a.otherWorkspace {
					write(w, http.StatusOK, map[string]any{"status": "mismatch", "account": row, "mismatchReason": "workspace"})
					return
				}
				if !sameAccountEmail(row.Email, a.actualEmail) {
					write(w, http.StatusOK, map[string]any{"status": "mismatch", "account": row, "attemptedEmail": a.actualEmail})
					return
				}
				row.SignedIn = true
				write(w, http.StatusOK, map[string]any{"status": "complete", "account": row})
				return
			}
		}
		account := remoteCodexAccount{
			Provider: domain.AgentAccountProviderCodex,
			CodexAccountView: CodexAccountView{ID: "saved-op", Name: a.name, Email: a.actualEmail, SignedIn: true, Default: true,
				Limits: &domain.AgentAccountLimits{Windows: []domain.AgentAccountLimitWindow{{Label: "Weekly", UsedPercent: 20}}}},
		}
		a.rows = append(a.rows, account)
		if a.dropVerify {
			panic(http.ErrAbortHandler)
		}
		write(w, http.StatusOK, map[string]any{"status": "complete", "account": account})
	}))
	mux.HandleFunc("POST "+remoteAccountsPath+"/{account}/default", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for i := range f.savedAccounts.rows {
			row := &f.savedAccounts.rows[i]
			if row.Provider == domain.AgentAccountProviderCodex {
				row.Default = row.ID == r.PathValue("account")
			}
		}
		write(w, http.StatusOK, map[string]any{"accounts": f.savedAccounts.rows})
	}))
	mux.HandleFunc("DELETE "+remoteAccountsPath+"/{account}", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		a := &f.savedAccounts
		for i, row := range a.rows {
			if row.ID == r.PathValue("account") {
				a.rows = append(a.rows[:i], a.rows[i+1:]...)
				break
			}
		}
		write(w, http.StatusOK, map[string]any{"accounts": a.rows})
	}))
}

func TestWorkerHostSavedCodexAccount(t *testing.T) {
	oldPoll := remoteAccountPoll
	remoteAccountPoll = time.Millisecond
	t.Cleanup(func() { remoteAccountPoll = oldPoll })
	const expected = "person@example.test"
	for _, tc := range []struct {
		name, status, code  string
		existing, mainLogin bool
	}{
		{name: "new", status: "succeeded"},
		{name: "sign in again", status: "succeeded", existing: true},
		{name: "sign in again when main login shares email", status: "succeeded", existing: true, mainLogin: true},
		{name: "main login only", status: "unsupported", code: "WORKER_HOST_ACCOUNT_IS_DEVICE", mainLogin: true},
		{name: "wrong email", status: "succeeded", code: "WORKER_HOST_ACCOUNT_MISMATCH"},
		{name: "wrong email on sign in again", status: "succeeded", code: "WORKER_HOST_ACCOUNT_MISMATCH", existing: true},
		{name: "other workspace on sign in again", status: "succeeded", code: "WORKER_HOST_ACCOUNT_MISMATCH", existing: true},
		{name: "wrong email, lost verify response", status: "succeeded", code: "WORKER_HOST_ACCOUNT_MISMATCH"},
		{name: "cancel", status: "cancelled"},
		{name: "expired", status: "timed_out", code: "WORKER_HOST_ACCOUNT_CODE_EXPIRED"},
		{name: "unreachable", status: "unreachable", code: "WORKER_HOST_UNREACHABLE"},
		{name: "old method", status: "unsupported", code: "WORKER_HOST_NEEDS_UPDATE"},
		{name: "missing route", status: "unsupported", code: "WORKER_HOST_NEEDS_UPDATE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			svc, host, _, address, _ := newTestService(t, "")
			home := t.TempDir()
			svc.localAccounts = func(context.Context) ([]domain.AgentAccount, error) {
				return []domain.AgentAccount{{ID: "local-id", Home: home, Name: "Work", Email: expected, Provider: domain.AgentAccountProviderCodex}}, nil
			}
			_, err := svc.Pair(ctx, PairInput{Name: "vm", URL: address, Password: testPassword})
			if err != nil {
				t.Fatal(err)
			}
			host.set(func(h *fakeHost) {
				h.savedAccounts.rows = []remoteCodexAccount{{Provider: domain.AgentAccountProviderClaude}}
				h.savedAccounts.actualEmail = "PERSON@example.test"
				if tc.existing {
					h.savedAccounts.rows = append(h.savedAccounts.rows, remoteCodexAccount{Provider: domain.AgentAccountProviderCodex,
						CodexAccountView: CodexAccountView{ID: "remote-id", Name: "Existing", Email: "PERSON@example.test"}})
				}
				if strings.Contains(tc.name, "other workspace") {
					h.savedAccounts.otherWorkspace = true
				} else if tc.code == "WORKER_HOST_ACCOUNT_MISMATCH" {
					h.savedAccounts.actualEmail = "wrong@example.test"
					h.savedAccounts.dropVerify = strings.Contains(tc.name, "lost verify response")
				}
				if tc.mainLogin {
					h.savedAccounts.rows = append(h.savedAccounts.rows, remoteCodexAccount{Provider: domain.AgentAccountProviderCodex,
						CodexAccountView: CodexAccountView{ID: "device-codex", Device: true, Email: expected}})
				} else if tc.status == "unsupported" {
					h.savedAccounts.startRefusal = "AGENT_ACCOUNT_METHOD_INVALID"
					if tc.name == "missing route" {
						h.savedAccounts.startRefusal = "ROUTE_NOT_FOUND"
					}
				}
			})
			op, err := svc.StartAccountAdd(ctx, "vm", "Work")
			if err != nil || op.Status != "running" || op.LoginURL != "" || op.DeviceCode != "" {
				t.Fatalf("start must return before it has a code: %+v %v", op, err)
			}
			t.Cleanup(func() {
				ctx, stop := context.WithTimeout(context.Background(), time.Second)
				defer stop()
				_, _ = svc.AccountAdd(ctx, "vm", op.ID, true)
			})
			read := func() (AccountAddView, error) { return svc.AccountAdd(ctx, "vm", op.ID, false) }
			deadline, stop := context.WithTimeout(ctx, 5*time.Second)
			defer stop()
			if tc.status != "unsupported" {
				for view, err := read(); view.DeviceCode == ""; view, err = read() {
					if err != nil || waitAccountPoll(deadline) != nil {
						t.Fatalf("wait for server code: %+v %v", view, err)
					}
				}
				view, err := read()
				if err != nil || view.DeviceCode != "ABCD-1234" || view.LoginURL != "https://auth.openai.com/codex/device" {
					t.Fatalf("invalid relayed login: %+v %v", view, err)
				}
			}
			var result AccountAddView
			if tc.status == "cancelled" {
				result, err = svc.AccountAdd(ctx, "vm", op.ID, true)
			} else {
				host.set(func(h *fakeHost) {
					if tc.status == "unreachable" {
						h.savedAccounts.pollUnreachable = true
					} else {
						h.signInStatus = tc.status
					}
				})
				result, err = read()
				for err == nil && result.Status == "running" {
					if waitAccountPoll(deadline) != nil {
						t.Fatal("account add did not finish")
					}
					result, err = read()
				}
			}
			if apiCode(err) != tc.code || (tc.code == "" && err != nil) || result.DeviceCode != "" {
				t.Fatalf("final result: %+v %v, want code %s", result, err, tc.code)
			}
			accounts, listErr := svc.CodexAccounts(ctx, "vm", false)
			if listErr != nil {
				t.Fatal(listErr)
			}
			switch {
			case tc.status == "succeeded" && tc.code == "":
				id, name := "saved-op", "Work"
				if tc.existing {
					id, name = "remote-id", "Existing"
				}
				count := 1
				if tc.mainLogin {
					count++
				}
				if result.Status != "succeeded" || result.SignedInAgain != tc.existing || result.Account == nil || result.Account.ID != id || len(accounts) != count ||
					accounts[0].ID != id || accounts[0].Name != name || !accounts[0].SignedIn {
					t.Fatalf("wanted one signed-in account %s: %+v %+v", id, result, accounts)
				}
				if tc.mainLogin && (accounts[1].ID != "device-codex" || accounts[1].SignedIn) {
					t.Fatalf("signing in again must not touch the main login: %+v", accounts[1])
				}
				if !tc.existing && (!accounts[0].Default || accounts[0].Limits == nil || len(accounts[0].Limits.Windows) != 1) {
					t.Fatalf("missing account usage or default: %+v", accounts[0])
				}
			case tc.code == "WORKER_HOST_ACCOUNT_MISMATCH":
				kept := 0
				if tc.existing {
					kept = 1
				}
				second := "wrong@example.test"
				if strings.Contains(tc.name, "other workspace") {
					second = "different ChatGPT workspace"
				}
				if len(accounts) != kept || (tc.existing && (accounts[0].ID != "remote-id" || accounts[0].SignedIn)) || !strings.Contains(apiMessage(err), expected) || !strings.Contains(apiMessage(err), second) {
					t.Fatalf("mismatch must keep existing accounts, remove a new mismatch, and name both emails: %+v %v", accounts, err)
				}
			case tc.code == "WORKER_HOST_ACCOUNT_IS_DEVICE":
				if len(accounts) != 1 || accounts[0].ID != "device-codex" || accounts[0].SignedIn {
					t.Fatalf("account add must not sign in the main login: %+v", accounts)
				}
			case tc.status != "unsupported":
				host.mu.Lock()
				cancelled := host.savedAccounts.cancelled
				host.mu.Unlock()
				if !cancelled || len(accounts) != 0 || (tc.status == "cancelled" && result.Status != "cancelled") {
					t.Fatalf("wanted cancelled server login, got %+v, accounts=%+v, cancelled=%v", result, accounts, cancelled)
				}
			}
		})
	}
}

func TestWorkerHostManagesItsServersCodexAccounts(t *testing.T) {
	ctx := t.Context()
	svc, host, _, address, _ := newTestService(t, "")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: address, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	host.set(func(h *fakeHost) {
		h.savedAccounts.rows = []remoteCodexAccount{
			{Provider: domain.AgentAccountProviderCodex, CodexAccountView: CodexAccountView{ID: "device-codex", Email: "main@example.test", Device: true, Default: true}},
			{Provider: domain.AgentAccountProviderCodex, CodexAccountView: CodexAccountView{ID: "work-id", Name: "Work", Email: "person@example.test", OrgName: "Work", SignedIn: true}},
			{Provider: domain.AgentAccountProviderCodex, CodexAccountView: CodexAccountView{ID: "research-id", Name: "Research", Email: "PERSON@example.test", OrgName: "Research", SignedIn: true}},
			{Provider: domain.AgentAccountProviderCodex, CodexAccountView: CodexAccountView{ID: "api-id", Name: "Metered key", Kind: domain.AgentAccountKindAPIKey, LoggedIn: true}},
			{Provider: domain.AgentAccountProviderClaude, CodexAccountView: CodexAccountView{ID: "claude-id", Name: "Claude"}},
		}
	})
	if err := svc.SetDefaultCodexAccount(ctx, "vm", "work"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetDefaultCodexAccount(ctx, "vm", "person@example.test"); apiCode(err) != "WORKER_HOST_ACCOUNT_AMBIGUOUS" {
		t.Fatalf("default by shared email: %v", err)
	}
	rows, err := svc.CodexAccounts(ctx, "vm", false)
	if err != nil || len(rows) != 4 || rows[0].Default || !rows[1].Default || rows[2].Default ||
		rows[3].Kind != domain.AgentAccountKindAPIKey || !rows[3].LoggedIn || rows[3].SignedIn {
		t.Fatalf("server accounts after default: %+v, %v", rows, err)
	}
	for _, tc := range []struct{ selector, code string }{
		{"claude-id", "WORKER_HOST_ACCOUNT_NOT_FOUND"},
		{"device-codex", "WORKER_HOST_ACCOUNT_IS_DEVICE"},
		{"main@example.test", "WORKER_HOST_ACCOUNT_ID_REQUIRED"},
		{"Metered key", "WORKER_HOST_ACCOUNT_ID_REQUIRED"},
		{"PERSON@example.test", "WORKER_HOST_ACCOUNT_AMBIGUOUS"},
	} {
		if err := svc.RemoveCodexAccount(ctx, "vm", tc.selector); apiCode(err) != tc.code {
			t.Fatalf("remove %s: %v; want %s", tc.selector, err, tc.code)
		}
	}
	if err := svc.SetDefaultCodexAccount(ctx, "vm", "api-id"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveCodexAccount(ctx, "vm", "work-id"); err != nil {
		t.Fatal(err)
	}
	rows, err = svc.CodexAccounts(ctx, "vm", false)
	if err != nil || len(rows) != 3 || rows[0].ID != "device-codex" || rows[1].ID != "research-id" ||
		rows[2].ID != "api-id" || !rows[2].Default {
		t.Fatalf("server accounts after removal: %+v, %v", rows, err)
	}
}
