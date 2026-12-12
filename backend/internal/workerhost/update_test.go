package workerhost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// updateHost is a worker host's identity, update route and shell terminals.
type updateHost struct {
	mu sync.Mutex
	// capability is the identity's workerHostUpdate; 0 is a release from
	// before the update route.
	capability int
	version    string
	supported  bool
	state      string
	// outcome is how an accepted update ends: "succeed" or "fail".
	outcome string
	// restartPolls is how many status reads answer 503 after an update
	// starts, as the service restarts.
	restartPolls int
	// refuse makes POST /remote-host/update answer 409 with this code.
	refuse string
	// busy are the ids of sessions in the middle of a turn.
	busy    []string
	started []map[string]any
	polls   int
	target  string
	// The shell terminal the bootstrap types into.
	typed       []string
	closed      []string
	terminalOut string
}

func (h *updateHost) handler(t *testing.T) http.Handler {
	t.Helper()
	write := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	authed := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+testToken || r.Header.Get("X-AO-Expected-Host-ID") != testHostID {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/identity", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		identity := map[string]any{"hostId": testHostID, "apiVersion": 1, "workerHostProtocol": ProtocolVersion}
		if h.capability > 0 {
			identity["workerHostUpdate"] = h.capability
		}
		write(w, http.StatusOK, identity)
	})
	mux.HandleFunc("GET /api/v1/remote-host/update", authed(func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.target != "" {
			h.polls++
			switch {
			case h.polls <= h.restartPolls:
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			case h.polls == h.restartPolls+1:
				h.state = "updating"
			case h.outcome == "fail":
				h.state = "failed"
			default:
				h.version, h.state = h.target, "idle"
			}
		}
		status := map[string]any{"version": h.version, "supported": h.supported, "method": "service", "state": h.state}
		if h.state == "failed" {
			status["error"] = "SHA-256 mismatch for ao-host-linux-x64.tar.gz; nothing was installed"
			status["logTail"] = []string{"==> Downloading the worker host package", "error: SHA-256 mismatch"}
		}
		write(w, http.StatusOK, status)
	}))
	mux.HandleFunc("POST /api/v1/remote-host/update", authed(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.started = append(h.started, body)
		if h.capability == 0 {
			t.Error("the update route of a host without the capability was called: it would install upstream's release")
		}
		if h.refuse != "" {
			write(w, http.StatusConflict, map[string]any{"code": h.refuse, "message": "refused", "details": map[string]any{"sessions": []string{"vm-ao-1"}}})
			return
		}
		h.target, _ = body["version"].(string)
		h.state = "updating"
		write(w, http.StatusAccepted, map[string]any{"version": h.version, "supported": true, "state": "updating"})
	}))
	mux.HandleFunc("GET /api/v1/sessions", authed(func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		sessions := []map[string]any{{"id": "vm-idle", "activity": map[string]any{"state": "idle"}}}
		for _, id := range h.busy {
			sessions = append(sessions, map[string]any{"id": id, "activity": map[string]any{"state": "active"}})
		}
		write(w, http.StatusOK, map[string]any{"sessions": sessions})
	}))
	mux.HandleFunc("POST /api/v1/shell-terminals", authed(func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusCreated, map[string]any{"shellTerminal": map[string]any{"handleId": "shell-1"}})
	}))
	mux.HandleFunc("DELETE /api/v1/shell-terminals/{handle}", authed(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.closed = append(h.closed, r.PathValue("handle"))
		h.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /mux", authed(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
		ctx := r.Context()
		for {
			var frame muxFrame
			if err := wsjson.Read(ctx, conn, &frame); err != nil {
				return
			}
			switch frame.Type {
			case "open":
				_ = wsjson.Write(ctx, conn, muxFrame{Ch: "terminal", ID: frame.ID, Type: "data", Data: base64.StdEncoding.EncodeToString([]byte("\x1b[1mvm$\x1b[0m "))})
				_ = wsjson.Write(ctx, conn, muxFrame{Ch: "terminal", ID: frame.ID, Type: "opened"})
			case "data":
				raw, _ := base64.StdEncoding.DecodeString(frame.Data)
				h.mu.Lock()
				h.typed = append(h.typed, string(raw))
				out := h.terminalOut
				if strings.Contains(out, "RESULT:0") {
					// systemd-run started the installer, which runs on.
					h.target = versionIn(string(raw))
					h.state = "updating"
				}
				h.mu.Unlock()
				// The echo of the typed line, then the command's own output,
				// split across frames and wrapped in escapes as tmux draws it.
				for _, chunk := range []string{string(raw) + "\n", "\x1b[2K", out[:len(out)/2], out[len(out)/2:]} {
					_ = wsjson.Write(ctx, conn, muxFrame{Ch: "terminal", ID: frame.ID, Type: "data", Data: base64.StdEncoding.EncodeToString([]byte(chunk))})
				}
			}
		}
	}))
	return mux
}

// versionIn reads the release a typed bootstrap line installs: the word
// after the script path.
func versionIn(line string) string {
	_, rest, _ := strings.Cut(line, `/bin/bash "$f" `)
	args, _, _ := strings.Cut(rest, ";")
	version, _, _ := strings.Cut(args, " ")
	return version
}

func (h *updateHost) set(change func(*updateHost)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(h)
}

