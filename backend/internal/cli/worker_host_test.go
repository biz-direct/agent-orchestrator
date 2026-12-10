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
		body  map[string]string
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]string{}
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
			_, _ = io.WriteString(w, `{"host":{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote"}}`)
		case "GET /api/v1/worker-hosts":
			_, _ = io.WriteString(w, `{"hosts":[{"name":"vm","url":"http://10.0.0.5:3011","hostId":"h_remote"}]}`)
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
		body  map[string]string
		want  string
	}{
		{"add", map[string]string{workerHostPasswordEnv: "pairpass"}, []string{"worker-host", "add", "vm", "--url", "http://10.0.0.5:3011"},
			"POST /api/v1/worker-hosts", map[string]string{"name": "vm", "url": "http://10.0.0.5:3011", "password": "pairpass"}, "Paired worker host vm"},
		{"ls", nil, []string{"worker-host", "ls"}, "GET /api/v1/worker-hosts", nil, "http://10.0.0.5:3011"},
		{"rm", nil, []string{"worker-host", "rm", "vm"}, "DELETE /api/v1/worker-hosts/vm", nil, "Removed worker host vm"},
		{"spawn", nil, []string{"worker-host", "spawn", "vm", "--project", "app", "--name", "task", "--prompt", "do it", "--harness", "claude-code"},
			"POST /api/v1/worker-hosts/vm/sessions", map[string]string{"projectId": "app", "displayName": "task", "prompt": "do it", "harness": "claude-code"}, "Spawned app-1 on vm"},
		{"sessions", nil, []string{"worker-host", "sessions", "vm"}, "GET /api/v1/worker-hosts/vm/sessions", nil, "ao/app-1/root"},
		{"send", nil, []string{"worker-host", "send", "vm", "app-1", "--message", "hello"},
			"POST /api/v1/worker-hosts/vm/sessions/app-1/send", map[string]string{"message": "hello"}, "Sent to app-1 on vm"},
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
