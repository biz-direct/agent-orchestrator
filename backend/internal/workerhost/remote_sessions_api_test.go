package workerhost_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// appProject is the one local project, with an origin a host can clone.
type appProject struct{}

func (appProject) WorkerHostProject(_ context.Context, id string) (workerhost.LocalProject, error) {
	if id != "app" {
		return workerhost.LocalProject{}, apierr.NotFound("PROJECT_NOT_FOUND", "Unknown project")
	}
	return workerhost.LocalProject{ID: "app", Name: "app", Repo: "https://github.com/acme/app"}, nil
}

// localSessions is this computer's session service: one local worker, app-1.
// Calls the session routes must not make for a remote id panic through the
// nil embedded interface.
type localSessions struct {
	controllers.SessionService
	sent     []string
	switched []string
	// prOwner is a live session here that owns every PR; released records
	// each PR released to a server's worker.
	prOwner  domain.SessionID
	released []string
}

func (l *localSessions) PrepareRemotePRClaim(_ context.Context, _ domain.ProjectID, _ domain.SessionID, ref string, allowTakeover bool) (sessionsvc.RemotePRClaim, error) {
	if l.prOwner == "" {
		return sessionsvc.RemotePRClaim{URL: ref}, nil
	}
	if !allowTakeover {
		return sessionsvc.RemotePRClaim{}, ports.PRClaimedByActiveSessionError{Owner: l.prOwner}
	}
	return sessionsvc.RemotePRClaim{URL: ref, PR: domain.PullRequest{URL: ref}, LocalOwner: l.prOwner, OwnerActive: true}, nil
}

func (l *localSessions) CompleteRemotePRClaim(_ context.Context, claim sessionsvc.RemotePRClaim, claimant domain.SessionID) {
	l.released = append(l.released, string(claim.LocalOwner)+"->"+string(claimant)+" "+claim.PR.URL)
}

func (l *localSessions) local() domain.Session {
	var s domain.Session
	s.ID, s.ProjectID, s.Kind, s.Status = "app-1", "app", domain.KindWorker, "working"
	return s
}

func (l *localSessions) ListPage(_ context.Context, filter sessionsvc.ListFilter) (sessionsvc.ListPage, error) {
	if (filter.Active != nil && !*filter.Active) || (filter.ProjectID != "" && filter.ProjectID != "app") {
		return sessionsvc.ListPage{}, nil
	}
	return sessionsvc.ListPage{Sessions: []domain.Session{l.local()}}, nil
}

func (l *localSessions) Get(_ context.Context, id domain.SessionID) (domain.Session, error) {
	if id == "app-1" {
		return l.local(), nil
	}
	return domain.Session{}, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
}

func (l *localSessions) GetRecord(ctx context.Context, id domain.SessionID) (domain.SessionRecord, error) {
	s, err := l.Get(ctx, id)
	return s.SessionRecord, err
}