// updateService is a service built on version, paired with a fresh update
// host saved as "vm".
func updateService(t *testing.T, version string, host *updateHost) *Service {
	t.Helper()
	if host.state == "" {
		host.state = "idle"
	}
	if host.outcome == "" {
		host.outcome = "succeed"
	}
	server := httptest.NewServer(host.handler(t))
	t.Cleanup(server.Close)
	dataDir := t.TempDir()
	registry := &memoryRegistry{hosts: map[string]domain.WorkerHost{}}
	svc := New(Deps{Registry: registry, CredentialsPath: filepath.Join(dataDir, "creds.json"), LocalHostID: "h_local", Version: version, HTTP: server.Client()})
	svc.updatePoll = 5 * time.Millisecond
	svc.releasePublished = func(context.Context, string) (bool, error) { return true, nil }
	ctx := context.Background()
	if err := registry.InsertWorkerHost(ctx, domain.WorkerHost{Name: "vm", URL: server.URL, HostID: testHostID, AddedAt: time.Now().UTC(), Settings: domain.DefaultWorkerHostSettings()}); err != nil {
		t.Fatal(err)
	}
	if err := svc.credentials.put("vm", testToken); err != nil {
		t.Fatal(err)
	}
	return svc
}

// memoryRegistry keeps hosts in memory: the update flow touches only hosts
// and their health, and a database would slow every test down.
type memoryRegistry struct {
	mu          sync.Mutex
	hosts       map[string]domain.WorkerHost
	links       []domain.WorkerHostProject
	autoDefault bool
}

func (r *memoryRegistry) SetWorkerHostAutoUpdate(_ context.Context, name string, on *bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	host := r.hosts[name]
	host.AutoUpdate = on
	r.hosts[name] = host
	return nil
}

func (r *memoryRegistry) RecordWorkerHostUpdated(_ context.Context, name, version string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	host := r.hosts[name]
	host.LastUpdatedAt, host.LastUpdatedTo = &at, version
	r.hosts[name] = host
	return nil
}

func (r *memoryRegistry) WorkerHostAutoUpdateDefault(context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.autoDefault, nil
}

func (r *memoryRegistry) SetWorkerHostAutoUpdateDefault(_ context.Context, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.autoDefault = on
	return nil
}

func (r *memoryRegistry) ListWorkerHosts(context.Context) ([]domain.WorkerHost, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	hosts := make([]domain.WorkerHost, 0, len(r.hosts))
	for _, host := range r.hosts {
		hosts = append(hosts, host)
	}
	return hosts, nil
}

func (r *memoryRegistry) GetWorkerHost(_ context.Context, name string) (domain.WorkerHost, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	host, ok := r.hosts[name]
	return host, ok, nil
}

func (r *memoryRegistry) InsertWorkerHost(_ context.Context, host domain.WorkerHost) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hosts[host.Name] = host
	return nil
}

func (r *memoryRegistry) RecordWorkerHostHealth(_ context.Context, name string, health domain.WorkerHostHealth) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	host := r.hosts[name]
	host.Health = health
	r.hosts[name] = host
	return nil
}

func (r *memoryRegistry) DeleteWorkerHost(_ context.Context, name string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.hosts[name]
	delete(r.hosts, name)
	return ok, nil
}

func (*memoryRegistry) UpdateWorkerHostAddress(context.Context, string, string) error { return nil }
func (*memoryRegistry) UpdateWorkerHostSettings(context.Context, string, domain.WorkerHostSettings) error {
	return nil
}
func (r *memoryRegistry) ListWorkerHostProjects(context.Context) ([]domain.WorkerHostProject, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]domain.WorkerHostProject(nil), r.links...), nil
}
func (*memoryRegistry) AddWorkerHostProject(context.Context, domain.WorkerHostProject) error {
	return nil
}
func (*memoryRegistry) ListRemoteWorkers(context.Context) ([]domain.RemoteWorker, error) {
	return nil, nil
}
func (*memoryRegistry) AddRemoteWorker(context.Context, domain.RemoteWorker) error { return nil }
func (*memoryRegistry) ListRelayedWorkerHostReports(context.Context, string) ([]string, error) {
	return nil, nil
}
func (*memoryRegistry) MarkWorkerHostReportRelayed(context.Context, string, string) error { return nil }
func (*memoryRegistry) ForgetWorkerHostRelayedReports(context.Context, string, []string) error {
	return nil
}

// awaitUpdate waits for the server's update to finish and returns it.
func awaitUpdate(t *testing.T, svc *Service) UpdateView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if job := svc.updateOf("vm"); job != nil && job.State != UpdateRunning {
			return *job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the update did not finish: %+v", svc.updateOf("vm"))
	return UpdateView{}
}

