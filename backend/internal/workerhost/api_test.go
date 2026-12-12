package workerhost_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

type noProjects struct{}

func (noProjects) WorkerHostProject(context.Context, string) (workerhost.LocalProject, error) {
	return workerhost.LocalProject{}, nil
}

type noOrchestrators struct{}

func (noOrchestrators) DeliverToOrchestrator(context.Context, string, string) (bool, error) {
	return false, nil
}

// lockedBuffer collects log lines written from several goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// controllerAPI is this daemon's API with the worker-host service on a fresh
// database, talking to a fake worker host.
type controllerAPI struct {
	t       *testing.T
	url     string
	svc     *workerhost.Service
	dataDir string
	logs    *lockedBuffer
	bodies  []string
}

func newControllerAPI(t *testing.T, fake *workerhost.FakeHost, localHostID string) *controllerAPI {
	t.Helper()
	dataDir := t.TempDir()
	registry, err := sqlite.Open(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	logs := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc := workerhost.New(workerhost.Deps{
		Registry: registry, CredentialsPath: filepath.Join(dataDir, "worker-host-credentials.json"),
		LocalHostID: localHostID, Projects: noProjects{}, Orchestrators: noOrchestrators{}, HTTP: fake.Client, Log: log,
	})
	router := httpd.NewRouterWithControl(config.Config{}, log, nil, httpd.APIDeps{WorkerHosts: svc, RemoteSessions: svc, Sessions: &localSessions{}}, httpd.ControlDeps{})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return &controllerAPI{t: t, url: server.URL, svc: svc, dataDir: dataDir, logs: logs}
}

type hostJSON struct {
	Name              string `json:"name"`
	URL               string `json:"url"`
	HostID            string `json:"hostId"`
	State             string `json:"state"`
	StateReason       string `json:"stateReason"`
	LiveWorkers       int    `json:"liveWorkers"`
	CheckedAt         string `json:"checkedAt"`
	WorkerLimit       int    `json:"workerLimit"`
	RetentionDays     int    `json:"retentionDays"`
	IdleNoticeMinutes int    `json:"idleNoticeMinutes"`
	ProtocolVersion   int    `json:"protocolVersion"`
	UpdateCommand     string `json:"updateCommand"`
	SignIns           []struct {
		ID    string `json:"id"`
		Label string `json:"label"`
		State string `json:"state"`
		Fix   string `json:"fix"`
	} `json:"signIns"`
}

type apiReply struct {
	Status  int
	Host    hostJSON   `json:"host"`
	Hosts   []hostJSON `json:"hosts"`
	Code    string     `json:"code"`
	Message string     `json:"message"`
}

func (a *controllerAPI) call(method, path string, body any) apiReply {
	a.t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.url+"/api/v1"+path, reader)
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		a.t.Fatal(err)
	}
	a.bodies = append(a.bodies, string(raw))
	reply := apiReply{Status: resp.StatusCode}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &reply); err != nil {
			a.t.Fatalf("%s %s: decode %s: %v", method, path, raw, err)
		}
	}
	return reply
}

func (a *controllerAPI) pair(name, address string, extra map[string]any) apiReply {
	a.t.Helper()
	body := map[string]any{"name": name, "url": address, "password": workerhost.TestPassword}
	for key, value := range extra {
		body[key] = value
	}
	return a.call(http.MethodPost, "/worker-hosts", body)
}

// assertNoCredentialLeak checks that no response and no log line carried the
// scoped credential or the connection password.
func (a *controllerAPI) assertNoCredentialLeak() {
	a.t.Helper()
	for _, secret := range []string{workerhost.TestToken, workerhost.TestPassword} {
		if strings.Contains(a.logs.String(), secret) {
			a.t.Fatalf("a log line carried a secret: %s", a.logs.String())
		}
		for _, body := range a.bodies {
			if strings.Contains(body, secret) {
				a.t.Fatalf("an API response carried a secret: %s", body)
			}
		}
	}
}

