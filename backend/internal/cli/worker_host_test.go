package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkerHostCLICallsDaemonRoutes(t *testing.T) {
	cfg := setConfigEnv(t)
	type call struct {
		route string
		body  map[string]any
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		// Only worker-host routes count: every command also pings CLI telemetry.
		if strings.HasPrefix(r.URL.Path, "/api/v1/worker-hosts") {
			calls = append(calls, call{route: r.Method + " " + r.URL.Path, body: body})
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
		case "GET /api/v1/worker-hosts/vm", "POST /api/v1/worker-hosts/vm/check", "PATCH /api/v1/worker-hosts/vm":
			_, _ = io.WriteString(w, `{"host":{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote","state":"needs_sign_in","stateReason":"Sign in to GitHub on the server","liveWorkers":2,"workerLimit":3,"retentionDays":30,"idleNoticeMinutes":120}}`)
		case "DELETE /api/v1/worker-hosts/vm":
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/v1/worker-hosts/vm/sessions":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"session":{"host":"vm","id":"app-1","projectId":"app"}}`)
		case "GET /api/v1/worker-hosts/vm/sessions":
			_, _ = io.WriteString(w, `{"sessions":[{"host":"vm","id":"app-1","projectId":"app","displayName":"task","status":"working","branch":"ao/app-1/root"}]}`)
		case "POST /api/v1/worker-hosts/vm/sessions/app-1/send",
			"POST /api/v1/worker-hosts/vm/sessions/app-1/kill",
			"POST /api/v1/worker-hosts/vm/sessions/app-1/restore":
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "POST /api/v1/worker-hosts/vm/sessions/missing/kill":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"not_found","code":"WORKER_HOST_SESSION_NOT_FOUND","message":"This computer did not start that session on the host"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	t.Setenv("AO_SESSION_ID", "")
	deps := Deps{ProcessAlive: func(int) bool { return true }}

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
		{"check", nil, []string{"worker-host", "check", "vm"}, "POST /api/v1/worker-hosts/vm/check", nil, "Live workers:  2 of 3"},
		{"set", nil, []string{"worker-host", "set", "vm", "--worker-limit", "5", "--idle-notice", "90m"},
			"PATCH /api/v1/worker-hosts/vm", map[string]any{"workerLimit": float64(5), "idleNoticeMinutes": float64(90)}, "Idle notice:"},
		{"rm", nil, []string{"worker-host", "rm", "vm"}, "DELETE /api/v1/worker-hosts/vm", nil, "Removed worker host vm"},
		{"spawn", nil, []string{"worker-host", "spawn", "vm", "--project", "app", "--name", "task", "--prompt", "do it", "--harness", "claude-code"},
			"POST /api/v1/worker-hosts/vm/sessions", map[string]any{"projectId": "app", "displayName": "task", "prompt": "do it", "harness": "claude-code"}, "Spawned app-1 on vm"},
		{"sessions", nil, []string{"worker-host", "sessions", "vm"}, "GET /api/v1/worker-hosts/vm/sessions", nil, "ao/app-1/root"},
		{"send", nil, []string{"worker-host", "send", "vm", "app-1", "--message", "hello"},
			"POST /api/v1/worker-hosts/vm/sessions/app-1/send", map[string]any{"message": "hello"}, "Sent to app-1 on vm"},
		{"kill", nil, []string{"worker-host", "kill", "vm", "app-1"}, "POST /api/v1/worker-hosts/vm/sessions/app-1/kill", nil, "Terminated app-1 on vm"},
		{"restore", nil, []string{"worker-host", "restore", "vm", "app-1"}, "POST /api/v1/worker-hosts/vm/sessions/app-1/restore", nil, "Restored app-1 on vm"},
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

	t.Run("daemon error keeps its message and exits 1", func(t *testing.T) {
		_, _, err := executeCLI(t, deps, "worker-host", "kill", "vm", "missing")
		if err == nil || !strings.Contains(err.Error(), "did not start that session") || ExitCode(err) != 1 {
			t.Fatalf("err = %v, exit = %d", err, ExitCode(err))
		}
	})

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"add without url", []string{"worker-host", "add", "vm"}},
		{"add without password", []string{"worker-host", "add", "vm", "--url", "http://10.0.0.5:3011"}},
		{"spawn without name", []string{"worker-host", "spawn", "vm", "--project", "app"}},
		{"send without message", []string{"worker-host", "send", "vm", "app-1"}},
		{"kill without session", []string{"worker-host", "kill", "vm"}},
		{"set without a setting", []string{"worker-host", "set", "vm"}},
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
		case "POST /api/v1/worker-hosts/vm/sessions":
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