func TestCompareReleases(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"0.3.2", "0.3.3", -1}, {"0.3.10", "0.3.9", 1}, {"1.0.0", "1.0.0", 0}, {"0.4.0", "0.3.99", 1},
		{"1.0.0-rc.1", "1.0.0", -1}, {"1.0.0-rc.2", "1.0.0-rc.10", -1}, {"1.0.0-alpha", "1.0.0-beta", -1}, {"1.0.0-rc.1", "1.0.0-rc.1.1", -1},
	} {
		if got := compareReleases(c.a, c.b); got != c.want {
			t.Errorf("compareReleases(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
		if got := compareReleases(c.b, c.a); got != -c.want {
			t.Errorf("compareReleases(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
		}
	}
}

func TestStartUpdateThroughTheUpdateRoute(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.2", supported: true, restartPolls: 2}
	svc := updateService(t, "v0.3.3", host)
	view, err := svc.StartUpdate(context.Background(), "vm", UpdateInput{})
	if err != nil {
		t.Fatal(err)
	}
	if view.Update == nil || view.Update.State != UpdateRunning || view.Update.Path != UpdatePathEndpoint || view.Update.From != "0.3.2" || view.Update.To != "0.3.3" {
		t.Fatalf("started update = %+v", view.Update)
	}
	job := awaitUpdate(t, svc)
	if job.State != UpdateSucceeded || job.FinishedAt == nil {
		t.Fatalf("finished update = %+v", job)
	}
	host.set(func(h *updateHost) {
		if len(h.started) != 1 || h.started[0]["version"] != "0.3.3" || h.started[0]["force"] != nil {
			t.Errorf("update request = %+v", h.started)
		}
	})
	got, err := svc.Get(context.Background(), "vm")
	if err != nil || got.Version != "0.3.3" || got.UpdateAvailable {
		t.Fatalf("view after update = %+v, %v", got, err)
	}
}

func TestStartUpdateReportsFailureWithLogTail(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.2", supported: true, outcome: "fail"}
	svc := updateService(t, "0.3.3", host)
	if _, err := svc.StartUpdate(context.Background(), "vm", UpdateInput{}); err != nil {
		t.Fatal(err)
	}
	job := awaitUpdate(t, svc)
	if job.State != UpdateFailed || !strings.Contains(job.Message, "SHA-256 mismatch") || len(job.LogTail) != 2 {
		t.Fatalf("failed update = %+v", job)
	}
}

func TestStartUpdateRefusals(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		version string
		host    *updateHost
		input   UpdateInput
		code    string
	}{
		{name: "an arbitrary URL", version: "0.3.3", host: &updateHost{capability: 1, version: "0.3.2"}, input: UpdateInput{Version: "https://evil.example/pkg.tar.gz"}, code: "WORKER_HOST_UPDATE_VERSION_INVALID"},
		{name: "a shell word", version: "0.3.3", host: &updateHost{capability: 1, version: "0.3.2"}, input: UpdateInput{Version: "0.3.3; reboot"}, code: "WORKER_HOST_UPDATE_VERSION_INVALID"},
		{name: "a development build", version: "", host: &updateHost{capability: 1, version: "0.3.2"}, code: "WORKER_HOST_UPDATE_VERSION_REQUIRED"},
		{name: "already current", version: "0.3.3", host: &updateHost{capability: 1, version: "0.3.3"}, code: "WORKER_HOST_UPDATE_NOT_NEEDED"},
		{name: "a downgrade", version: "0.3.3", host: &updateHost{capability: 1, version: "0.4.0"}, code: "WORKER_HOST_UPDATE_DOWNGRADE"},
		{name: "already updating", version: "0.3.3", host: &updateHost{capability: 1, version: "0.3.2", state: "updating"}, code: "WORKER_HOST_UPDATE_IN_PROGRESS"},
		{name: "workers would stop", version: "0.3.3", host: &updateHost{capability: 1, version: "0.3.2", refuse: "HOST_UPDATE_WOULD_STOP_SESSIONS"}, code: "WORKER_HOST_UPDATE_WOULD_STOP_WORKERS"},
		{name: "an older host not installed as a service", version: "0.3.3", host: &updateHost{version: "0.3.2", supported: false}, code: "WORKER_HOST_UPDATE_UNSUPPORTED"},
		// A release from before the update route, even forced: it would
		// re-expose the route that installs upstream's release.
		{name: "a release without the update route", version: "0.3.3", host: &updateHost{capability: 1, version: "0.3.3"}, input: UpdateInput{Version: "0.3.2", Force: true}, code: "WORKER_HOST_UPDATE_RELEASE_TOO_OLD"},
		{name: "a prerelease before the floor", version: "0.3.3", host: &updateHost{capability: 1, version: "0.3.3"}, input: UpdateInput{Version: "0.3.3-rc.1", Force: true}, code: "WORKER_HOST_UPDATE_RELEASE_TOO_OLD"},
		{name: "an older host to a release without the route", version: "0.3.3", host: &updateHost{version: "0.3.0", supported: true}, input: UpdateInput{Version: "0.3.2", Force: true}, code: "WORKER_HOST_UPDATE_RELEASE_TOO_OLD"},
		{name: "the host's own floor", version: "0.3.4", host: &updateHost{capability: 1, version: "0.3.3", refuse: "HOST_UPDATE_RELEASE_TOO_OLD"}, code: "WORKER_HOST_UPDATE_RELEASE_TOO_OLD"},
		{name: "an older macOS host", version: "0.3.3", host: &updateHost{version: "0.3.2", supported: true, terminalOut: "AO_UPDATE_RESULT:95\r\n"}, input: UpdateInput{Force: true}, code: "WORKER_HOST_UPDATE_UNSUPPORTED"},
		{name: "an older host without systemd", version: "0.3.3", host: &updateHost{version: "0.3.2", supported: true, terminalOut: "AO_UPDATE_RESULT:96\r\n"}, code: "WORKER_HOST_UPDATE_UNSUPPORTED"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc := updateService(t, c.version, c.host)
			_, err := svc.StartUpdate(ctx, "vm", c.input)
			if apiCode(err) != c.code {
				t.Fatalf("err = %v, want %s", err, c.code)
			}
			if svc.updateOf("vm") != nil {
				t.Errorf("a refused update was recorded: %+v", svc.updateOf("vm"))
			}
			if c.code == "WORKER_HOST_UPDATE_WOULD_STOP_WORKERS" && !strings.Contains(err.Error(), "force") {
				t.Errorf("the refusal does not say how to go ahead: %v", err)
			}
			if c.name == "an older macOS host" && !strings.Contains(err.Error(), "launchd") {
				t.Errorf("the refusal does not say why: %v", err)
			}
			if c.name == "a release without the update route" {
				c.host.set(func(h *updateHost) {
					if len(h.started) != 0 || len(h.typed) != 0 {
						t.Errorf("a refused release was started: %+v %q", h.started, h.typed)
					}
				})
			}
		})
	}
}