func TestAPIPairsByLANAddressAndReportsConnected(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newControllerAPI(t, fake, "h_local")
	lanAddress := strings.TrimPrefix(fake.URL, "http://")

	paired := api.pair("vm", lanAddress, nil)
	if paired.Status != http.StatusCreated {
		t.Fatalf("pair status = %d (%s)", paired.Status, paired.Code)
	}
	host := paired.Host
	if host.URL != fake.URL || host.HostID != workerhost.TestHostID {
		t.Fatalf("pair must pin the host's identity at its LAN address: %+v", host)
	}
	if host.State != "connected" || host.LiveWorkers != 2 || host.CheckedAt == "" {
		t.Fatalf("a healthy host is connected with its live workers: %+v", host)
	}
	if host.WorkerLimit != 3 || host.RetentionDays != 30 || host.IdleNoticeMinutes != 120 {
		t.Fatalf("defaults = %+v, want limit 3, 30 days, 120 minutes", host)
	}

	listed := api.call(http.MethodGet, "/worker-hosts", nil)
	if listed.Status != http.StatusOK || len(listed.Hosts) != 1 || listed.Hosts[0].State != "connected" {
		t.Fatalf("list = %+v", listed)
	}
	again := api.pair("other-name", lanAddress, nil)
	if again.Status != http.StatusConflict || again.Code != "WORKER_HOST_ALREADY_PAIRED" {
		t.Fatalf("one host under two names: %d %s", again.Status, again.Code)
	}
	api.assertNoCredentialLeak()
}

func TestAPIRefusesToPairWithItself(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newControllerAPI(t, fake, workerhost.TestHostID)
	reply := api.pair("self", fake.URL, nil)
	if reply.Status != http.StatusBadRequest || reply.Code != "WORKER_HOST_IS_LOCAL" {
		t.Fatalf("pairing with itself: %d %s", reply.Status, reply.Code)
	}
	if listed := api.call(http.MethodGet, "/worker-hosts", nil); len(listed.Hosts) != 0 {
		t.Fatalf("nothing may be saved: %+v", listed.Hosts)
	}
}

func TestAPIReportsEachHostState(t *testing.T) {
	workerhost.NoRefreshCooldown(t)
	fake := workerhost.StartFakeHost(t)
	api := newControllerAPI(t, fake, "h_local")
	if reply := api.pair("vm", fake.URL, nil); reply.Status != http.StatusCreated {
		t.Fatalf("pair: %d %s", reply.Status, reply.Code)
	}
	check := func(wantState, wantReason string) {
		t.Helper()
		reply := api.call(http.MethodPost, "/worker-hosts/vm/check", nil)
		if reply.Status != http.StatusOK || reply.Host.State != wantState || !strings.Contains(reply.Host.StateReason, wantReason) {
			t.Fatalf("check = %d %+v, want %s with reason containing %q", reply.Status, reply.Host, wantState, wantReason)
		}
		listed := api.call(http.MethodGet, "/worker-hosts/vm", nil)
		if listed.Host.State != wantState {
			t.Fatalf("the checked state must be kept: %+v", listed.Host)
		}
	}

	fake.SetGitHubSignedOut(true)
	check("needs_sign_in", "GitHub")
	fake.SetAgentSignedOut(true)
	check("needs_sign_in", "Sign in to GitHub and Claude Code on the server: run `gh auth login` and `claude auth login` there")
	fake.SetGitHubSignedOut(false)
	check("needs_sign_in", "Sign in to Claude Code on the server")
	fake.SetAgentSignedOut(false)
	check("connected", "")

	fake.SetRevoked(true)
	check("unreachable", "pair it again")
	fake.SetRevoked(false)
	fake.SetIdentity("h_someone_else")
	check("unreachable", "different AO installation")
	fake.SetIdentity("")
	check("connected", "")

	fake.Stop()
	check("unreachable", "Could not reach")
	api.assertNoCredentialLeak()
}

func TestAPIChangesHostSettings(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newControllerAPI(t, fake, "h_local")
	paired := api.pair("vm", fake.URL, map[string]any{"workerLimit": 2})
	if paired.Status != http.StatusCreated || paired.Host.WorkerLimit != 2 {
		t.Fatalf("pair with a worker limit: %d %+v", paired.Status, paired.Host)
	}

	changed := api.call(http.MethodPatch, "/worker-hosts/vm", map[string]any{"workerLimit": 5, "idleNoticeMinutes": 90})
	if changed.Status != http.StatusOK {
		t.Fatalf("patch status = %d (%s)", changed.Status, changed.Code)
	}
	if changed.Host.WorkerLimit != 5 || changed.Host.IdleNoticeMinutes != 90 || changed.Host.RetentionDays != 30 {
		t.Fatalf("patched = %+v", changed.Host)
	}
	read := api.call(http.MethodGet, "/worker-hosts/vm", nil)
	if read.Host.WorkerLimit != 5 || read.Host.IdleNoticeMinutes != 90 || read.Host.RetentionDays != 30 {
		t.Fatalf("settings must persist: %+v", read.Host)
	}

	for _, body := range []map[string]any{{"workerLimit": 0}, {"retentionDays": 4000}, {"idleNoticeMinutes": -1}} {
		reply := api.call(http.MethodPatch, "/worker-hosts/vm", body)
		if reply.Status != http.StatusBadRequest {
			t.Fatalf("patch %v: status %d, want 400", body, reply.Status)
		}
	}
	if reply := api.call(http.MethodPatch, "/worker-hosts/nope", map[string]any{"workerLimit": 2}); reply.Status != http.StatusNotFound {
		t.Fatalf("unknown host: status %d", reply.Status)
	}
	if read := api.call(http.MethodGet, "/worker-hosts/vm", nil); read.Host.WorkerLimit != 5 {
		t.Fatalf("a refused change must not apply: %+v", read.Host)
	}
}

