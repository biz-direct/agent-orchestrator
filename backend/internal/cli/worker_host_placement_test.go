package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSpawnPlacementFlagsAndOutput(t *testing.T) {
	cfg := setConfigEnv(t)
	var bodies []spawnRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/demo":
			_, _ = io.WriteString(w, `{"status":"ok","project":{"id":"demo","name":"Demo","path":"/repo/demo","repo":"https://github.com/aoagents/agent-orchestrator","defaultBranch":"main"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/readiness/ensure":
			_, _ = io.WriteString(w, authorizedAgentsJSON("codex"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions":
			var b spawnRequest
			_ = json.NewDecoder(r.Body).Decode(&b)
			bodies = append(bodies, b)
			switch b.WorkerHost {
			case "vm":
				_, _ = io.WriteString(w, `{"session":{"id":"vm-demo-1","status":"working"},"placement":{"runsOn":"vm","workerHost":"vm","reason":"override"}}`)
			case "local":
				_, _ = io.WriteString(w, `{"session":{"id":"demo-2","status":"working"},"placement":{"runsOn":"local","reason":"override"}}`)
			default:
				_, _ = io.WriteString(w, `{"session":{"id":"demo-3","status":"working"},"placement":{"runsOn":"local","reason":"no_hosts"}}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	deps := Deps{ProcessAlive: func(int) bool { return true }}
	base := []string{"spawn", "--project", "demo", "--agent", "codex", "--name", "worker"}

	out, _, err := executeCLI(t, deps, append(base, "--worker-host", "vm")...)
	if err != nil || !strings.Contains(out, "placed on server vm (chosen for this session)") {
		t.Fatalf("server override: err=%v out=%s", err, out)
	}
	out, _, err = executeCLI(t, deps, append(base, "--local")...)
	if err != nil || !strings.Contains(out, "placed on this Mac (chosen for this session)") {
		t.Fatalf("local override: err=%v out=%s", err, out)
	}
	out, _, err = executeCLI(t, deps, base...)
	if err != nil || strings.Contains(out, "placed") {
		t.Fatalf("no server registered must print what it did before: err=%v out=%s", err, out)
	}
	if len(bodies) != 3 || bodies[0].WorkerHost != "vm" || bodies[1].WorkerHost != "local" || bodies[2].WorkerHost != "" {
		t.Fatalf("requests: %+v", bodies)
	}

	for _, args := range [][]string{
		append(append([]string{}, base...), "--local", "--worker-host", "vm"),
		append(append([]string{}, base...), "--claim-pr", "12", "--worker-host", "vm"),
	} {
		if _, _, err := executeCLI(t, deps, args...); err == nil || ExitCode(err) != 2 {
			t.Fatalf("%v: want usage error, got %v", args, err)
		}
	}
	if len(bodies) != 3 {
		t.Fatal("refused combinations must not reach the daemon")
	}
}

func TestWorkerHostPlacementCommands(t *testing.T) {
	cfg := setConfigEnv(t)
	var puts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			puts = append(puts, r.URL.Path+" "+string(body))
		}
		_, _ = io.WriteString(w, `{"default":"vm","projects":[{"projectId":"demo","runsOn":"local"}]}`)
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	deps := Deps{ProcessAlive: func(int) bool { return true }}

	out, _, err := executeCLI(t, deps, "worker-host", "placement")
	if err != nil || !strings.Contains(out, "(default)") || !strings.Contains(out, "server vm") || !strings.Contains(out, "this Mac") {
		t.Fatalf("show: err=%v out=%s", err, out)
	}
	if _, _, err := executeCLI(t, deps, "worker-host", "placement", "set", "vm"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := executeCLI(t, deps, "worker-host", "placement", "set", "default", "--project", "demo"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := executeCLI(t, deps, "worker-host", "placement", "set", "default"); err == nil || ExitCode(err) != 2 {
		t.Fatalf("global default: want usage error, got %v", err)
	}
	want := []string{
		`/api/v1/worker-placement/default {"runsOn":"vm"}`,
		`/api/v1/worker-placement/projects/demo {"runsOn":"default"}`,
	}
	if len(puts) != len(want) {
		t.Fatalf("puts %v", puts)
	}
	for i := range want {
		if strings.TrimSpace(puts[i]) != want[i] {
			t.Fatalf("put %d = %q, want %q", i, puts[i], want[i])
		}
	}
}

func TestSpawnSkipsTheLocalAgentCheckWhenPlacedOnAServer(t *testing.T) {
	cfg := setConfigEnv(t)
	placedOn := "vm"
	spawns := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/demo":
			_, _ = io.WriteString(w, `{"status":"ok","project":{"id":"demo","name":"Demo","path":"/repo/demo","repo":"https://github.com/aoagents/agent-orchestrator","defaultBranch":"main"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/worker-placement/resolve":
			if placedOn == "" {
				_, _ = io.WriteString(w, `{"runsOn":"local","reason":"global"}`)
				return
			}
			_, _ = io.WriteString(w, `{"runsOn":"vm","workerHost":"vm","reason":"global"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/readiness/ensure":
			_, _ = io.WriteString(w, readinessAgentsJSON("codex", "not_installed", "unknown"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions":
			spawns++
			_, _ = io.WriteString(w, `{"session":{"id":"vm-demo-1","status":"working"},"placement":{"runsOn":"vm","workerHost":"vm","reason":"global"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	deps := Deps{ProcessAlive: func(int) bool { return true }}
	args := []string{"spawn", "--project", "demo", "--agent", "codex", "--name", "worker"}

	if out, _, err := executeCLI(t, deps, args...); err != nil || spawns != 1 || !strings.Contains(out, "placed on server vm") {
		t.Fatalf("a worker placed on a server must not need the agent here: err=%v out=%s", err, out)
	}
	if out, _, err := executeCLI(t, deps, append(args, "--no-pipeline")...); err != nil || spawns != 2 || !strings.Contains(out, "placed on server vm") {
		t.Fatalf("an explicit ordinary worker placed on a server must not need the agent here: err=%v out=%s", err, out)
	}
	placedOn = ""
	if _, _, err := executeCLI(t, deps, args...); err == nil || !strings.Contains(err.Error(), "needs install") || spawns != 2 {
		t.Fatalf("a local worker still needs the agent here: %v", err)
	}
}