func TestStartUpdateForce(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.3", supported: true}
	svc := updateService(t, "0.3.3", host)
	if _, err := svc.StartUpdate(context.Background(), "vm", UpdateInput{Force: true}); err != nil {
		t.Fatal(err)
	}
	awaitUpdate(t, svc)
	host.set(func(h *updateHost) {
		if len(h.started) != 1 || h.started[0]["force"] != true {
			t.Errorf("update request = %+v", h.started)
		}
	})
}

func TestStartUpdateOneAtATime(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.2", supported: true, restartPolls: 1000}
	svc := updateService(t, "0.3.3", host)
	if _, err := svc.StartUpdate(context.Background(), "vm", UpdateInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartUpdate(context.Background(), "vm", UpdateInput{}); apiCode(err) != "WORKER_HOST_UPDATE_IN_PROGRESS" {
		t.Fatalf("second update err = %v", err)
	}
}

func TestStartUpdateBootstrapsAnOlderHost(t *testing.T) {
	// The marker is split by an escape, as a terminal may draw it.
	host := &updateHost{version: "0.3.2", supported: true, restartPolls: 2, terminalOut: "Running as unit: ao-self-hosted-update.service\r\n\x1b[32mAO_UPDATE_\x1b[0mRESULT:0\r\n"}
	svc := updateService(t, "0.3.3", host)
	view, err := svc.StartUpdate(context.Background(), "vm", UpdateInput{})
	if err != nil {
		t.Fatal(err)
	}
	if view.Update == nil || view.Update.Path != UpdatePathBootstrap {
		t.Fatalf("started update = %+v", view.Update)
	}
	if job := awaitUpdate(t, svc); job.State != UpdateSucceeded {
		t.Fatalf("finished update = %+v", job)
	}
	host.set(func(h *updateHost) {
		if len(h.started) != 0 {
			t.Errorf("the older host's update route was called: %+v", h.started)
		}
		if len(h.typed) != 1 || !strings.Contains(h.typed[0], "/bin/bash \"$f\" 0.3.3;") || !strings.HasSuffix(h.typed[0], "\r") {
			t.Errorf("typed = %q", h.typed)
		}
		if len(h.closed) != 1 || h.closed[0] != "shell-1" {
			t.Errorf("the shell terminal was not closed: %v", h.closed)
		}
	})
}

func TestBootstrapPassesForce(t *testing.T) {
	host := &updateHost{version: "0.3.3", supported: true, restartPolls: 2, terminalOut: "AO_UPDATE_RESULT:0\r\n"}
	svc := updateService(t, "0.3.3", host)
	if _, err := svc.StartUpdate(context.Background(), "vm", UpdateInput{Force: true}); err != nil {
		t.Fatal(err)
	}
	awaitUpdate(t, svc)
	host.set(func(h *updateHost) {
		if len(h.typed) != 1 || !strings.Contains(h.typed[0], `/bin/bash "$f" 0.3.3 --force;`) {
			t.Errorf("typed = %q", h.typed)
		}
	})
}

func TestBootstrapReportsAFailedStart(t *testing.T) {
	host := &updateHost{version: "0.3.2", supported: true, terminalOut: "Failed to connect to bus: No medium found\r\nAO_UPDATE_RESULT:1\r\n"}
	svc := updateService(t, "0.3.3", host)
	_, err := svc.StartUpdate(context.Background(), "vm", UpdateInput{})
	if apiCode(err) != "WORKER_HOST_UPDATE_FAILED" || !strings.Contains(err.Error(), "Failed to connect to bus") {
		t.Fatalf("err = %v", err)
	}
	host.set(func(h *updateHost) {
		if len(h.closed) != 1 {
			t.Errorf("the shell terminal was not closed: %v", h.closed)
		}
	})
}

func TestPlainTextJoinsAMarkerSplitByEscapes(t *testing.T) {
	if got := plainText("\x1b[32mAO_UPDATE_\x1b[0mRESULT:0\r\n"); !bootstrapResult.MatchString(got) {
		t.Fatalf("plainText = %q", got)
	}
	if bootstrapResult.MatchString(plainText(bootstrapCommand("0.3.3", false))) {
		t.Fatal("the typed line contains the marker, so its echo would pass for a result")
	}
}

// TestBootstrapCommandRuns runs the typed line under sh with stand-ins for
// systemctl and systemd-run, as a server's shell would.
func TestBootstrapCommandRuns(t *testing.T) {
	if _, err := exec.LookPath("base64"); err != nil {
		t.Skip("base64 is not installed")
	}
	home, bin := t.TempDir(), t.TempDir()
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "ao-self-hosted.service"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "systemd-run.args")
	for name, body := range map[string]string{
		"systemctl":   "#!/bin/sh\nexit 0\n",
		"systemd-run": "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + record + "\necho 'Running as unit: ao-self-hosted-update.service'\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	line := strings.TrimSuffix(strings.TrimPrefix(bootstrapCommand("0.3.3", false), " "), "\r")
	if runtime.GOOS != "linux" {
		// The command reads the real uname: anywhere but Linux it refuses.
		cmd := exec.Command("sh", "-c", line)
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		out, _ := cmd.CombinedOutput()
		if !strings.Contains(string(out), "AO_UPDATE_RESULT:95") {
			t.Fatalf("on %s the command must refuse as not Linux; output = %s", runtime.GOOS, out)
		}
		if _, err := os.Stat(filepath.Join(home, ".ao", "host", "update-bootstrap.sh")); !os.IsNotExist(err) {
			t.Errorf("the script was written on a refused host: %v", err)
		}
		return
	}
	cmd := exec.Command("sh", "-c", line)
	// A host set up with a custom data directory and port: the unit gets
	// them, a path with spaces kept whole.
	cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "XDG_RUNTIME_DIR=/run/user/1000", "AO_DATA_DIR=/srv/ao data", "AO_PORT=4123"}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "AO_UPDATE_RESULT:0") {
		t.Fatalf("output = %s, err = %v", out, err)
	}
	script, err := os.ReadFile(filepath.Join(home, ".ao", "host", "update-bootstrap.sh"))
	if err != nil || string(script) != bootstrapScript {
		t.Fatalf("written script = %q, %v", script, err)
	}
	args, _ := os.ReadFile(record)
	for _, want := range []string{"--user", "--unit=" + bootstrapUnit, "--description=Orchestrator worker host update", "--property=RuntimeMaxSec=30min",
		"--setenv=AO_DATA_DIR=/srv/ao data", "--setenv=AO_PORT=4123", "/bin/bash", filepath.Join(home, ".ao", "host", "update-bootstrap.sh"), "0.3.3"} {
		if !strings.Contains("\n"+string(args), "\n"+want+"\n") {
			t.Errorf("systemd-run args missing %q:\n%s", want, args)
		}
	}
	if strings.Contains(string(args), "AO_RUN_FILE") || strings.Contains(string(args), "--force") {
		t.Errorf("systemd-run got an unset variable or an unasked force:\n%s", args)
	}

	// Forced: the installer reinstalls.
	cmd = exec.Command("sh", "-c", strings.TrimSuffix(strings.TrimPrefix(bootstrapCommand("0.3.3", true), " "), "\r"))
	cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "AO_UPDATE_RESULT:0") {
		t.Fatalf("forced output = %s, err = %v", out, err)
	}
	if args, _ := os.ReadFile(record); !strings.HasSuffix(string(args), "\n0.3.3\n--force\n") {
		t.Errorf("forced systemd-run args:\n%s", args)
	}
	if check := exec.Command("bash", "-n", filepath.Join(home, ".ao", "host", "update-bootstrap.sh")); check.Run() != nil {
		t.Error("the bootstrap script does not parse")
	}
	if !strings.Contains(bootstrapScript, "https://raw.githubusercontent.com/biz-direct/agent-orchestrator/main/scripts/install-worker-host.sh") || !strings.Contains(bootstrapScript, `--version "$1"`) {
		t.Errorf("the bootstrap does not run this fork's verified installer:\n%s", bootstrapScript)
	}

	// systemd-run failing is reported, not taken for a start.
	if err := os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\necho 'Failed to connect to bus' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("sh", "-c", line)
	cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
	out, _ = cmd.CombinedOutput()
	if !strings.Contains(string(out), "AO_UPDATE_RESULT:1") {
		t.Fatalf("failed start output = %s", out)
	}
}

