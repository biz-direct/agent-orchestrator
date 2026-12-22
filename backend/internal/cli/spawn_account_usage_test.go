package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// spawnAccountDaemon answers a spawn as the daemon does; reply is the spawn's
// status and body, and the request body is kept in got.
func spawnAccountDaemon(t *testing.T, status int, reply string, got *map[string]any) {
	t.Helper()
	cfg := setConfigEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/demo":
			_, _ = io.WriteString(w, `{"status":"ok","project":{"id":"demo","name":"Demo","path":"/repo/demo","config":{"worker":{"agent":"codex"}}}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/readiness/ensure":
			_, _ = io.WriteString(w, authorizedAgentsJSON("codex"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions":
			_ = json.NewDecoder(r.Body).Decode(got)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, reply)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
}

// --account goes with --worker-host now: it names a server account, and the
// spawn says which account the worker started on.
func TestSpawnOnANamedServerAccount(t *testing.T) {
	var got map[string]any
	spawnAccountDaemon(t, http.StatusCreated, `{"session":{"id":"vm-1","status":"working"},"promptBytes":0,"systemPromptBytes":0,`+
		`"account":{"accountId":"acct-2","accountName":"Spare","server":"vm","source":"requested","window":"Weekly","remainingPercent":54,"liveWorkers":0}}`, &got)
	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }},
		"spawn", "--project", "demo", "--agent", "codex", "--name", "w", "--worker-host", "vm", "--account", "Spare", "--allow-exhausted-account")
	if err != nil {
		t.Fatalf("spawn: %v stderr=%s", err, errOut)
	}
	if got["accountId"] != "Spare" || got["workerHost"] != "vm" || got["allowExhaustedAccount"] != true {
		t.Fatalf("request = %v", got)
	}
	if want := "account: Spare (acct-2) on vm, as requested; 54% left in its Weekly"; !strings.Contains(out, want) {
		t.Fatalf("output lacks %q:\n%s", want, out)
	}
}

// A start on a used-up account is refused with the daemon's message, which
// names the account, its reset and what to do, so an agent can act on it.
func TestSpawnRefusedForAnAccountWithNoUsage(t *testing.T) {
	var got map[string]any
	msg := "Account Work has no usage left in its weekly window (resets 2026-12-22T15:40:00Z). Start on another account with --account spare (Spare, 54% left), or start anyway with --allow-exhausted-account."
	spawnAccountDaemon(t, http.StatusConflict, `{"error":"conflict","code":"AGENT_ACCOUNT_USAGE_EXHAUSTED","message":"`+msg+`"}`, &got)
	_, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }},
		"spawn", "--project", "demo", "--agent", "codex", "--name", "w")
	if err == nil || !strings.Contains(err.Error(), msg) {
		t.Fatalf("err = %v, want the daemon's message", err)
	}
	if _, sent := got["allowExhaustedAccount"]; sent {
		t.Fatalf("the override was sent without the flag: %v", got)
	}
}
