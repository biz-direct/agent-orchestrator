package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkerHostCLICallsDaemonRoutes(t *testing.T) {
	cfg := setConfigEnv(t)
	type call struct {
		route string
		body  map[string]any
	}
	var calls []call
	signInPolls := 0
	accountPolls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		// Only worker-host routes count: every command also pings CLI telemetry.
		if strings.HasPrefix(r.URL.Path, "/api/v1/worker-hosts") || r.URL.Path == "/api/v1/sessions" {
			route := r.Method + " " + r.URL.Path
			if r.URL.RawQuery != "" {
				route += "?" + r.URL.RawQuery
			}
			calls = append(calls, call{route: route, body: body})
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/projects/app":
			_, _ = io.WriteString(w, `{"status":"ok","project":{"id":"app","name":"app","kind":"single_repo","path":"/tmp/app"}}`)
		case "POST /api/v1/worker-hosts":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"host":{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote","state":"needs_sign_in","stateReason":"Sign in to GitHub on the server","liveWorkers":2,"workerLimit":3,"retentionDays":30,"idleNoticeMinutes":120}}`)
		case "GET /api/v1/worker-hosts":
			_, _ = io.WriteString(w, `{"hosts":[{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote","state":"needs_sign_in","stateReason":"Sign in to GitHub on the server","liveWorkers":2,"workerLimit":3,"retentionDays":30,"idleNoticeMinutes":120}]}`)
		case "POST /api/v1/worker-hosts/refresh":
			_, _ = io.WriteString(w, `{"hosts":[{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote","state":"needs_sign_in","stateReason":"Sign in to GitHub on the server: run `+"`gh auth login`"+` there","liveWorkers":2,"workerLimit":3,"retentionDays":30,"idleNoticeMinutes":120,"signIns":[{"id":"github","label":"GitHub","state":"signed_out","fix":"gh auth login"},{"id":"claude-code","label":"Claude Code","state":"signed_in","fix":"claude auth login"}]}]}`)
		case "POST /api/v1/worker-hosts/vm/refresh":
			_, _ = io.WriteString(w, `{"host":{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote","state":"needs_sign_in","stateReason":"Sign in to Codex on the server","liveWorkers":2,"workerLimit":3,"retentionDays":30,"idleNoticeMinutes":120,"signIns":[{"id":"github","label":"GitHub","state":"signed_in","fix":"gh auth login"},{"id":"codex","label":"Codex","state":"signed_out","fix":"codex login --device-auth"},{"id":"aider","label":"Aider","state":"unknown"}]}}`)
		case "GET /api/v1/worker-hosts/vm", "PATCH /api/v1/worker-hosts/vm":
			_, _ = io.WriteString(w, `{"host":{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote","state":"needs_sign_in","stateReason":"Sign in to GitHub on the server","liveWorkers":2,"workerLimit":3,"retentionDays":30,"idleNoticeMinutes":120}}`)
		case "DELETE /api/v1/worker-hosts/vm":
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/v1/worker-hosts/vm/agents/codex/sign-in":
			w.WriteHeader(http.StatusAccepted)
			signInPolls = 0
			_, _ = io.WriteString(w, `{"id":"op-1","host":"vm","agentId":"codex","status":"running","expiresAt":"2026-12-21T18:00:00Z"}`)
		case "GET /api/v1/worker-hosts/vm/agents/codex/sign-in/op-1":
			signInPolls++
			if signInPolls == 1 {
				_, _ = io.WriteString(w, `{"id":"op-1","host":"vm","agentId":"codex","status":"running","loginUrl":"https://auth.openai.com/codex/device","deviceCode":"ABCD-1234","expiresAt":"2026-12-21T18:00:00Z"}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"op-1","host":"vm","agentId":"codex","status":"succeeded","expiresAt":"2026-12-21T18:00:00Z","server":{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote","state":"connected","liveWorkers":0,"workerLimit":3,"retentionDays":30,"idleNoticeMinutes":120}}`)
		case "GET /api/v1/worker-hosts/vm/accounts":
			_, _ = io.WriteString(w, `{"accounts":[{"id":"saved","name":"Work","email":"person@example.test","signedIn":true,"default":true,"limits":{"windows":[{"label":"Weekly","usedPercent":25}]}}]}`)
		case "POST /api/v1/worker-hosts/vm/accounts/Work Account/default", "DELETE /api/v1/worker-hosts/vm/accounts/saved":
			if len(raw) != 0 {
				t.Error("account actions should not send a body")
			}
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/v1/worker-hosts/vm/accounts/add":
			if len(body) != 1 || body["account"] != "Work" {
				t.Error("account add should send only the local account selector")
			}
			w.WriteHeader(http.StatusAccepted)
			accountPolls = 0
			_, _ = io.WriteString(w, `{"id":"add-1","status":"running"}`)
		case "GET /api/v1/worker-hosts/vm/accounts/add/add-1":
			accountPolls++
			if accountPolls == 1 {
				_, _ = io.WriteString(w, `{"id":"add-1","status":"running","loginUrl":"https://auth.openai.com/codex/device","deviceCode":"ABCD-1234"}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"add-1","status":"succeeded","account":{"id":"saved","name":"Work","email":"person@example.test","signedIn":true}}`)
		case "POST /api/v1/sessions":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"session":{"id":"vm-app-1","projectId":"app","displayName":"task","status":"working","workerHost":{"name":"vm","state":"connected"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	t.Setenv("AO_SESSION_ID", "")
	deps := Deps{ProcessAlive: func(int) bool { return true }}
	oldPoll := workerHostSignInPoll
	workerHostSignInPoll = time.Millisecond
	t.Cleanup(func() { workerHostSignInPoll = oldPoll })

	for _, tc := range []struct {
		name  string
		env   map[string]string
		args  []string
		route string
		body  map[string]any
		want  string
	}{
		{"add", map[string]string{workerHostPasswordEnv: "pairpass"}, []string{"worker-host", "add", "vm", "--url", "10.0.0.5:3011", "--worker-limit", "2"},
			"POST /api/v1/worker-hosts", map[string]any{"name": "vm", "url": "10.0.0.5:3011", "password": "pairpass", "workerLimit": float64(2)}, "needs sign-in"},
		{"ls", nil, []string{"worker-host", "ls"}, "GET /api/v1/worker-hosts", nil, "needs sign-in  2/3"},
		{"show", nil, []string{"worker-host", "show", "vm"}, "GET /api/v1/worker-hosts/vm", nil, "Sign in to GitHub on the server"},
		{"refresh", nil, []string{"worker-host", "refresh", "vm"}, "POST /api/v1/worker-hosts/vm/refresh", nil, "Codex:         signed out; sign in from here with `ao worker-host sign-in vm --agent codex`, or run on the server: codex login --device-auth"},
		{"refresh lists unchecked sign-ins", nil, []string{"worker-host", "refresh", "vm"}, "POST /api/v1/worker-hosts/vm/refresh", nil, "Aider:         could not be checked"},
		{"check is refresh", nil, []string{"worker-host", "check", "vm"}, "POST /api/v1/worker-hosts/vm/refresh", nil, "Live workers:  2 of 3"},
		{"refresh all", nil, []string{"worker-host", "refresh"}, "POST /api/v1/worker-hosts/refresh", nil, "GitHub on vm: signed out; run on the server: gh auth login"},
		{"set", nil, []string{"worker-host", "set", "vm", "--worker-limit", "5", "--idle-notice", "90m"},
			"PATCH /api/v1/worker-hosts/vm", map[string]any{"workerLimit": float64(5), "idleNoticeMinutes": float64(90)}, "Idle notice:"},
		{"sign-in", nil, []string{"worker-host", "sign-in", "vm", "--agent", "codex"},
			"GET /api/v1/worker-hosts/vm/agents/codex/sign-in/op-1", nil, "Server vm is signed in to Codex."},
		{"sign-in prints the code", nil, []string{"worker-host", "sign-in", "vm"},
			"GET /api/v1/worker-hosts/vm/agents/codex/sign-in/op-1", nil, "Open https://auth.openai.com/codex/device in a browser here and enter the code ABCD-1234"},
		{"account ls", nil, []string{"worker-host", "account", "ls", "vm"}, "GET /api/v1/worker-hosts/vm/accounts", nil, "Weekly: 75%"},
		{"account add", nil, []string{"worker-host", "account", "add", "vm", "--account", "Work"},
			"GET /api/v1/worker-hosts/vm/accounts/add/add-1", nil, "person@example.test"},
		{"account default", nil, []string{"worker-host", "account", "default", "vm", "Work Account"},
			"POST /api/v1/worker-hosts/vm/accounts/Work Account/default", nil, "Set Work Account as the default"},
		{"account rm --yes", nil, []string{"worker-host", "account", "rm", "vm", "saved", "--yes"},
			"DELETE /api/v1/worker-hosts/vm/accounts/saved", nil, "Removed Codex account saved"},
		{"rm", nil, []string{"worker-host", "rm", "vm"}, "DELETE /api/v1/worker-hosts/vm", nil, "Removed worker host vm"},
		{"remove --forget", nil, []string{"worker-host", "remove", "vm", "--forget"}, "DELETE /api/v1/worker-hosts/vm?forget=true", nil, "Forgot worker host vm"},
		{"spawn", nil, []string{"worker-host", "spawn", "vm", "--project", "app", "--name", "task", "--prompt", "do it", "--agent", "claude-code"},
			"POST /api/v1/sessions", map[string]any{"projectId": "app", "displayName": "task", "prompt": "do it", "harness": "claude-code", "workerHost": "vm"}, `spawned session vm-app-1 "task" (working) on vm`},
		{"spawn through ao spawn", nil, []string{"spawn", "--worker-host", "vm", "--project", "app", "--name", "task", "--agent", "claude-code"},
			"POST /api/v1/sessions", map[string]any{"workerHost": "vm"}, "on vm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls = nil
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			out, _, err := executeCLI(t, deps, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("output %q is missing %q", out, tc.want)
			}
			if tc.name == "account add" && strings.Count(out, "enter the code ABCD-1234") != 1 {
				t.Fatalf("should print the code once: %q", out)
			}
			last := calls[len(calls)-1]
			if last.route != tc.route {
				t.Fatalf("route = %s, want %s (all calls: %+v)", last.route, tc.route, calls)
			}
			for key, want := range tc.body {
				if last.body[key] != want {
					t.Fatalf("body[%s] = %q, want %q", key, last.body[key], want)
				}
			}
		})
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"add without url", []string{"worker-host", "add", "vm"}},
		{"account add without account", []string{"worker-host", "account", "add", "vm"}},
		{"account ls without server", []string{"worker-host", "account", "ls"}},
		{"account default without account", []string{"worker-host", "account", "default", "vm"}},
		{"account rm without account", []string{"worker-host", "account", "rm", "vm"}},
		{"sign-in another agent", []string{"worker-host", "sign-in", "vm", "--agent", "claude-code"}},
		{"add without password", []string{"worker-host", "add", "vm", "--url", "http://10.0.0.5:3011"}},
		{"spawn without name", []string{"worker-host", "spawn", "vm", "--project", "app"}},
		{"spawn without server", []string{"worker-host", "spawn", "--project", "app", "--name", "task"}},
		{"spawn naming the server twice", []string{"worker-host", "spawn", "vm", "--worker-host", "other", "--project", "app", "--name", "task"}},
		{"remote spawn of an orchestrator", []string{"spawn", "--worker-host", "vm", "--kind", "orchestrator", "--project", "app", "--name", "task"}},
		{"removed send subcommand", []string{"worker-host", "send", "vm", "app-1", "--message", "hi"}},
		{"set without a setting", []string{"worker-host", "set", "vm"}},
		{"refresh with two names", []string{"worker-host", "refresh", "vm", "lab"}},
		{"set with a partial minute", []string{"worker-host", "set", "vm", "--idle-notice", "90s"}},
	} {
		t.Run(tc.name+" is a usage error", func(t *testing.T) {
			t.Setenv(workerHostPasswordEnv, "")
			calls = nil
			_, _, err := executeCLI(t, deps, tc.args...)
			if err == nil || ExitCode(err) != 2 {
				t.Fatalf("err = %v, exit = %d, want usage exit 2", err, ExitCode(err))
			}
			if len(calls) != 0 {
				t.Fatalf("usage errors must not call the daemon: %+v", calls)
			}
		})
	}
}

func TestWorkerHostCLIShowsNeedsUpdate(t *testing.T) {
	cfg := setConfigEnv(t)
	const update = "curl -fsSL https://example.test/install-worker-host.sh | bash -s -- --version 0.3.0"
	host := `{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote","state":"needs_update","stateReason":"The server runs a release from before worker-host protocol versions","liveWorkers":1,"workerLimit":3,"retentionDays":30,"idleNoticeMinutes":120,"protocolVersion":0,"updateCommand":"` + update + `"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/projects/app":
			_, _ = io.WriteString(w, `{"status":"ok","project":{"id":"app","name":"app","kind":"single_repo","path":"/tmp/app"}}`)
		case "GET /api/v1/worker-hosts":
			_, _ = io.WriteString(w, `{"hosts":[`+host+`]}`)
		case "GET /api/v1/worker-hosts/vm":
			_, _ = io.WriteString(w, `{"host":`+host+`}`)
		case "POST /api/v1/sessions":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"conflict","code":"WORKER_HOST_NEEDS_UPDATE","message":"Server vm needs an update before it can take new workers. On the server, run: `+update+`"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	deps := Deps{ProcessAlive: func(int) bool { return true }}

	for _, args := range [][]string{{"worker-host", "ls"}, {"worker-host", "show", "vm"}} {
		out, _, err := executeCLI(t, deps, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(out, "needs update") || !strings.Contains(out, update) {
			t.Fatalf("%v output %q must name the state and give the update command", args, out)
		}
	}
	_, _, err := executeCLI(t, deps, "worker-host", "spawn", "vm", "--project", "app", "--name", "task")
	if err == nil || ExitCode(err) != 1 || !strings.Contains(err.Error(), "needs an update") || !strings.Contains(err.Error(), update) {
		t.Fatalf("spawn on a host that needs an update: err = %v, exit = %d", err, ExitCode(err))
	}
}

func TestWorkerHostCLIRmShowsLiveWorkersRefusal(t *testing.T) {
	cfg := setConfigEnv(t)
	const refusal = `Server vm still has 2 live workers: vm-app-1 \"task\", vm-app-2. Removing it would leave them running with nothing on this computer tracking them. Stop each worker (ao session kill <id>) or wait for it to finish, then remove the server.`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method+" "+r.URL.Path != "DELETE /api/v1/worker-hosts/vm" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":"conflict","code":"WORKER_HOST_HAS_LIVE_WORKERS","message":"`+refusal+`","details":{"host":"vm","liveWorkers":2}}`)
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	deps := Deps{ProcessAlive: func(int) bool { return true }}

	out, _, err := executeCLI(t, deps, "worker-host", "rm", "vm")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("rm of a server with live workers: err = %v, exit = %d", err, ExitCode(err))
	}
	for _, want := range []string{`vm-app-1 "task"`, "vm-app-2", "ao session kill", "WORKER_HOST_HAS_LIVE_WORKERS"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q is missing %q", err.Error(), want)
		}
	}
	if strings.Contains(out, "Removed") {
		t.Fatalf("a refused removal must not report success: %q", out)
	}
}

func TestWorkerHostCLIProjectReset(t *testing.T) {
	cfg := setConfigEnv(t)
	refuse := true
	var routes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method+" "+r.URL.Path != "POST /api/v1/worker-hosts/vm/projects/app/reset" {
			http.NotFound(w, r)
			return
		}
		routes = append(routes, r.URL.Path)
		if refuse {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"conflict","code":"WORKER_HOST_PROJECT_HAS_LIVE_WORKERS","message":"Server vm still runs a worker of this project: vm-app-1. Stop each worker (ao session kill <id>) or wait for it to finish, then reset again."}`)
			return
		}
		_, _ = io.WriteString(w, `{"host":"vm","projectId":"app","hostProjectId":"vm-app","unregistered":true,"removedFolder":true,"endedWorkers":["vm-app-1"]}`)
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	deps := Deps{ProcessAlive: func(int) bool { return true }}

	if _, _, err := executeCLI(t, deps, "worker-host", "project", "reset", "vm"); ExitCode(err) != 2 {
		t.Fatalf("reset without --project is a usage error: %v", err)
	}
	if _, _, err := executeCLI(t, deps, "worker-host", "project", "reset", "vm", "--project", "app"); ExitCode(err) != 1 || !strings.Contains(err.Error(), "vm-app-1") {
		t.Fatalf("a refused reset: %v", err)
	}
	refuse = false
	out, _, err := executeCLI(t, deps, "worker-host", "project", "reset", "vm", "--project", "app")
	if err != nil || !strings.Contains(out, "Reset vm-app on vm (removed the project and its clone)") || !strings.Contains(out, "can no longer be restored: vm-app-1") {
		t.Fatalf("reset: %q, %v", out, err)
	}
	if len(routes) != 2 {
		t.Fatalf("routes = %q", routes)
	}
}

func TestWorkerHostAccountRemoveRequiresConfirmation(t *testing.T) {
	cfg := setConfigEnv(t)
	var deletes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/api/v1/worker-hosts/vm/accounts/saved" {
			deletes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)

	probe := workerHostAccountStdinIsTerminal
	t.Cleanup(func() { workerHostAccountStdinIsTerminal = probe })
	for _, tc := range []struct {
		name, input           string
		terminal, yes, remove bool
	}{
		{name: "confirmed at terminal", input: "yes\n", terminal: true, remove: true},
		{name: "declined at terminal", input: "no\n", terminal: true},
		{name: "piped yes is not confirmation", input: "yes\n"},
		{name: "explicit yes without terminal", yes: true, remove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deletes.Store(0)
			workerHostAccountStdinIsTerminal = probe
			if tc.terminal {
				workerHostAccountStdinIsTerminal = func(io.Reader) bool { return true }
			}
			args := []string{"worker-host", "account", "rm", "vm", "saved"}
			if tc.yes {
				args = append(args, "--yes")
			}
			deps := Deps{In: strings.NewReader(tc.input), ProcessAlive: func(int) bool { return true }}
			out, _, err := executeCLI(t, deps, args...)
			if tc.terminal {
				if !strings.Contains(out, `Remove Codex account "saved" from server "vm"? Workers using it will stop. Type yes to confirm:`) {
					t.Fatalf("missing destructive confirmation: %q", out)
				}
			} else if strings.Contains(out, "Type yes to confirm") {
				t.Fatalf("non-interactive command prompted: %q", out)
			}
			if !tc.terminal && !tc.yes {
				if ExitCode(err) != 2 || !strings.Contains(err.Error(), "requires --yes") {
					t.Fatalf("non-interactive command: %v; want --yes usage error", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.remove {
				if deletes.Load() != 1 || !strings.Contains(out, "Removed Codex account saved from server vm") {
					t.Fatalf("expected one DELETE and success: %d, %q", deletes.Load(), out)
				}
			} else if deletes.Load() != 0 {
				t.Fatalf("unconfirmed removal sent DELETE: %d", deletes.Load())
			}
		})
	}
}

func TestWorkerHostCLIUpdate(t *testing.T) {
	cfg := setConfigEnv(t)
	old := workerHostUpdatePoll
	workerHostUpdatePoll = time.Millisecond
	t.Cleanup(func() { workerHostUpdatePoll = old })
	const base = `"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote","state":"connected","liveWorkers":1,"workerLimit":3,"retentionDays":30,"idleNoticeMinutes":120`
	var outcome string
	var posted map[string]any
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/worker-hosts/vm/update":
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &posted)
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"host":{`+base+`,"version":"0.3.2","update":{"state":"updating","from":"0.3.2","to":"0.3.3","path":"bootstrap","message":"Downloading and verifying the release"}}}`)
		case "GET /api/v1/worker-hosts/vm":
			reads++
			update := `{"state":"updating","from":"0.3.2","to":"0.3.3","path":"bootstrap","message":"Waiting for the server to restart"}`
			if reads > 1 && outcome == "fail" {
				update = `{"state":"failed","from":"0.3.2","to":"0.3.3","path":"bootstrap","message":"SHA-256 mismatch","logTail":["==> Downloading","error: SHA-256 mismatch"]}`
			} else if reads > 1 {
				update = `{"state":"succeeded","from":"0.3.2","to":"0.3.3","path":"bootstrap"}`
			}
			_, _ = io.WriteString(w, `{"host":{`+base+`,"update":`+update+`}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	deps := Deps{ProcessAlive: func(int) bool { return true }}

	out, _, err := executeCLI(t, deps, "worker-host", "update", "vm", "--version", "0.3.3", "--force")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Updating server vm to 0.3.3", "Downloading and verifying the release", "Waiting for the server to restart", "Server vm now runs 0.3.3"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q is missing %q", out, want)
		}
	}
	if posted["version"] != "0.3.3" || posted["force"] != true {
		t.Errorf("posted %+v", posted)
	}

	outcome, reads, posted = "fail", 0, nil
	out, _, err = executeCLI(t, deps, "worker-host", "update", "vm")
	if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") || !strings.Contains(out, "| error: SHA-256 mismatch") {
		t.Fatalf("failed update: out %q, err %v", out, err)
	}
	if len(posted) != 0 {
		t.Errorf("an update without flags posted %+v", posted)
	}
}

func TestWorkerHostAccountAddInterruptCancelsRemoteSignIn(t *testing.T) {
	cfg := setConfigEnv(t)
	t.Setenv("AO_SESSION_ID", "")
	runCtx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	cancelled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/worker-hosts/vm/accounts/add":
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"id":"add-1","status":"running"}`)
			interrupt()
		case "DELETE /api/v1/worker-hosts/vm/accounts/add/add-1":
			w.WriteHeader(http.StatusNoContent)
			cancelled <- struct{}{}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	writeRunFileFor(t, cfg, srv)
	cmd := NewRootCommand(Deps{ProcessAlive: func(int) bool { return true }, Out: io.Discard, Err: io.Discard})
	cmd.SetArgs([]string{"worker-host", "account", "add", "vm", "--account", "Work"})
	if err := cmd.ExecuteContext(runCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("command returned %v, want context cancellation", err)
	}
	select {
	case <-cancelled:
	default:
		t.Fatal("interrupt did not cancel the pending server sign-in")
	}
}