// TestBootstrapCommandRefusesOtherHosts: a macOS server (launchd) or one
// without a systemd user service gets its own result, and nothing written.
func TestBootstrapCommandRefusesOtherHosts(t *testing.T) {
	if _, err := exec.LookPath("base64"); err != nil {
		t.Skip("base64 is not installed")
	}
	line := strings.TrimSuffix(strings.TrimPrefix(bootstrapCommand("0.3.3", true), " "), "\r")
	for name, c := range map[string]struct {
		uname, want string
	}{
		"macOS":      {uname: "Darwin", want: "AO_UPDATE_RESULT:95"},
		"no systemd": {uname: "Linux", want: "AO_UPDATE_RESULT:96"},
	} {
		t.Run(name, func(t *testing.T) {
			home, bin := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "uname"), []byte("#!/bin/sh\necho "+c.uname+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "-c", line)
			// No systemd-run on PATH: only the stand-in uname and the tools.
			cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":" + toolDir(t)}
			out, _ := cmd.CombinedOutput()
			if !strings.Contains(string(out), c.want) {
				t.Fatalf("output = %s", out)
			}
			if _, err := os.Stat(filepath.Join(home, ".ao", "host", "update-bootstrap.sh")); !os.IsNotExist(err) {
				t.Errorf("the script was written on a refused host: %v", err)
			}
		})
	}
}