func TestSpikePairedHostsAreCarriedOver(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newControllerAPI(t, fake, "h_local")
	spikeFile := filepath.Join(api.dataDir, "worker-hosts.json")
	spike := map[string]any{
		"hosts":    []map[string]any{{"name": "vm", "url": fake.URL, "hostId": workerhost.TestHostID, "token": workerhost.TestToken, "addedAt": "2026-12-09T22:00:00Z"}},
		"projects": []map[string]any{{"host": "vm", "localProjectId": "app", "remoteProjectId": "remote-proj"}},
		"sessions": []map[string]any{{"host": "vm", "sessionId": "remote-proj-1", "remoteProjectId": "remote-proj", "localProjectId": "app", "createdAt": "2026-12-09T22:05:00Z"}},
	}
	raw, err := json.Marshal(spike)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spikeFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := api.svc.ImportSpikeState(context.Background(), spikeFile); err != nil {
		t.Fatalf("import: %v", err)
	}
	if _, err := os.Stat(spikeFile); !os.IsNotExist(err) {
		t.Fatalf("the spike file, which holds the credential in clear, must be gone: %v", err)
	}
	listed := api.call(http.MethodGet, "/worker-hosts", nil)
	if len(listed.Hosts) != 1 || listed.Hosts[0].Name != "vm" || listed.Hosts[0].WorkerLimit != 3 {
		t.Fatalf("carried-over host = %+v", listed.Hosts)
	}
	checked := api.call(http.MethodPost, "/worker-hosts/vm/check", nil)
	if checked.Host.State != "connected" {
		t.Fatalf("the carried-over credential must still work: %+v", checked.Host)
	}
	if owned, err := api.svc.OwnsSession(context.Background(), "remote-proj-1"); err != nil || !owned {
		t.Fatalf("carried-over workers must still be this daemon's: %v, %v", owned, err)
	}
	if err := api.svc.ImportSpikeState(context.Background(), spikeFile); err != nil {
		t.Fatalf("a second import with no file must do nothing: %v", err)
	}
	api.assertNoCredentialLeak()
}

// A host on a worker-host protocol this computer does not support, or on a
// release from before protocol versions, is shown as needs_update with the
// command that updates it, and refuses new workers with its own code.
func TestAPIMarksHostNeedsUpdate(t *testing.T) {
	workerhost.NoRefreshCooldown(t)
	fake := workerhost.StartFakeHost(t)
	api := newControllerAPI(t, fake, "h_local")
	paired := api.pair("vm", fake.URL, nil)
	if paired.Status != http.StatusCreated || paired.Host.State != "connected" ||
		paired.Host.ProtocolVersion != workerhost.ProtocolVersion || paired.Host.UpdateCommand != "" {
		t.Fatalf("a host on the supported protocol is connected: %d %+v", paired.Status, paired.Host)
	}
	// hostBehind: the host is older than this computer, so it is given the
	// command that updates it. A newer host is not: that command would
	// downgrade it, and this computer is told to update instead.
	check := func(wantVersion int, hostBehind bool) {
		t.Helper()
		wantCommand, wantReason := "", "update AO on this computer"
		if hostBehind {
			wantCommand, wantReason = workerhost.UpdateCommand(""), "update the server"
		}
		reply := api.call(http.MethodPost, "/worker-hosts/vm/check", nil)
		host := reply.Host
		if host.State != "needs_update" || host.ProtocolVersion != wantVersion ||
			host.UpdateCommand != wantCommand || !strings.Contains(host.StateReason, wantReason) {
			t.Fatalf("check = %+v, want needs_update at protocol %d, command %q, reason %q", host, wantVersion, wantCommand, wantReason)
		}
		listed := api.call(http.MethodGet, "/worker-hosts", nil)
		if len(listed.Hosts) != 1 || listed.Hosts[0].State != "needs_update" || listed.Hosts[0].UpdateCommand != wantCommand {
			t.Fatalf("the needs_update state must be kept and listed: %+v", listed.Hosts)
		}
		spawn := api.call(http.MethodPost, "/sessions", map[string]any{"projectId": "app", "workerHost": "vm", "displayName": "task"})
		if spawn.Status != http.StatusConflict || spawn.Code != "WORKER_HOST_NEEDS_UPDATE" ||
			strings.Contains(spawn.Message, "install-worker-host") == !hostBehind ||
			(hostBehind && !strings.Contains(spawn.Message, wantCommand)) {
			t.Fatalf("spawn = %d %s %q, want a WORKER_HOST_NEEDS_UPDATE refusal (server command: %v)", spawn.Status, spawn.Code, spawn.Message, hostBehind)
		}
	}

	fake.SetProtocol(workerhost.ProtocolVersion + 1)
	check(workerhost.ProtocolVersion+1, false)
	// It comes before a missing sign-in, which would not make the host usable.
	fake.SetGitHubSignedOut(true)
	check(workerhost.ProtocolVersion+1, false)
	fake.SetGitHubSignedOut(false)
	fake.SetProtocol(workerhost.ProtocolVersion - 1)
	check(workerhost.ProtocolVersion-1, true)
	fake.SetLegacy()
	check(0, true)

	fake.SetProtocol(workerhost.ProtocolVersion)
	if reply := api.call(http.MethodPost, "/worker-hosts/vm/check", nil); reply.Host.State != "connected" || reply.Host.UpdateCommand != "" {
		t.Fatalf("an updated host is connected again: %+v", reply.Host)
	}
}