func (l *localSessions) SetAutoInjectCI(_ context.Context, id domain.SessionID, on bool) (domain.Session, error) {
	if id != "app-1" {
		return domain.Session{}, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	l.switched = append(l.switched, fmt.Sprintf("%s:autoInjectCI=%v", id, on))
	return l.local(), nil
}

func (l *localSessions) Send(_ context.Context, id domain.SessionID, message string, _ *ports.SpawnAttachment) error {
	if id != "app-1" {
		return apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	l.sent = append(l.sent, message)
	return nil
}

type sessionJSON struct {
	ID                 string                 `json:"id"`
	ProjectID          string                 `json:"projectId"`
	Status             string                 `json:"status"`
	Branch             string                 `json:"branch"`
	Parked             *domain.SessionParking `json:"parked"`
	IsTerminated       bool                   `json:"isTerminated"`
	URL                string                 `json:"url"`
	DisplayName        string                 `json:"displayName"`
	AutoInjectCI       bool                   `json:"autoInjectCI"`
	AutoInjectReview   bool                   `json:"autoInjectReview"`
	AutoReviewEnabled  bool                   `json:"autoReviewEnabled"`
	TerminateOnPRMerge bool                   `json:"terminateOnPrMerge"`
	WorkerHost         *struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"workerHost"`
}

type sessionsReply struct {
	Status int
	controllers.SessionHistoryResponse
	Code     string         `json:"code"`
	Message  string         `json:"message"`
	Details  map[string]any `json:"details"`
	Session  sessionJSON    `json:"session"`
	Sessions []sessionJSON  `json:"sessions"`
	// TakenOverFrom is a PR claim's previous owners.
	TakenOverFrom []string `json:"takenOverFrom"`
	Host          struct {
		State string `json:"state"`
	} `json:"host"`
}

func TestRemoteParkingUsesTheHostAndUpdatesTheMirror(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	spawn := api.call(http.MethodPost, "/sessions", map[string]any{"projectId": "app", "kind": "worker", "workerHost": "vm"})
	if spawn.Status != http.StatusCreated {
		t.Fatalf("spawn: %+v", spawn)
	}
	id := spawn.Session.ID
	path := "/sessions/" + id
	note, wakeAt := "check CI", "2099-01-02T03:04:05Z"
	got := api.call(http.MethodPost, path+"/park", map[string]any{"note": note, "wakeAt": wakeAt})
	if fact := got.Session.Parked; got.Status != http.StatusOK || got.Session.ProjectID != "app" ||
		got.Session.WorkerHost == nil || fact == nil || fact.Note != note || fact.WakeAt == nil || fact.WakeAt.Format(time.RFC3339) != wakeAt {
		t.Fatalf("park: %+v", got)
	}
	if mirror := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)[id]; mirror.Status != "parked" || mirror.Parked == nil {
		t.Fatalf("mirror after park: %+v", mirror)
	}
	if got := api.call(http.MethodPost, path+"/wake", nil); got.Status != http.StatusOK || got.Session.Parked != nil || got.Session.Status != "idle" {
		t.Fatalf("wake: %+v", got)
	}
	if mirror := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)[id]; mirror.Status != "idle" || mirror.Parked != nil {
		t.Fatalf("mirror after wake: %+v", mirror)
	}
	for _, version := range []int{1, 2} {
		fake.SetProtocol(version)
		for _, action := range []string{"park", "wake"} {
			got := api.call(http.MethodPost, path+"/"+action, nil)
			if got.Status != http.StatusConflict || got.Code != "SESSION_ON_WORKER_HOST" || got.Details["action"] != action {
				t.Fatalf("%s on a protocol %d host: %+v", action, version, got)
			}
		}
	}
	if got := strings.Join(fake.Actions(), ","); got != id+":park,"+id+":wake" {
		t.Fatalf("host actions: %s", got)
	}
}

type sessionsAPI struct {
	t        *testing.T
	registry *sqlite.Store
	url      string
	svc      *workerhost.Service
	local    *localSessions
	dataDir  string
}

func newSessionsAPI(t *testing.T, fake *workerhost.FakeHost, configure ...func(*workerhost.Deps)) *sessionsAPI {
	t.Helper()
	dataDir := t.TempDir()
	return newSessionsAPIAt(t, fake, dataDir, configure...)
}

func newSessionsAPIAt(t *testing.T, fake *workerhost.FakeHost, dataDir string, configure ...func(*workerhost.Deps)) *sessionsAPI {
	t.Helper()
	registry, err := sqlite.Open(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	deps := workerhost.Deps{
		Registry: registry, CredentialsPath: filepath.Join(dataDir, "worker-host-credentials.json"),
		LocalHostID: "h_local", Projects: appProject{}, Orchestrators: noOrchestrators{}, HTTP: fake.Client, Log: log,
	}
	for _, change := range configure {
		change(&deps)
	}
	svc := workerhost.New(deps)
	local := &localSessions{}
	router := httpd.NewRouterWithControl(config.Config{}, log, nil, httpd.APIDeps{WorkerHosts: svc, RemoteSessions: svc, Sessions: local}, httpd.ControlDeps{})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return &sessionsAPI{t: t, registry: registry, url: server.URL, svc: svc, local: local, dataDir: dataDir}
}

func (a *sessionsAPI) call(method, path string, body any) sessionsReply {
	a.t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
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
	reply := sessionsReply{Status: resp.StatusCode}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &reply); err != nil {
			a.t.Fatalf("%s %s: decode %s: %v", method, path, raw, err)
		}
	}
	return reply
}

func (a *sessionsAPI) pair(fake *workerhost.FakeHost) {
	a.t.Helper()
	if got := a.call(http.MethodPost, "/worker-hosts", map[string]any{"name": "vm", "url": fake.URL, "password": workerhost.TestPassword}); got.Status != http.StatusCreated {
		a.t.Fatalf("pair: %+v", got)
	}
}

func (a *sessionsAPI) spawn() sessionJSON {
	a.t.Helper()
	got := a.call(http.MethodPost, "/sessions", map[string]any{"projectId": "app", "workerHost": "vm", "displayName": "task", "prompt": "do it"})
	if got.Status != http.StatusCreated {
		a.t.Fatalf("remote spawn: %+v", got)
	}
	return got.Session
}

func byID(sessions []sessionJSON) map[string]sessionJSON {
	out := map[string]sessionJSON{}
	for _, s := range sessions {
		out[s.ID] = s
	}
	return out
}

func TestAPIRemoteWorkerIsAnOrdinarySession(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)

	spawned := api.spawn()
	if spawned.ID != "vm-app-1" || spawned.ProjectID != "app" || spawned.WorkerHost == nil || spawned.WorkerHost.Name != "vm" {
		t.Fatalf("a remote worker must answer as a session of the local project on its server: %+v", spawned)
	}
	if strings.Contains(spawned.URL, "host.example") {
		t.Fatalf("the session link must open on this computer, not the host: %s", spawned.URL)
	}

	listed := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)
	if local := listed["app-1"]; local.WorkerHost != nil {
		t.Fatalf("a local session must not name a server: %+v", local)
	}
	remote, ok := listed["vm-app-1"]
	if !ok || remote.ProjectID != "app" || remote.Status != "working" || remote.Branch != "feat/x" || remote.WorkerHost.Name != "vm" {
		t.Fatalf("the listing must include the remote worker as the server reports it: %+v", listed)
	}
	if got := api.call(http.MethodGet, "/sessions?project=other", nil); len(got.Sessions) != 0 {
		t.Fatalf("the project filter applies to remote workers: %+v", got.Sessions)
	}

	if got := api.call(http.MethodGet, "/sessions/vm-app-1", nil); got.Status != http.StatusOK || got.Session.WorkerHost == nil {
		t.Fatalf("get by id must reach the remote worker: %+v", got)
	}
	if got := api.call(http.MethodPost, "/sessions/vm-app-1/send", map[string]any{"message": "hello"}); got.Status != http.StatusOK {
		t.Fatalf("send: %+v", got)
	}
	if sent := fake.Sent(); len(sent) != 1 || sent[0] != "hello" || len(api.local.sent) != 0 {
		t.Fatalf("the message must reach the host only: host %v, local %v", sent, api.local.sent)
	}
	if got := api.call(http.MethodPost, "/sessions/vm-app-1/pr/claim", map[string]any{"pr": "https://github.com/acme/app/pull/145", "allowTakeover": false}); got.Status != http.StatusOK {
		t.Fatalf("claim-pr must reach the remote worker: %+v", got)
	}
	if got := api.call(http.MethodGet, "/sessions/vm-app-1", nil); got.Status != http.StatusOK {
		t.Fatalf("get: %+v", got)
	}
	if owner, ok := api.svc.RemotePROwner(context.Background(), "https://github.com/acme/app/pull/145/"); !ok || owner != "vm-app-1" {
		t.Fatalf("the mirror must name the remote worker that owns the PR: %q, %v", owner, ok)
	}
	if _, ok := api.svc.RemotePROwner(context.Background(), "https://github.com/acme/app/pull/146"); ok {
		t.Fatal("a PR no remote worker holds has no remote owner")
	}
	if got := api.call(http.MethodPost, "/sessions/app-1/send", map[string]any{"message": "local"}); got.Status != http.StatusOK || len(api.local.sent) != 1 {
		t.Fatalf("a local session is still served locally: %+v %v", got, api.local.sent)
	}

	if got := api.call(http.MethodPost, "/sessions/vm-app-1/kill", map[string]any{}); got.Status != http.StatusOK {
		t.Fatalf("kill: %+v", got)
	}
	if _, live := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)["vm-app-1"]; live {
		t.Fatal("a destroyed remote worker must leave the default listing")
	}
	if _, live := byID(api.call(http.MethodGet, "/sessions?active=true", nil).Sessions)["vm-app-1"]; live {
		t.Fatal("a destroyed remote worker must leave the active listing")
	}
	if dead, ok := byID(api.call(http.MethodGet, "/sessions?active=false", nil).Sessions)["vm-app-1"]; !ok || !dead.IsTerminated {
		t.Fatalf("an inactive listing still shows the destroyed remote worker for restore: %+v", dead)
	}
	if got := api.call(http.MethodPost, "/sessions/vm-app-1/restore", map[string]any{}); got.Status != http.StatusOK || got.Session.IsTerminated || got.Session.WorkerHost == nil {
		t.Fatalf("restore: %+v", got)
	}
	if got := strings.Join(fake.Actions(), ","); got != "vm-app-1:send,vm-app-1:claim https://github.com/acme/app/pull/145 takeover=false,vm-app-1:kill,vm-app-1:restore" {
		t.Fatalf("host actions = %s", got)
	}

	// The switches `ao session claim-pr --review` sets, and the other mutations, reach the server.
	before := len(fake.Actions())
	for _, step := range []struct {
		method, path string
		body         any
		check        func(sessionJSON) bool
	}{
		{http.MethodPatch, "/sessions/vm-app-1/auto-inject-ci", map[string]any{"autoInjectCI": true}, func(s sessionJSON) bool { return s.AutoInjectCI }},
		{http.MethodPatch, "/sessions/vm-app-1/auto-inject-review", map[string]any{"autoInjectReview": true}, func(s sessionJSON) bool { return s.AutoInjectReview }},
		{http.MethodPut, "/sessions/vm-app-1/auto-review", map[string]any{"enabled": true}, func(s sessionJSON) bool { return s.AutoReviewEnabled }},
		{http.MethodPatch, "/sessions/vm-app-1", map[string]any{"displayName": "  renamed "}, func(s sessionJSON) bool { return s.DisplayName == "renamed" }},
		{http.MethodPatch, "/sessions/vm-app-1/merge-policy", map[string]any{"terminateOnPrMerge": true}, func(s sessionJSON) bool { return s.TerminateOnPRMerge }},
		{http.MethodPut, "/sessions/vm-app-1/reviewer", map[string]any{"harness": "codex"}, nil},
		{http.MethodPost, "/sessions/vm-app-1/pin", nil, nil},
		{http.MethodDelete, "/sessions/vm-app-1/pin", nil, nil},
		{http.MethodPost, "/sessions/vm-app-1/exit-agent", map[string]any{}, nil},
		{http.MethodPost, "/sessions/vm-app-1/resume-agent", map[string]any{}, nil},
	} {
		got := api.call(step.method, step.path, step.body)
		if got.Status != http.StatusOK {
			t.Fatalf("%s %s must reach the remote worker: %+v", step.method, step.path, got)
		}
		if step.check != nil && (got.Session.ID != "vm-app-1" || got.Session.WorkerHost == nil || got.Session.ProjectID != "app" || !step.check(got.Session)) {
			t.Fatalf("%s %s must answer with this computer's view of the updated worker: %+v", step.method, step.path, got.Session)
		}
	}
	if got := strings.Join(fake.Actions()[before:], ","); got != "vm-app-1:PATCH auto-inject-ci autoInjectCI,vm-app-1:PATCH auto-inject-review autoInjectReview,"+
		"vm-app-1:PUT auto-review enabled,vm-app-1:PATCH displayName,vm-app-1:PATCH merge-policy terminateOnPrMerge,vm-app-1:PUT reviewer agentConfig,harness,"+
		"vm-app-1:pin,vm-app-1:DELETE pin,vm-app-1:exit-agent,vm-app-1:resume-agent" {
		t.Fatalf("host actions = %s", got)
	}
	if listed := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)["vm-app-1"]; listed.DisplayName != "renamed" || !listed.AutoInjectCI {
		t.Fatalf("the mirror must hold the updated worker: %+v", listed)
	}
	before = len(fake.Actions())
	if got := api.call(http.MethodPatch, "/sessions/vm-app-1/auto-inject-ci", map[string]any{}); got.Status != http.StatusBadRequest || got.Code != "AUTO_INJECT_CI_REQUIRED" {
		t.Fatalf("a malformed switch is refused here: %+v", got)
	}
	if len(fake.Actions()) != before {
		t.Fatalf("a malformed switch must not reach the server: %v", fake.Actions()[before:])
	}
	if got := api.call(http.MethodPatch, "/sessions/app-1/auto-inject-ci", map[string]any{"autoInjectCI": false}); got.Status != http.StatusOK || strings.Join(api.local.switched, ",") != "app-1:autoInjectCI=false" || len(fake.Actions()) != before {
		t.Fatalf("a local session's switch is still served locally: %+v %v", got, api.local.switched)
	}

	// The index is durable: a restarted daemon still routes the id to the host.
	again := newSessionsAPIAt(t, fake, api.dataDir)
	if owned, err := again.svc.OwnsSession(context.Background(), "vm-app-1"); err != nil || !owned {
		t.Fatalf("the remote worker index must survive a restart: %v, %v", owned, err)
	}
}

func TestAPIRefusesSessionsItDidNotStartOnTheHost(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	api.spawn()
	fake.AddForeignSession("vm-app-99", "vm-app")

	for _, step := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/sessions/vm-app-99", nil},
		{http.MethodPost, "/sessions/vm-app-99/send", map[string]any{"message": "hi"}},
	} {
		if got := api.call(step.method, step.path, step.body); got.Status != http.StatusNotFound {
			t.Fatalf("%s %s on a session this computer did not start = %+v", step.method, step.path, got)
		}
	}
	if len(fake.Sent()) != 0 || strings.Contains(strings.Join(fake.Actions(), ","), "vm-app-99") {
		t.Fatalf("nothing may reach the host for a foreign session: %v %v", fake.Sent(), fake.Actions())
	}
	if _, listed := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)["vm-app-99"]; listed {
		t.Fatal("a foreign session must not be listed")
	}
}

func TestAPIRefusesRemoteSpawnsItCannotForward(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	for name, body := range map[string]map[string]any{
		"orchestrator": {"projectId": "app", "workerHost": "vm", "kind": "orchestrator"},
		"artifact":     {"projectId": "app", "workerHost": "vm", "requestedOutput": "artifact"},
	} {
		if got := api.call(http.MethodPost, "/sessions", body); got.Status != http.StatusBadRequest || got.Code != "WORKER_HOST_SPAWN_UNSUPPORTED" {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if got := api.call(http.MethodPost, "/sessions", map[string]any{"projectId": "app", "workerHost": "nope"}); got.Status != http.StatusNotFound || got.Code != "WORKER_HOST_NOT_FOUND" {
		t.Fatalf("unknown server: %+v", got)
	}
	workflow := map[string]any{"projectId": "app", "workerHost": "vm", "pipeline": map[string]any{"mode": "workflow", "workflowId": "review"}}
	if got := api.call(http.MethodPost, "/sessions", workflow); got.Status != http.StatusBadRequest || got.Code != "WORKER_HOST_SPAWN_UNSUPPORTED" {
		t.Fatalf("a workflow cannot run on a server: %+v", got)
	}
	if len(fake.Spawned()) != 0 {
		t.Fatalf("a refused spawn must reach no server: %+v", fake.Spawned())
	}
}

func TestAPIStartsAnExplicitNormalWorkerOnTheServer(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	got := api.call(http.MethodPost, "/sessions", map[string]any{"projectId": "app", "workerHost": "vm", "pipeline": map[string]any{"mode": "normal_worker"}})
	if got.Status != http.StatusCreated || got.Session.ID != "vm-app-1" {
		t.Fatalf("--no-pipeline is an ordinary worker and runs on the server: %+v", got)
	}
	spawned := fake.Spawned()
	if len(spawned) != 1 {
		t.Fatalf("spawned = %+v", spawned)
	}
	if pipeline, _ := spawned[0]["pipeline"].(map[string]any); pipeline["mode"] != "normal_worker" {
		t.Fatalf("the server must run it as an ordinary worker too: %+v", spawned[0])
	}
	if got := api.call(http.MethodPost, "/sessions/vm-app-1/kill", map[string]any{}); got.Status != http.StatusOK {
		t.Fatalf("kill: %+v", got)
	}
	if got := api.call(http.MethodPost, "/sessions", map[string]any{"projectId": "app", "workerHost": "vm"}); got.Status != http.StatusCreated {
		t.Fatalf("spawn without a pipeline: %+v", got)
	}
	if spawned = fake.Spawned(); len(spawned) != 2 {
		t.Fatalf("spawned = %+v", spawned)
	}
	if pipeline, _ := spawned[1]["pipeline"].(map[string]any); pipeline["mode"] != "normal_worker" {
		t.Fatalf("a remote spawn must always ask for an ordinary worker, so the host's default pipeline cannot take it over: %+v", spawned[1])
	}
}

func TestAPIMirrorFollowsTheHostAndShowsUnreachable(t *testing.T) {
	workerhost.ShortenMirrorTimings(t)
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	api.spawn()

	// The host's status changes while the mirror is not running; connecting
	// reconciles it.
	fake.SetSessionStatus("vm-app-1", "needs_input")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go api.svc.RunMirror(ctx)
	waitFor(t, "reconcile on connect", func() bool {
		return byID(api.call(http.MethodGet, "/sessions", nil).Sessions)["vm-app-1"].Status == "needs_input"
	})

	// A change event updates the listing without polling.
	fake.SetSessionStatus("vm-app-1", "pr_open")
	fake.PushEvent("vm-app-1")
	waitFor(t, "event-driven update", func() bool {
		return byID(api.call(http.MethodGet, "/sessions", nil).Sessions)["vm-app-1"].Status == "pr_open"
	})

	// The host goes away: its worker is listed as unreachable, never dead.
	// The mirror stops first, so closing the host does not wait on its stream.
	cancel()
	fake.Stop()
	if got := api.call(http.MethodPost, "/worker-hosts/vm/check", nil); got.Host.State != "unreachable" {
		t.Fatalf("the stopped host must be unreachable: %+v", got)
	}
	remote := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)["vm-app-1"]
	if remote.WorkerHost == nil || remote.WorkerHost.State != "unreachable" || remote.IsTerminated || remote.Status != "pr_open" {
		t.Fatalf("a worker on an unreachable host keeps its last status and reads unreachable: %+v", remote)
	}
	if got := api.call(http.MethodGet, "/sessions/vm-app-1", nil); got.Status != http.StatusOK || got.Session.WorkerHost.State != "unreachable" {
		t.Fatalf("get answers from the mirror while the host is away: %+v", got)
	}
	if got := api.call(http.MethodPost, "/sessions/vm-app-1/send", map[string]any{"message": "hi"}); got.Status != http.StatusServiceUnavailable || got.Code != "WORKER_HOST_UNREACHABLE" {
		t.Fatalf("send to an unreachable host: %+v", got)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A worker recorded before host projects carried the host's name can share an
// id with a session on this computer. The local session always wins.
func TestAPINeverForwardsASessionThisComputerRuns(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	legacy := domain.RemoteWorker{Host: "vm", SessionID: "app-1", RemoteProjectID: "app", LocalProjectID: "app", CreatedAt: time.Now()}
	if err := api.registry.AddRemoteWorker(context.Background(), legacy); err != nil {
		t.Fatal(err)
	}

	if got := api.call(http.MethodGet, "/sessions/app-1", nil); got.Status != http.StatusOK || got.Session.WorkerHost != nil {
		t.Fatalf("get must answer with the local session: %+v", got)
	}
	if got := api.call(http.MethodPost, "/sessions/app-1/send", map[string]any{"message": "local"}); got.Status != http.StatusOK || len(api.local.sent) != 1 {
		t.Fatalf("send must reach the local session: %+v %v", got, api.local.sent)
	}
	if len(fake.Sent()) != 0 || len(fake.Actions()) != 0 {
		t.Fatalf("nothing may reach the host: %v %v", fake.Sent(), fake.Actions())
	}
	count := 0
	for _, s := range api.call(http.MethodGet, "/sessions?active=false", nil).Sessions {
		if s.ID == "app-1" {
			count++
		}
	}
	for _, s := range api.call(http.MethodGet, "/sessions", nil).Sessions {
		if s.ID == "app-1" {
			count++
			if s.WorkerHost != nil {
				t.Fatalf("the listing must show the local session: %+v", s)
			}
		}
	}
	if count != 1 {
		t.Fatalf("app-1 must be listed once: %d", count)
	}
}

// A full server refuses a spawn over the API with its own code, naming the
// workers holding the slots, and the worker runs nowhere: not on the server,
// not on this computer (the local session service here has no Spawn).
func TestAPIRefusesASpawnOnAFullServer(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	first := api.spawn()

	got := api.call(http.MethodPost, "/sessions", map[string]any{"projectId": "app", "workerHost": "vm", "displayName": "more", "prompt": "do it"})
	if got.Status != http.StatusConflict || got.Code != "WORKER_HOST_FULL" || !strings.Contains(got.Message, "Server vm is full") {
		t.Fatalf("spawn on a full server = %d %s %q", got.Status, got.Code, got.Message)
	}
	workers, _ := got.Details["workers"].([]any)
	if got.Details["workerLimit"] != float64(3) || len(workers) != 3 {
		t.Fatalf("details = %+v", got.Details)
	}
	ids := map[string]bool{}
	for _, raw := range workers {
		holder, _ := raw.(map[string]any)
		for _, field := range []string{"id", "ageSeconds", "idleSeconds", "hasPr"} {
			if _, ok := holder[field]; !ok {
				t.Fatalf("slot holder %+v lacks %s", holder, field)
			}
		}
		id, _ := holder["id"].(string)
		ids[id] = true
	}
	if !ids["other-1"] || !ids["other-2"] || !ids[first.ID] {
		t.Fatalf("every live worker on the server holds a slot: %v", ids)
	}
	listed := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)
	if len(listed) != 2 {
		t.Fatalf("the refused spawn must leave no session: %+v", listed)
	}
}

// A claim for a remote worker applies this computer's ownership rules first:
// --no-takeover of a PR a live session here owns never reaches the server,
// and a takeover releases it here and names the previous owner.
func TestAPIRemoteClaimRespectsThisComputersPROwner(t *testing.T) {
	fake := workerhost.StartFakeHost(t)
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	api.spawn()
	api.local.prOwner = "app-1"
	pr := "https://github.com/acme/app/pull/145"

	refused := api.call(http.MethodPost, "/sessions/vm-app-1/pr/claim", map[string]any{"pr": pr, "allowTakeover": false})
	if refused.Status != http.StatusConflict || refused.Code != "PR_CLAIMED_BY_ACTIVE_SESSION" {
		t.Fatalf("--no-takeover of a PR owned here: %+v", refused)
	}
	if len(fake.Actions()) != 0 || len(api.local.released) != 0 {
		t.Fatalf("a refused claim must not reach the server or release anything: %v %v", fake.Actions(), api.local.released)
	}

	took := api.call(http.MethodPost, "/sessions/vm-app-1/pr/claim", map[string]any{"pr": pr})
	if took.Status != http.StatusOK || strings.Join(took.TakenOverFrom, ",") != "app-1" {
		t.Fatalf("takeover: %+v", took)
	}
	if got := strings.Join(fake.Actions(), ","); got != "vm-app-1:claim "+pr+" takeover=true" {
		t.Fatalf("host actions = %s", got)
	}
	if got := strings.Join(api.local.released, ","); got != "app-1->vm-app-1 "+pr {
		t.Fatalf("released here = %s, want the PR released from app-1", got)
	}
}