// toolDir links the few tools the typed command uses into a directory, so
// the test controls whether systemd-run is found.
func toolDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"sh", "id", "base64", "mkdir", "systemctl"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestUpdateAvailable(t *testing.T) {
	svc := &Service{version: "0.3.3"}
	for _, c := range []struct {
		state    domain.WorkerHostState
		protocol int
		release  string
		want     bool
	}{
		{domain.WorkerHostStateConnected, ProtocolVersion, "0.3.2", true},
		{domain.WorkerHostStateConnected, ProtocolVersion, "0.3.3", false},
		{domain.WorkerHostStateConnected, ProtocolVersion, "0.4.0", false},
		{domain.WorkerHostStateConnected, ProtocolVersion, "", false},
		{domain.WorkerHostStateUnreachable, ProtocolVersion, "0.3.2", false},
		{domain.WorkerHostStateNeedsUpdate, 0, "", true},
		{domain.WorkerHostStateNeedsUpdate, ProtocolVersion + 1, "0.5.0", false},
	} {
		if got := svc.updateAvailable(c.state, c.protocol, c.release); got != c.want {
			t.Errorf("updateAvailable(%s, %d, %q) = %v, want %v", c.state, c.protocol, c.release, got, c.want)
		}
	}
	if (&Service{}).updateAvailable(domain.WorkerHostStateConnected, ProtocolVersion, "0.3.2") {
		t.Error("a development build offered an update")
	}
}

// TestNeverCallsTheUpdateRouteOfAnOlderHost: a host without
// workerHostUpdate:1 (0.3.2 and older) serves POST /api/v1/remote-host/update
// to any paired client, but there it installs upstream's newest release over
// this fork. No path through this computer may call it: not the update in any
// outcome, forced or not, and not the health checks.
func TestNeverCallsTheUpdateRouteOfAnOlderHost(t *testing.T) {
	ctx := context.Background()
	for name, host := range map[string]*updateHost{
		"bootstrap succeeds":    {version: "0.3.2", supported: true, terminalOut: "AO_UPDATE_RESULT:0\r\n"},
		"bootstrap fails":       {version: "0.3.2", supported: true, terminalOut: "Failed to connect to bus\r\nAO_UPDATE_RESULT:1\r\n"},
		"not a service":         {version: "0.3.2", supported: false},
		"already on the target": {version: "0.3.3", supported: true, terminalOut: "AO_UPDATE_RESULT:0\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			svc := updateService(t, "0.3.3", host)
			for _, input := range []UpdateInput{{}, {Force: true}, {Version: "0.3.4", Force: true}} {
				if _, err := svc.StartUpdate(ctx, "vm", input); err == nil {
					awaitUpdate(t, svc)
				}
			}
			if _, err := svc.Check(ctx, "vm"); err != nil {
				t.Fatal(err)
			}
			svc.CheckAll(ctx)
			host.set(func(h *updateHost) {
				if len(h.started) != 0 {
					t.Fatalf("POST /api/v1/remote-host/update was sent to an older host: %+v", h.started)
				}
			})
		})
	}
}

// autoService is updateService with the server opted in to automatic updates,
// its release already read, and orchestrators that record notices.
func autoService(t *testing.T, version string, host *updateHost) (*Service, *memoryRegistry, *fakeOrchestrators) {
	t.Helper()
	svc := updateService(t, version, host)
	registry := svc.registry.(*memoryRegistry)
	orchestrators := &fakeOrchestrators{available: true}
	svc.orchestrators = orchestrators
	registry.links = []domain.WorkerHostProject{{Host: "vm", LocalProjectID: "app", RemoteProjectID: "vm-app"}, {Host: "other", LocalProjectID: "else"}}
	choice := AutoUpdateOn
	if _, err := svc.UpdateSettings(context.Background(), "vm", SettingsChange{AutoUpdate: &choice}); err != nil {
		t.Fatal(err)
	}
	svc.setRelease("vm", host.version)
	return svc, registry, orchestrators
}