// Pairing a host from before protocol versions is not an error: it is saved
// and shown as needing an update.
func TestAPIPairsLegacyHostAsNeedsUpdate(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	fake.SetLegacy()
	api := newControllerAPI(t, fake, "h_local")
	paired := api.pair("vm", fake.URL, nil)
	if paired.Status != http.StatusCreated || paired.Host.State != "needs_update" || paired.Host.ProtocolVersion != 0 {
		t.Fatalf("pair a legacy host = %d %s %+v", paired.Status, paired.Code, paired.Host)
	}
}

// Refresh re-checks a server through the API, one or all, and says which
// sign-in is missing with the command that fixes it.
func TestAPIRefreshesServers(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newControllerAPI(t, fake, "h_local")
	// A server may be named refresh; its own routes still reach it.
	if paired := api.pair("refresh", fake.URL, nil); paired.Status != http.StatusCreated {
		t.Fatalf("pair status = %d (%s)", paired.Status, paired.Code)
	}
	if got := api.call(http.MethodGet, "/worker-hosts/refresh", nil); got.Status != http.StatusOK || got.Host.Name != "refresh" {
		t.Fatalf("GET /worker-hosts/refresh = %d %+v", got.Status, got.Host)
	}

	fake.SetGitHubSignedOut(true)
	one := api.call(http.MethodPost, "/worker-hosts/refresh/refresh", nil)
	if one.Status != http.StatusOK || one.Host.State != "needs_sign_in" {
		t.Fatalf("refresh = %d %+v", one.Status, one.Host)
	}
	if !strings.Contains(one.Host.StateReason, "Sign in to GitHub on the server: run `gh auth login` there") {
		t.Fatalf("reason = %q", one.Host.StateReason)
	}
	if len(one.Host.SignIns) != 2 || one.Host.SignIns[0].ID != "github" || one.Host.SignIns[0].State != "signed_out" || one.Host.SignIns[0].Fix != "gh auth login" ||
		one.Host.SignIns[1].ID != "claude-code" || one.Host.SignIns[1].State != "signed_in" {
		t.Fatalf("sign-ins = %+v", one.Host.SignIns)
	}

	all := api.call(http.MethodPost, "/worker-hosts/refresh", nil)
	if all.Status != http.StatusOK || len(all.Hosts) != 1 || all.Hosts[0].Name != "refresh" || all.Hosts[0].State != "needs_sign_in" {
		t.Fatalf("refresh all = %d %+v", all.Status, all.Hosts)
	}
	// check is the older name of refresh.
	if check := api.call(http.MethodPost, "/worker-hosts/refresh/check", nil); check.Status != http.StatusOK || check.Host.State != "needs_sign_in" {
		t.Fatalf("check = %d %+v", check.Status, check.Host)
	}
	if missing := api.call(http.MethodPost, "/worker-hosts/nope/refresh", nil); missing.Status != http.StatusNotFound || missing.Code != "WORKER_HOST_NOT_FOUND" {
		t.Fatalf("refresh unknown = %d %s", missing.Status, missing.Code)
	}
	api.assertNoCredentialLeak()
}