func TestAutoUpdateIsOffByDefault(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.3", supported: true}
	svc := updateService(t, "0.3.4", host)
	svc.setRelease("vm", "0.3.3")
	svc.AutoUpdateAll(context.Background())
	host.set(func(h *updateHost) {
		if len(h.started) != 0 {
			t.Fatalf("a server that did not opt in was updated: %+v", h.started)
		}
	})
	got, err := svc.Get(context.Background(), "vm")
	if err != nil || got.AutoUpdate != AutoUpdateDefault || got.AutoUpdateStatus != nil {
		t.Fatalf("view = %+v, %v", got, err)
	}
	// The global default opts in every server without a choice of its own.
	if err := svc.SetAutoUpdateDefault(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	svc.AutoUpdateAll(context.Background())
	if job := awaitUpdate(t, svc); job.State != UpdateSucceeded || !job.Automatic {
		t.Fatalf("update after opting in globally = %+v", job)
	}
}

func TestAutoUpdateKeepsAServerOnThisComputersRelease(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.3", supported: true}
	svc, registry, _ := autoService(t, "0.3.4", host)
	svc.AutoUpdateAll(context.Background())
	job := awaitUpdate(t, svc)
	if job.State != UpdateSucceeded || !job.Automatic || job.To != "0.3.4" {
		t.Fatalf("automatic update = %+v", job)
	}
	host.set(func(h *updateHost) {
		if len(h.started) != 1 || h.started[0]["force"] != nil {
			t.Fatalf("update requests = %+v; an automatic update is never forced", h.started)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		saved, _, _ := registry.GetWorkerHost(context.Background(), "vm")
		if saved.LastUpdatedTo == "0.3.4" && saved.LastUpdatedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("last update not recorded: %+v", saved)
		}
		time.Sleep(5 * time.Millisecond)
	}
	svc.AutoUpdateAll(context.Background())
	got, _ := svc.Get(context.Background(), "vm")
	if got.AutoUpdateStatus == nil || got.AutoUpdateStatus.State != AutoUpdateCurrent || got.LastUpdatedTo != "0.3.4" {
		t.Fatalf("view after the update = %+v", got)
	}
}

func TestAutoUpdateWaitsForSessionsMidTurn(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.3", supported: true, busy: []string{"vm-ao-1"}}
	svc, _, _ := autoService(t, "0.3.4", host)
	svc.AutoUpdateAll(context.Background())
	got, _ := svc.Get(context.Background(), "vm")
	if got.Update != nil || got.AutoUpdateStatus == nil || got.AutoUpdateStatus.State != AutoUpdateWaiting || !strings.Contains(got.AutoUpdateStatus.Message, "1 session") {
		t.Fatalf("view while a session is mid-turn = %+v %+v", got.Update, got.AutoUpdateStatus)
	}
	host.set(func(h *updateHost) { h.busy = nil })
	svc.AutoUpdateAll(context.Background())
	if job := awaitUpdate(t, svc); job.State != UpdateSucceeded {
		t.Fatalf("update once the turn ended = %+v", job)
	}
}

func TestAutoUpdateNeverStopsSessions(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.3", supported: true, refuse: "HOST_UPDATE_WOULD_STOP_SESSIONS"}
	svc, _, orchestrators := autoService(t, "0.3.4", host)
	svc.AutoUpdateAll(context.Background())
	svc.AutoUpdateAll(context.Background())
	got, _ := svc.Get(context.Background(), "vm")
	if got.AutoUpdateStatus == nil || got.AutoUpdateStatus.State != AutoUpdateWaiting {
		t.Fatalf("status = %+v", got.AutoUpdateStatus)
	}
	host.set(func(h *updateHost) {
		for _, body := range h.started {
			if body["force"] != nil {
				t.Fatalf("an automatic update was forced: %+v", h.started)
			}
		}
	})
	if got := orchestrators.notices(t, 0); len(got) != 0 {
		t.Fatalf("waiting is not a failure, but notices were sent: %+v", got)
	}
}

func TestAutoUpdateNeverDowngrades(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.5", supported: true}
	svc, _, orchestrators := autoService(t, "0.3.4", host)
	svc.AutoUpdateAll(context.Background())
	svc.AutoUpdateAll(context.Background())
	host.set(func(h *updateHost) {
		if len(h.started) != 0 {
			t.Fatalf("a newer server was downgraded: %+v", h.started)
		}
	})
	got, _ := svc.Get(context.Background(), "vm")
	if got.AutoUpdateStatus == nil || got.AutoUpdateStatus.State != AutoUpdateNewer || !strings.Contains(got.AutoUpdateStatus.Message, "update Orchestrator on this computer") {
		t.Fatalf("status = %+v", got.AutoUpdateStatus)
	}
	if got := orchestrators.notices(t, 1); len(got) != 1 || !strings.HasPrefix(got[0], "app|") {
		t.Fatalf("notices = %+v, want one to the project that uses the server", got)
	}
}

func TestAutoUpdateRetriesAFailureWithBackoffAndNoticesOnce(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.3", supported: true, outcome: "fail"}
	svc, _, orchestrators := autoService(t, "0.3.4", host)
	var clock sync.Mutex
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time {
		clock.Lock()
		defer clock.Unlock()
		return now
	}
	svc.AutoUpdateAll(context.Background())
	awaitAuto(t, svc, 1)
	got, _ := svc.Get(context.Background(), "vm")
	if got.AutoUpdateStatus.State != AutoUpdateRetrying || got.AutoUpdateStatus.NextAttemptAt == nil || !got.AutoUpdateStatus.NextAttemptAt.Equal(now.Add(autoRetryFirst)) {
		t.Fatalf("status after a failure = %+v", got.AutoUpdateStatus)
	}
	// Not again before the delay is up.
	svc.AutoUpdateAll(context.Background())
	host.set(func(h *updateHost) {
		if len(h.started) != 1 {
			t.Fatalf("retried before the delay: %d updates", len(h.started))
		}
		h.target, h.polls, h.state = "", 0, "idle"
	})
	clock.Lock()
	now = now.Add(autoRetryFirst)
	clock.Unlock()
	svc.AutoUpdateAll(context.Background())
	awaitAuto(t, svc, 2)
	got, _ = svc.Get(context.Background(), "vm")
	if want := svc.now().Add(3 * autoRetryFirst); !got.AutoUpdateStatus.NextAttemptAt.Equal(want) {
		t.Fatalf("second retry at %v, want %v: three times the first delay", got.AutoUpdateStatus.NextAttemptAt, want)
	}
	if got := orchestrators.notices(t, 1); len(got) != 1 || !strings.Contains(got[0], "could not be updated automatically to 0.3.4") {
		t.Fatalf("notices = %+v, want one per release", got)
	}
	if d := autoRetryDelay(20); d != autoRetryMax {
		t.Fatalf("delay after many failures = %v, want the cap", d)
	}
}

// notices returns the notices delivered once at least want have arrived, or
// after a short wait.
func (o *fakeOrchestrators) notices(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		o.mu.Lock()
		got := append([]string(nil), o.delivered...)
		o.mu.Unlock()
		if (want > 0 && len(got) >= want) || time.Now().After(deadline) {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// awaitAuto waits for the server's automatic updates to have failed n times.
func awaitAuto(t *testing.T, svc *Service, failures int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if view := svc.autoViewOf("vm"); view != nil && view.Failures == failures {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("automatic update status = %+v, want %d failures", svc.autoViewOf("vm"), failures)
}

// releaseChecks makes the release check answer from answer and counts it.
func releaseChecks(svc *Service, answer func(string) (bool, error)) *atomic.Int32 {
	var calls atomic.Int32
	svc.releasePublished = func(_ context.Context, version string) (bool, error) {
		calls.Add(1)
		return answer(version)
	}
	return &calls
}

func TestAutoUpdateBlocksAReleaseThatIsNotPublished(t *testing.T) {
	// An unstamped build reports upstream's version, which the fork never released.
	host := &updateHost{capability: 1, version: "0.3.3", supported: true}
	svc, _, orchestrators := autoService(t, "0.15.3", host)
	calls := releaseChecks(svc, func(string) (bool, error) { return false, nil })
	for range 3 {
		svc.AutoUpdateAll(context.Background())
	}
	host.set(func(h *updateHost) {
		if len(h.started) != 0 {
			t.Fatalf("an unpublished release was installed: %+v", h.started)
		}
	})
	got, _ := svc.Get(context.Background(), "vm")
	if got.AutoUpdateStatus == nil || got.AutoUpdateStatus.State != AutoUpdateBlocked || !strings.Contains(got.AutoUpdateStatus.Message, "No matching release") || got.AutoUpdateStatus.NextAttemptAt != nil {
		t.Fatalf("status = %+v", got.AutoUpdateStatus)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("release checked %d times, want once", n)
	}
	if got := orchestrators.notices(t, 0); len(got) != 0 {
		t.Fatalf("notices = %+v, want none", got)
	}
}

func TestAutoUpdateRechecksAnUnpublishedReleaseHourly(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.3", supported: true}
	svc, _, orchestrators := autoService(t, "0.3.4", host)
	var clock sync.Mutex
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time {
		clock.Lock()
		defer clock.Unlock()
		return now
	}
	var published atomic.Bool
	calls := releaseChecks(svc, func(string) (bool, error) { return published.Load(), nil })
	svc.AutoUpdateAll(context.Background())
	// The release is published soon after, but the answer is trusted for a while.
	published.Store(true)
	clock.Lock()
	now = now.Add(unpublishedRecheck - time.Minute)
	clock.Unlock()
	svc.AutoUpdateAll(context.Background())
	if got, _ := svc.Get(context.Background(), "vm"); got.AutoUpdateStatus == nil || got.AutoUpdateStatus.State != AutoUpdateBlocked {
		t.Fatalf("status before the recheck = %+v", got.AutoUpdateStatus)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("release checked %d times within the hour, want once", n)
	}
	clock.Lock()
	now = now.Add(time.Minute)
	clock.Unlock()
	svc.AutoUpdateAll(context.Background())
	if job := awaitUpdate(t, svc); job.State != UpdateSucceeded || job.To != "0.3.4" {
		t.Fatalf("update once the release is published = %+v", job)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("release checked %d times, want twice", n)
	}
	// A published answer is kept: later passes do not ask again.
	svc.AutoUpdateAll(context.Background())
	if n := calls.Load(); n != 2 {
		t.Fatalf("release checked %d times after it was published, want twice", n)
	}
	if got := orchestrators.notices(t, 0); len(got) != 0 {
		t.Fatalf("notices = %+v, want none", got)
	}
}

func TestAutoUpdateWaitsWhenTheReleaseCannotBeChecked(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.3", supported: true}
	svc, _, orchestrators := autoService(t, "0.3.4", host)
	reachable := false
	releaseChecks(svc, func(version string) (bool, error) {
		if !reachable {
			return false, errors.New("dial tcp: lookup github.com: no such host")
		}
		return version == "0.3.4", nil
	})
	svc.AutoUpdateAll(context.Background())
	got, _ := svc.Get(context.Background(), "vm")
	if got.AutoUpdateStatus == nil || got.AutoUpdateStatus.State != AutoUpdateWaiting || got.AutoUpdateStatus.Failures != 0 {
		t.Fatalf("status while the check fails = %+v", got.AutoUpdateStatus)
	}
	reachable = true
	svc.AutoUpdateAll(context.Background())
	if job := awaitUpdate(t, svc); job.State != UpdateSucceeded || job.To != "0.3.4" {
		t.Fatalf("update once the release is confirmed = %+v", job)
	}
	if got := orchestrators.notices(t, 0); len(got) != 0 {
		t.Fatalf("notices = %+v, want none", got)
	}
}

func TestAutoUpdateNeverRunsFromAnUnpackagedBuild(t *testing.T) {
	host := &updateHost{capability: 1, version: "0.3.3", supported: true}
	svc, _, _ := autoService(t, "0.3.4", host)
	svc.unpackagedBuild = true
	calls := releaseChecks(svc, func(string) (bool, error) { return true, nil })
	svc.AutoUpdateAll(context.Background())
	host.set(func(h *updateHost) {
		if len(h.started) != 0 {
			t.Fatalf("an unpackaged build updated a server: %+v", h.started)
		}
	})
	got, _ := svc.Get(context.Background(), "vm")
	if got.AutoUpdateStatus == nil || got.AutoUpdateStatus.State != AutoUpdateBlocked || !strings.Contains(got.AutoUpdateStatus.Message, "development build") {
		t.Fatalf("status = %+v", got.AutoUpdateStatus)
	}
	if calls.Load() != 0 {
		t.Fatal("an unpackaged build checked for its release")
	}
}
