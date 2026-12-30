package workerhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/clienttz"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	settingssvc "github.com/aoagents/agent-orchestrator/backend/internal/service/settings"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

const (
	testPassword = "pairpass"
	testToken    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testHostID   = "h_remote"
)

// fakeHost is a worker host's API: just the routes this package calls.
type fakeHost struct {
	mu       sync.Mutex
	projects []map[string]string
	spawned  []map[string]any
	sessions []map[string]any
	events   chan string
	// failing makes reads of these sessions answer 500.
	failing     map[string]bool
	sent        []string
	sendReceipt func(map[string]any) (int, map[string]any)
	actions     []string
	// placed lists the calls that carried the worker-placement header.
	placed   []string
	autoPark []string
	handoffs []string
	// pushed lists the handoff settings sent to the account-handoff route;
	// pushFails makes it answer 500.
	pushed    []bool
	pushFails bool
	// limitRecovery advertises that placed workers follow the placing
	// computer's handoff setting.
	limitRecovery  bool
	zones          []string
	reports        []remoteReport
	messages       []RelayMessage
	messageResults map[string]RelayMessageResult
	// delay holds back the answers to the Setup calls (clone, spawn, restore, resume-agent)
	// and to the session listing, to exercise the per-call timeouts.
	delay time.Duration
	// listOnArrival lists a spawned session as soon as its request arrives,
	// before the delay holds the answer back, as a real host writes the
	// worker's row before it runs Setup.
	listOnArrival bool
	capacity      *CapacityReading
	capacityParks int
	spawnArrived  chan struct{}
	spawnHold     chan struct{}
	// The host's health, all good by default.
	githubSignedOut bool
	agentSignedOut  bool
	revoked         bool
	identity        string
	// protocol, when set, is the worker-host protocol the identity probe
	// announces in place of ProtocolVersion; legacy omits it, as a release
	// from before protocol versions does.
	protocol *int
	legacy   bool
	// tokenRefusal, when set, is how the host refuses the account-token
	// exchange whatever password is presented.
	tokenRefusal *RemoteError
	// identityRefusal, when set, is how the host answers the identity probe.
	identityRefusal *RemoteError
	// badCredential makes the account-token exchange answer 200 with a
	// credential this computer must not accept.
	badCredential bool
	// githubFails and readinessFails make those checks answer 500.
	githubFails    bool
	readinessFails bool
	// agentAuth, when set, replaces the installed agent's authentication state.
	agentAuth string
	// agentDiagnostics, when set, are the installed agent's auth check codes.
	agentDiagnostics []string
	// codexAuth, when set, installs Codex with this authentication state.
	codexAuth string
	// signInMethods records each agent sign-in started on the host, signInStatus
	// is what reading it answers (running by default), and probed lists the
	// agents re-checked.
	signInMethods []string
	signInStatus  string
	savedAccounts fakeSavedAccounts
	// models lists each agent's model IDs for its catalog route; noModelRoute
	// answers that route as a server without it does.
	models          map[string][]string
	noModelRoute    bool
	modelRouteFails bool
	sessionAccounts fakeSessionAccounts
	probed          []string
	// identityCalls counts identity probes, one per health check;
	// identityHold, when set, holds each probe until it is closed.
	identityCalls int
	identityHold  chan struct{}
	// reportsStall, when set, holds every report listing until it is closed;
	// reportsAsked receives a value as each listing starts waiting.
	reportsStall chan struct{}
	reportsAsked chan struct{}
	// globalWorkerRules and configs are the host's own settings; rulesFail
	// and configFail make their updates answer 400. calls records each
	// settings update and spawn in order.
	globalWorkerRules string
	configs           map[string]map[string]any
	rulesFail         bool
	configFail        bool
	configTooNew      bool
	calls             []string
	// cloneRefusals makes a clone of these URLs answer 400 GIT_CLONE_FAILED
	// with the given message, as git refusing it; cloneAttempts records the
	// URL of every clone request.
	cloneRefusals map[string]string
	cloneAttempts []string
	// spawnRefusal, when set, is how the host answers a session request.
	spawnRefusal *RemoteError
	// byRequest answers a session request id seen before with the session it
	// made, as a real host does, once dedupe is set; dropReplies closes the
	// connection without an answer for that many requests after making the
	// session. requestLookup answers the request lookup route, keeping ended
	// sessions retentionDays.
	dedupe        bool
	byRequest     map[string]map[string]any
	dropReplies   int
	requestLookup bool
	retentionDays int
	lookups       int
	handling      map[string]bool
	// restoreRefusal, when set, is how the host answers a restore.
	restoreRefusal       *RemoteError
	sessionRouteNotFound bool
	// expired are the sessions the host holds past retention; expireKeep
	// names those whose delete it refuses, with the reason. expireDays records
	// each expiry request's retention, and noExpiry answers that route 404, as
	// a release without it.
	expired          []string
	expireKeep       map[string]string
	expireKeepBranch map[string]string
	expireDays       []int
	noExpiry         bool
	// resets records each project the controller asked the host to remove;
	// unpushed, when set, are the branches the host refuses to lose.
	resets   []string
	unpushed []map[string]any
}

// set changes the fake host's state under its lock.
func (f *fakeHost) set(change func(*fakeHost)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

// wait holds a response back by the configured delay.
func (f *fakeHost) wait() {
	f.mu.Lock()
	delay := f.delay
	f.mu.Unlock()
	time.Sleep(delay)
}

func (f *fakeHost) handler(t *testing.T) http.Handler {
	t.Helper()
	if f.events == nil {
		f.events = make(chan string, 16)
	}
	// Two live workers someone else started on the host.
	f.sessions = []map[string]any{
		{"id": "other-1", "projectId": "other", "kind": "worker", "status": "working", "isTerminated": false},
		{"id": "other-2", "projectId": "other", "kind": "worker", "status": "working", "isTerminated": false},
	}
	mux := http.NewServeMux()
	authed := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			revoked := f.revoked
			f.mu.Unlock()
			if revoked || r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}
	write := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	mux.HandleFunc("GET /api/v1/identity", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		f.identityCalls++
		id, protocol, legacy, refusal, hold := f.identity, f.protocol, f.legacy, f.identityRefusal, f.identityHold
		supportsCapacity := f.capacity != nil
		limitRecovery := f.limitRecovery
		f.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if refusal != nil {
			write(w, refusal.Status, map[string]any{"code": refusal.Code, "message": refusal.Message})
			return
		}
		if id == "" {
			id = testHostID
		}
		identity := map[string]any{"hostId": id, "apiVersion": 1}
		switch {
		case legacy:
		case protocol != nil:
			identity["workerHostProtocol"] = *protocol
		default:
			identity["workerHostProtocol"] = ProtocolVersion
		}
		if supportsCapacity {
			identity["workerHostCapacity"] = 1
		}
		if limitRecovery {
			identity["workerHostLimitRecovery"] = 1
		}
		f.mu.Lock()
		if f.requestLookup {
			identity["workerHostRequestLookup"] = RequestLookupCapability
		}
		f.mu.Unlock()
		write(w, http.StatusOK, identity)
	})
	mux.HandleFunc("GET /api/v1/remote-host/client-requests/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.lookups++
		if !f.requestLookup {
			write(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND"})
			return
		}
		session, ok := f.byRequest[r.PathValue("id")]
		out := map[string]any{"exists": ok, "committed": ok, "retentionDays": f.retentionDays, "inProgress": f.handling[r.PathValue("id")]}
		if ok {
			out["session"] = session
			out["ended"] = session["isTerminated"] == true
		}
		write(w, http.StatusOK, out)
	}))
	mux.HandleFunc("GET "+capacityPath, authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.capacity == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		write(w, http.StatusOK, f.capacity)
	}))
	mux.HandleFunc("POST "+capacityPath+"/park", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.capacityParks++
		write(w, http.StatusOK, struct{}{})
	}))
	mux.HandleFunc("GET /api/v1/github/status", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.githubFails {
			write(w, http.StatusInternalServerError, map[string]any{"code": "INTERNAL", "message": "boom"})
			return
		}
		// Signed in through the gh CLI: no stored token, but a login.
		if f.githubSignedOut {
			write(w, http.StatusOK, map[string]any{"connected": false})
			return
		}
		write(w, http.StatusOK, map[string]any{"connected": false, "login": "octo"})
	}))
	mux.HandleFunc("GET /api/v1/agents/{agent}/models", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.noModelRoute {
			write(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "not found"})
			return
		}
		if f.modelRouteFails {
			write(w, http.StatusInternalServerError, map[string]any{"code": "INTERNAL", "message": "busy"})
			return
		}
		ids, ok := f.models[r.PathValue("agent")]
		if !ok {
			write(w, http.StatusNotFound, map[string]any{"code": "AGENT_NOT_FOUND", "message": "Unknown agent adapter"})
			return
		}
		models := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			models = append(models, map[string]any{"id": id, "label": id})
		}
		write(w, http.StatusOK, map[string]any{"agentId": r.PathValue("agent"), "selectionMode": "catalog", "models": models,
			"customModelEntry": "none", "source": "discovered", "lastSuccessAt": time.Now().UTC()})
	}))
	mux.HandleFunc("POST /api/v1/agents/readiness/ensure", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.readinessFails {
			write(w, http.StatusInternalServerError, map[string]any{"code": "INTERNAL", "message": "boom"})
			return
		}
		claude := "authorized"
		if f.agentSignedOut {
			claude = "unauthorized"
		}
		if f.agentAuth != "" {
			claude = f.agentAuth
		}
		codex := map[string]any{"id": "codex", "installation": map[string]any{"state": "not_installed"}, "authentication": map[string]any{"state": "unknown"}}
		if f.codexAuth != "" {
			codex = map[string]any{"id": "codex", "label": "Codex CLI", "installation": map[string]any{"state": "installed"}, "authentication": map[string]any{"state": f.codexAuth}}
		}
		diagnostics := make([]map[string]any, 0, len(f.agentDiagnostics))
		for _, code := range f.agentDiagnostics {
			diagnostics = append(diagnostics, map[string]any{"method": "provider_validation", "code": code, "source": "credentials-file", "provider": "firstParty"})
		}
		write(w, http.StatusOK, map[string]any{"agents": []map[string]any{
			{"id": "claude-code", "installation": map[string]any{"state": "installed"}, "authentication": map[string]any{"state": claude, "diagnostics": diagnostics}},
			codex,
		}})
	}))
	signInSnapshot := func(agent, status string, printed bool) map[string]any {
		snapshot := map[string]any{"id": "op-1", "agentId": agent, "method": "device_code", "status": status, "expiresAt": time.Now().Add(15 * time.Minute)}
		if status == "running" && printed {
			snapshot["loginUrl"], snapshot["deviceCode"] = "https://auth.openai.com/codex/device", "ABCD-1234"
		}
		return snapshot
	}
	mux.HandleFunc("POST /api/v1/agents/{agent}/auth/operations", authed(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.signInMethods = append(f.signInMethods, r.PathValue("agent")+":"+body.Method)
		write(w, http.StatusAccepted, signInSnapshot(r.PathValue("agent"), "running", false))
	}))
	mux.HandleFunc("GET /api/v1/agents/{agent}/auth/operations/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.savedAccounts.pollUnreachable {
			panic(http.ErrAbortHandler)
		}
		status := f.signInStatus
		if status == "" {
			status = "running"
		}
		write(w, http.StatusOK, signInSnapshot(r.PathValue("agent"), status, true))
	}))
	mux.HandleFunc("DELETE /api/v1/agents/{agent}/auth/operations/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.signInStatus = "cancelled"
		write(w, http.StatusOK, signInSnapshot(r.PathValue("agent"), "cancelled", true))
	}))
	mux.HandleFunc("POST /api/v1/agents/{agent}/probe", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.probed = append(f.probed, r.PathValue("agent"))
		write(w, http.StatusOK, map[string]any{})
	}))
	f.registerSavedAccounts(t, mux, authed, write)
	f.registerSessionAccounts(mux, authed, write)
	mux.HandleFunc("POST /api/v1/remote-host/account-token", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		refusal := f.tokenRefusal
		f.mu.Unlock()
		if refusal != nil {
			write(w, refusal.Status, map[string]any{"code": refusal.Code, "message": refusal.Message})
			return
		}
		// The real host's authenticated listener refuses a wrong password
		// with 401 BAD_PASSWORD before the request reaches the token issuer.
		if r.Header.Get("Authorization") != "Bearer "+testPassword {
			write(w, http.StatusUnauthorized, map[string]any{"code": "BAD_PASSWORD", "message": "missing or invalid connection password"})
			return
		}
		if r.Header.Get("X-AO-Account-ID") != "controller:h_local" {
			write(w, http.StatusForbidden, map[string]any{"code": "REMOTE_HOST_ACCOUNT_TOKEN", "message": "connection password required"})
			return
		}
		f.mu.Lock()
		bad, id := f.badCredential, f.identity
		f.mu.Unlock()
		if id == "" {
			id = testHostID
		}
		if bad {
			write(w, http.StatusOK, map[string]any{"hostId": id, "token": "short"})
			return
		}
		write(w, http.StatusOK, map[string]any{"hostId": id, "token": testToken})
	})
	// The real list returns project summaries, which carry no origin; only the
	// project details do.
	mux.HandleFunc("GET /api/v1/projects", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		summaries := make([]map[string]any, 0, len(f.projects))
		for _, p := range f.projects {
			summaries = append(summaries, map[string]any{"id": p["id"], "name": p["id"], "path": "/home/ao/ao-projects/" + p["id"], "kind": "single_repo"})
		}
		write(w, http.StatusOK, map[string]any{"projects": summaries})
	}))
	mux.HandleFunc("GET /api/v1/projects/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, p := range f.projects {
			if p["id"] == r.PathValue("id") {
				project := map[string]any{"id": p["id"], "repo": p["repo"], "kind": "single_repo"}
				if config := f.configs[p["id"]]; len(config) > 0 {
					project["config"] = config
				}
				if id, err := strconv.ParseInt(p["canonicalRepoId"], 10, 64); err == nil {
					project["canonicalRepoId"] = id
				}
				write(w, http.StatusOK, map[string]any{"status": "ok", "project": project})
				return
			}
		}
		write(w, http.StatusNotFound, map[string]any{"code": "PROJECT_NOT_FOUND", "message": "not found"})
	}))
	mux.HandleFunc("POST /api/v1/projects/clone", authed(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.wait()
		f.mu.Lock()
		defer f.mu.Unlock()
		id, _ := body["projectId"].(string)
		if id == "" {
			id = "remote-proj"
		}
		for _, p := range f.projects {
			if p["id"] == id {
				write(w, http.StatusConflict, map[string]any{"code": "CLONE_DESTINATION_EXISTS", "message": "destination exists"})
				return
			}
		}
		prefix := ""
		if config, ok := body["config"].(map[string]any); ok {
			prefix, _ = config["sessionPrefix"].(string)
		}
		remoteURL, _ := body["remoteUrl"].(string)
		f.cloneAttempts = append(f.cloneAttempts, remoteURL)
		if message, refused := f.cloneRefusals[remoteURL]; refused {
			write(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "code": "GIT_CLONE_FAILED", "message": message})
			return
		}
		parent, _ := body["destinationParent"].(string)
		project := map[string]string{"id": id, "repo": remoteURL, "parent": parent, "sessionPrefix": prefix}
		f.projects = append(f.projects, project)
		write(w, http.StatusCreated, map[string]any{"project": project})
	}))
	mux.HandleFunc("PATCH /api/v1/settings/global-worker-rules", authed(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			GlobalWorkerRules *string `json:"globalWorkerRules"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, "rules")
		if f.rulesFail || body.GlobalWorkerRules == nil {
			write(w, http.StatusBadRequest, map[string]any{"code": "WORKER_RULES_TOO_LARGE", "message": "too large"})
			return
		}
		f.globalWorkerRules = *body.GlobalWorkerRules
		write(w, http.StatusOK, map[string]any{"globalWorkerRules": f.globalWorkerRules})
	}))
	mux.HandleFunc("PUT /api/v1/projects/{id}/config", authed(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Config map[string]any `json:"config"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, "config")
		if f.configFail {
			write(w, http.StatusBadRequest, map[string]any{"code": "INVALID_CONFIG", "message": "agentRulesFile not found"})
			return
		}
		if f.configTooNew {
			write(w, http.StatusBadRequest, map[string]any{"code": "INVALID_JSON", "message": "Invalid JSON body"})
			return
		}
		if f.configs == nil {
			f.configs = map[string]map[string]any{}
		}
		f.configs[r.PathValue("id")] = body.Config
		write(w, http.StatusOK, map[string]any{"project": map[string]any{"id": r.PathValue("id")}})
	}))
	mux.HandleFunc("PUT "+accountHandoffPath, authed(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		fails := f.pushFails
		if !fails {
			f.pushed = append(f.pushed, body.Enabled)
		}
		f.mu.Unlock()
		if fails {
			write(w, http.StatusInternalServerError, map[string]any{"code": "INTERNAL", "message": "failed"})
			return
		}
		write(w, http.StatusOK, map[string]any{"sessions": 1})
	}))
	mux.HandleFunc("POST /api/v1/sessions", authed(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.calls = append(f.calls, "spawn")
		if r.Header.Get(domain.WorkerPlacementHeader) == "1" {
			f.placed = append(f.placed, "spawn")
			f.zones = append(f.zones, r.Header.Get(clienttz.Header))
			f.autoPark = append(f.autoPark, r.Header.Get(domain.WorkerAutoParkIdleHeader))
			f.handoffs = append(f.handoffs, r.Header.Get(domain.WorkerAccountHandoffHeader))
		}
		if refusal := f.spawnRefusal; refusal != nil {
			f.mu.Unlock()
			write(w, refusal.Status, map[string]any{"code": refusal.Code, "message": refusal.Message})
			return
		}
		requestID, _ := body["clientRequestId"].(string)
		if made, ok := f.byRequest[requestID]; ok && f.dedupe && requestID != "" {
			f.mu.Unlock()
			write(w, http.StatusCreated, map[string]any{"session": made})
			return
		}
		early := f.listOnArrival
		f.mu.Unlock()
		if !early {
			f.wait()
		}
		f.mu.Lock()
		f.spawned = append(f.spawned, body)
		session := map[string]any{
			"id": fmt.Sprintf("%v-%d", body["projectId"], len(f.spawned)), "projectId": body["projectId"], "kind": "worker",
			"displayName": body["displayName"], "status": "working", "isTerminated": false, "branch": "feat/x",
			"activity": map[string]any{"state": "active"}, "prs": []any{}, "url": "https://host.example/link",
		}
		f.sessions = append(f.sessions, session)
		if f.dedupe && requestID != "" {
			if f.byRequest == nil {
				f.byRequest = map[string]map[string]any{}
			}
			f.byRequest[requestID] = session
		}
		if f.dropReplies > 0 {
			f.dropReplies--
			f.mu.Unlock()
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		arrived, hold := f.spawnArrived, f.spawnHold
		f.mu.Unlock()
		if hold != nil {
			arrived <- struct{}{}
			<-hold
		}
		if early {
			f.wait()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		write(w, http.StatusCreated, map[string]any{"session": session})
	}))
	mux.HandleFunc("GET /api/v1/sessions", authed(func(w http.ResponseWriter, _ *http.Request) {
		f.wait()
		f.mu.Lock()
		defer f.mu.Unlock()
		live := []map[string]any{}
		for _, session := range f.sessions {
			if session["isTerminated"] != true {
				live = append(live, session)
			}
		}
		write(w, http.StatusOK, map[string]any{"sessions": live})
	}))
	mux.HandleFunc("GET /api/v1/sessions/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		f.wait()
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.sessionRouteNotFound {
			http.NotFound(w, r)
			return
		}
		if f.failing[r.PathValue("id")] {
			write(w, http.StatusInternalServerError, map[string]any{"code": "INTERNAL", "message": "boom"})
			return
		}
		if session := f.session(r.PathValue("id")); session != nil {
			write(w, http.StatusOK, map[string]any{"session": session})
			return
		}
		write(w, http.StatusNotFound, map[string]any{"code": "SESSION_NOT_FOUND", "message": "Unknown session"})
	}))
	mux.HandleFunc("POST /api/v1/sessions/{id}/pr/claim", authed(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			PR            string `json:"pr"`
			AllowTakeover bool   `json:"allowTakeover"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.session(r.PathValue("id")) == nil {
			write(w, http.StatusNotFound, map[string]any{"code": "SESSION_NOT_FOUND", "message": "Unknown session"})
			return
		}
		f.actions = append(f.actions, fmt.Sprintf("%s:claim %s takeover=%t", r.PathValue("id"), body.PR, body.AllowTakeover))
		session := f.session(r.PathValue("id"))
		prs, _ := session["prs"].([]any)
		session["prs"] = append(prs, map[string]any{"url": body.PR, "number": 145, "state": "open"})
		write(w, http.StatusOK, map[string]any{"ok": true, "sessionId": r.PathValue("id"), "prs": []any{}, "branchChanged": true, "takenOverFrom": []any{}})
	}))
	mux.HandleFunc("POST /api/v1/sessions/{id}/{action}", authed(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("action") == "restore" || r.PathValue("action") == "resume-agent" {
			f.wait()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.PathValue("action") == "restore" && f.sessionRouteNotFound {
			http.NotFound(w, r)
			return
		}
		session := f.session(r.PathValue("id"))
		if session == nil {
			write(w, http.StatusNotFound, map[string]any{"code": "SESSION_NOT_FOUND", "message": "Unknown session"})
			return
		}
		f.actions = append(f.actions, r.PathValue("id")+":"+r.PathValue("action"))
		if r.Header.Get(domain.WorkerPlacementHeader) == "1" {
			f.placed = append(f.placed, r.PathValue("action"))
			f.zones = append(f.zones, r.Header.Get(clienttz.Header))
			f.autoPark = append(f.autoPark, r.Header.Get(domain.WorkerAutoParkIdleHeader))
			f.handoffs = append(f.handoffs, r.Header.Get(domain.WorkerAccountHandoffHeader))
		}
		f.calls = append(f.calls, r.PathValue("action"))
		switch r.PathValue("action") {
		case "send":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			message, _ := body["message"].(string)
			if message == "" {
				write(w, http.StatusBadRequest, map[string]any{"code": "MESSAGE_REQUIRED", "message": "Message is required"})
				return
			}
			f.sent = append(f.sent, message)
			if f.sendReceipt != nil {
				status, receipt := f.sendReceipt(body)
				write(w, status, receipt)
				return
			}
			write(w, http.StatusOK, map[string]any{"ok": true, "sessionId": session["id"], "message": message})
		case "kill":
			session["isTerminated"], session["status"] = true, "terminated"
			write(w, http.StatusOK, map[string]any{"ok": true, "sessionId": session["id"]})
		case "restore":
			if refusal := f.restoreRefusal; refusal != nil {
				write(w, refusal.Status, map[string]any{"code": refusal.Code, "message": refusal.Message})
				return
			}
			session["isTerminated"], session["status"] = false, "working"
			write(w, http.StatusOK, map[string]any{"ok": true, "sessionId": session["id"], "restoreMode": "resumed", "session": session})
		case "park":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			session["parked"] = map[string]any{"reason": "manual", "note": body["note"], "wakeAt": body["wakeAt"]}
			session["status"] = "parked"
			write(w, http.StatusOK, map[string]any{"ok": true, "sessionId": session["id"], "session": session})
		case "wake":
			delete(session, "parked")
			session["status"] = "idle"
			write(w, http.StatusOK, map[string]any{"ok": true, "sessionId": session["id"], "session": session})
		default:
			write(w, http.StatusOK, map[string]any{"ok": true})
		}
	}))
	mux.HandleFunc("DELETE /api/v1/remote-host/projects/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		f.resets = append(f.resets, id)
		live := []string{}
		for _, session := range f.sessions {
			if session["projectId"] == id && session["isTerminated"] != true {
				live = append(live, fmt.Sprint(session["id"]))
			}
		}
		if len(live) > 0 {
			write(w, http.StatusConflict, map[string]any{"code": "HOST_PROJECT_HAS_LIVE_SESSIONS", "message": "live", "details": map[string]any{"sessions": live}})
			return
		}
		if len(f.unpushed) > 0 {
			write(w, http.StatusConflict, map[string]any{"code": "HOST_PROJECT_HAS_UNPUSHED_BRANCHES",
				"message": "The copy of project " + id + " has branches with commits that are on no remote, which removing it would lose: feat/x (vm-app-1)",
				"details": map[string]any{"branches": f.unpushed}})
			return
		}
		unregistered := false
		for i, p := range f.projects {
			if p["id"] == id {
				f.projects = append(f.projects[:i], f.projects[i+1:]...)
				unregistered = true
				break
			}
		}
		write(w, http.StatusOK, map[string]any{"projectId": id, "unregistered": unregistered, "removedFolder": unregistered})
	}))
	mux.HandleFunc("POST /api/v1/sessions/expire-delegated", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.noExpiry {
			write(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "Not found"})
			return
		}
		var body struct {
			RetentionDays int `json:"retentionDays"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.expireDays = append(f.expireDays, body.RetentionDays)
		out := []map[string]any{}
		kept := []string{}
		for _, id := range f.expired {
			if reason, keep := f.expireKeep[id]; keep {
				kept = append(kept, id)
				out = append(out, map[string]any{"sessionId": id, "deleted": false, "reason": reason})
				continue
			}
			for i, session := range f.sessions {
				if session["id"] == id {
					f.sessions = append(f.sessions[:i], f.sessions[i+1:]...)
					break
				}
			}
			out = append(out, map[string]any{"sessionId": id, "deleted": true, "reason": f.expireKeepBranch[id]})
		}
		f.expired = kept
		write(w, http.StatusOK, map[string]any{"expired": out})
	}))
	mux.HandleFunc("GET /api/v1/events", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		events := f.events
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "id: 1\nevent: cursor\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case sessionID, ok := <-events:
				if !ok {
					return
				}
				_, _ = fmt.Fprintf(w, "id: 2\nevent: session_updated\ndata: {\"seq\":2,\"sessionId\":%q,\"type\":\"session_updated\"}\n\n", sessionID)
				w.(http.Flusher).Flush()
			}
		}
	}))
	liveRoutes(mux, authed)
	f.switchRoutes(mux, authed)
	mux.HandleFunc("POST "+messageRelayPath, authed(func(w http.ResponseWriter, r *http.Request) {
		var request RelayMessagesRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || r.Header.Get("X-AO-Expected-Host-ID") != testHostID {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if request.Result != nil {
			f.messageResults[request.Result.ID] = *request.Result
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if len(request.WorkerIDs) != 1 || request.WorkerIDs[0] != "vm-app-1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		write(w, http.StatusOK, RelayMessagesResponse{Messages: f.messages})
		f.messages = nil
	}))
	mux.HandleFunc("GET /api/v1/reports", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		stall, asked := f.reportsStall, f.reportsAsked
		f.mu.Unlock()
		if stall != nil {
			select {
			case asked <- struct{}{}:
			default:
			}
			<-stall
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		known := false
		for _, p := range f.projects {
			known = known || p["id"] == r.URL.Query().Get("projectId")
		}
		if !known {
			write(w, http.StatusOK, map[string]any{"reports": []remoteReport{}})
			return
		}
		write(w, http.StatusOK, map[string]any{"reports": f.reports})
	}))
	return mux
}

// session returns the host's session with an id; the caller holds f.mu.
func (f *fakeHost) session(id string) map[string]any {
	for _, session := range f.sessions {
		if session["id"] == id {
			return session
		}
	}
	return nil
}

// fakeProjects knows one local project, "app". Without a path it has no
// folder on this computer, so the unpushed-commit check has nothing to read.
type fakeProjects struct {
	repo, path, defaultBranch string
	config                    *domain.ProjectConfig
	// repoIDs are GitHub's ids for origin URLs, as RepoIdentities resolves them.
	repoIDs map[string]int64
}

func (p fakeProjects) GitHubRepoID(_ context.Context, origin string) int64 { return p.repoIDs[origin] }

func (p fakeProjects) WorkerHostProject(_ context.Context, id string) (LocalProject, error) {
	if id != "app" && id != "app-a" && id != "app-b" {
		return LocalProject{}, apierr.NotFound("PROJECT_NOT_FOUND", "Unknown project")
	}
	local := LocalProject{ID: id, Name: id, Repo: p.repo, Path: p.path, DefaultBranch: p.defaultBranch}
	if p.config != nil {
		local.Config = *p.config
	}
	return local, nil
}

// fakeRules are this computer's global worker rules.
type fakeRules struct {
	mu      sync.Mutex
	rules   string
	enabled bool
	idle    int
	handoff bool
}

func (r *fakeRules) Get(context.Context) (settingssvc.Snapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return settingssvc.Snapshot{GlobalWorkerRules: r.rules, AutoPark: r.enabled, AutoParkIdleMinutes: r.idle, AccountHandoff: r.handoff}, nil
}

func (r *fakeRules) setHandoff(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handoff = on
}

type fakeOrchestrators struct {
	mu        sync.Mutex
	available bool
	delivered []string
}

func (o *fakeOrchestrators) DeliverToOrchestrator(_ context.Context, projectID, message string) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.available {
		return false, nil
	}
	o.delivered = append(o.delivered, projectID+"|"+message)
	return true, nil
}

// newTestService returns a service on a fresh database, paired with nothing,
// and a fake worker host. The last value is the data directory.
func newTestService(t *testing.T, repo string) (*Service, *fakeHost, *fakeOrchestrators, string, string) {
	t.Helper()
	host := &fakeHost{}
	server := httptest.NewServer(host.handler(t))
	t.Cleanup(server.Close)
	orchestrators := &fakeOrchestrators{available: true}
	dataDir := t.TempDir()
	registry, err := sqlite.Open(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	svc := New(Deps{
		Registry: registry, CredentialsPath: filepath.Join(dataDir, "worker-host-credentials.json"), LocalHostID: "h_local",
		Projects: fakeProjects{repo: repo}, Orchestrators: orchestrators, HTTP: server.Client(),
	})
	return svc, host, orchestrators, server.URL, dataDir
}

func apiCode(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

func TestPairStoresScopedTokenNotPassword(t *testing.T) {
	svc, _, _, url, dataDir := newTestService(t, "https://github.com/acme/app.git")
	view, err := svc.Pair(context.Background(), PairInput{Name: "vm", URL: url + "/", Password: testPassword})
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if view.Name != "vm" || view.HostID != testHostID || view.URL != url {
		t.Fatalf("unexpected view: %+v", view)
	}
	credentialsPath := filepath.Join(dataDir, "worker-host-credentials.json")
	raw, err := os.ReadFile(credentialsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), testToken) || strings.Contains(string(raw), testPassword) {
		t.Fatalf("credentials must hold the scoped token and never the password: %s", raw)
	}
	info, err := os.Stat(credentialsPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file mode = %v, want 0600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "worker-host-credentials.json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dataDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), testToken) || strings.Contains(string(data), testPassword) {
			t.Fatalf("%s holds the credential or password", entry.Name())
		}
	}
	hosts, err := svc.List(context.Background())
	if err != nil || len(hosts) != 1 {
		t.Fatalf("List = %+v, %v", hosts, err)
	}
}

func TestPairRejectsBadInput(t *testing.T) {
	svc, _, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	cases := []struct {
		name string
		in   PairInput
		code string
	}{
		{"bad name", PairInput{Name: "Bad Name", URL: url, Password: testPassword}, "WORKER_HOST_NAME_INVALID"},
		{"reserved name", PairInput{Name: "local", URL: url, Password: testPassword}, "WORKER_HOST_NAME_INVALID"},
		{"bad url", PairInput{Name: "vm", URL: "ftp://x", Password: testPassword}, "WORKER_HOST_URL_INVALID"},
		{"no password", PairInput{Name: "vm", URL: url}, "WORKER_HOST_PASSWORD_REQUIRED"},
		{"wrong password", PairInput{Name: "vm", URL: url, Password: "nope"}, "WORKER_HOST_PASSWORD_REJECTED"},
		{"unreachable", PairInput{Name: "vm", URL: "http://127.0.0.1:1", Password: testPassword}, "WORKER_HOST_UNREACHABLE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Pair(context.Background(), tc.in)
			if apiCode(err) != tc.code {
				t.Fatalf("Pair error = %v, want code %s", err, tc.code)
			}
		})
	}
}

// Only the host's wrong-password answer reads as a rejected password; every
// other refusal keeps the host's status, code and reason (#135).
func TestPairMapsHostRefusals(t *testing.T) {
	cases := []struct {
		name       string
		refusal    *RemoteError
		password   string
		kind       apierr.Kind
		code       string
		hostCode   string
		wantInText string
	}{
		{"wrong password", nil, "nope", apierr.KindInvalid, "WORKER_HOST_PASSWORD_REJECTED", "BAD_PASSWORD", "ao remote --show-password"},
		{"401 without a code", &RemoteError{Status: http.StatusUnauthorized}, testPassword, apierr.KindInvalid, "WORKER_HOST_PASSWORD_REJECTED", "", "pairing code"},
		{"password login off", &RemoteError{Status: http.StatusUnauthorized, Code: "DEVICE_CREDENTIAL_REQUIRED", Message: "this host no longer accepts the pairing password; pair this device again"},
			testPassword, apierr.KindUnavailable, "WORKER_HOST_PAIRING_FAILED", "DEVICE_CREDENTIAL_REQUIRED", "401 DEVICE_CREDENTIAL_REQUIRED: this host no longer accepts"},
		{"issuer refused", &RemoteError{Status: http.StatusForbidden, Code: "REMOTE_HOST_ACCOUNT_TOKEN", Message: "connection password required"},
			testPassword, apierr.KindUnavailable, "WORKER_HOST_PAIRING_FAILED", "REMOTE_HOST_ACCOUNT_TOKEN", "403 REMOTE_HOST_ACCOUNT_TOKEN"},
		{"locked out", &RemoteError{Status: http.StatusTooManyRequests, Code: "LOCKED_OUT", Message: "too many failed attempts; try again shortly"},
			testPassword, apierr.KindTooManyRequests, "WORKER_HOST_PAIRING_FAILED", "LOCKED_OUT", "429 LOCKED_OUT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
			host.tokenRefusal = tc.refusal
			_, err := svc.Pair(context.Background(), PairInput{Name: "vm", URL: url, Password: tc.password})
			var api *apierr.Error
			if !errors.As(err, &api) {
				t.Fatalf("Pair error = %v, want an API error", err)
			}
			if api.Kind != tc.kind || api.Code != tc.code || !strings.Contains(api.Message, tc.wantInText) {
				t.Fatalf("Pair error = kind %v code %s %q, want kind %v code %s containing %q", api.Kind, api.Code, api.Message, tc.kind, tc.code, tc.wantInText)
			}
			wantStatus := http.StatusUnauthorized
			if tc.refusal != nil {
				wantStatus = tc.refusal.Status
			}
			if api.Details["hostStatus"] != wantStatus {
				t.Fatalf("details = %v, want hostStatus %d", api.Details, wantStatus)
			}
			if got, _ := api.Details["hostCode"].(string); got != tc.hostCode {
				t.Fatalf("details = %v, want hostCode %q", api.Details, tc.hostCode)
			}
			if hosts, err := svc.List(context.Background()); err != nil || len(hosts) != 0 {
				t.Fatalf("a refused pairing must save nothing: %+v, %v", hosts, err)
			}
		})
	}
}

// A refusal before or after the password is accepted is never reported as
// a rejected password (#135: the host logged account-token 200, yet the
// dialog said the password was rejected).
func TestPairNeverReportsARejectedPasswordOutsideTheExchange(t *testing.T) {
	ctx := context.Background()
	t.Run("identity probe refused", func(t *testing.T) {
		svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
		host.identityRefusal = &RemoteError{Status: http.StatusForbidden, Code: "ORIGIN_FORBIDDEN", Message: "Origin is not allowed to access this daemon"}
		_, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword})
		var api *apierr.Error
		if !errors.As(err, &api) || api.Code != "WORKER_HOST_PAIRING_FAILED" || api.Details["hostStatus"] != http.StatusForbidden ||
			api.Details["hostCode"] != "ORIGIN_FORBIDDEN" || !strings.Contains(api.Message, "403 ORIGIN_FORBIDDEN") {
			t.Fatalf("Pair error = %v (%+v), want WORKER_HOST_PAIRING_FAILED naming the host's 403", err, api)
		}
	})
	t.Run("password accepted, credential then refused", func(t *testing.T) {
		svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
		// The exchange succeeds; every authenticated call after it gets 401.
		host.revoked = true
		view, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword})
		if err != nil {
			t.Fatalf("Pair = %v, want the host saved with the refusal as its state reason", err)
		}
		if view.State == domain.WorkerHostStateConnected || !strings.Contains(view.StateReason, "no longer accepts this computer's credential") {
			t.Fatalf("view = %+v, want a not-connected host that says its credential was refused", view)
		}
	})
	t.Run("password accepted, invalid credential", func(t *testing.T) {
		svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
		host.badCredential = true
		_, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword})
		if apiCode(err) != "WORKER_HOST_PAIRING_FAILED" {
			t.Fatalf("Pair error = %v, want WORKER_HOST_PAIRING_FAILED", err)
		}
	})
}

func TestRemoteTerminalDeliveryReceipt(t *testing.T) {
	for _, harness := range []string{"codex", "claude-code"} {
		t.Run(harness, func(t *testing.T) {
			ctx := t.Context()
			svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
			if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword, WorkerLimit: roomy()}); err != nil {
				t.Fatal(err)
			}
			worker, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: harness})
			if err != nil {
				t.Fatal(err)
			}
			host.mu.Lock()
			host.sendReceipt = func(body map[string]any) (int, map[string]any) {
				if body["clientMessageId"] != "stable-send-1" {
					return http.StatusBadRequest, map[string]any{"code": "WRONG_DELIVERY_ID"}
				}
				if body["message"] == "stuck draft" {
					return http.StatusConflict, map[string]any{"code": "SESSION_DELIVERY_UNCONFIRMED", "message": "check the terminal before resending"}
				}
				return http.StatusOK, map[string]any{"ok": true, "queued": true}
			}
			host.mu.Unlock()
			var queued bool
			in := SendInput{Message: "stuck draft", ClientMessageID: "stable-send-1", Queued: &queued}
			if err := svc.SendRemoteSession(ctx, worker.ID, in); apiCode(err) != "SESSION_DELIVERY_UNCONFIRMED" || queued {
				t.Fatalf("stuck remote send = %v, queued=%v", err, queued)
			}
			in.Message = "accepted by native queue"
			if err := svc.SendRemoteSession(ctx, worker.ID, in); err != nil || !queued {
				t.Fatalf("queued remote send = %v, queued=%v", err, queued)
			}
		})
	}
}

func TestSpawnClonesOnceUnderAHostNamedProjectThenForwardsSessionCalls(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword, WorkerLimit: roomy()}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"vm-app-1", "vm-app-2"} {
		rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", DisplayName: "task", Prompt: "do it", Harness: "claude-code"})
		if err != nil {
			t.Fatalf("spawn %d: %v", i, err)
		}
		if rs.ID != want || rs.Host != "vm" || rs.LocalProjectID != "app" {
			t.Fatalf("unexpected session: %+v", rs)
		}
	}
	if len(host.projects) != 1 {
		t.Fatalf("the project must be cloned once: %+v", host.projects)
	}
	project := host.projects[0]
	if project["id"] != "vm-app" || project["sessionPrefix"] != "vm-app" || project["parent"] != RemoteProjectsDir+"/vm-app" {
		t.Fatalf("the host project must be named after the host: %+v", project)
	}
	first := host.spawned[0]
	if first["projectId"] != "vm-app" || first["kind"] != "worker" || first["prompt"] != "do it" || first["harness"] != "claude-code" {
		t.Fatalf("unexpected spawn request: %+v", first)
	}
	if _, set := first["model"]; set {
		t.Fatalf("empty fields must be omitted: %+v", first)
	}

	if owned, err := svc.OwnsSession(ctx, "vm-app-1"); err != nil || !owned {
		t.Fatalf("a spawned worker must be owned: %v, %v", owned, err)
	}
	if err := svc.SendRemoteSession(ctx, "vm-app-1", SendInput{Message: "hello"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.KillRemoteSession(ctx, "vm-app-1"); err != nil {
		t.Fatal(err)
	}
	if _, mode, err := svc.RestoreRemoteSession(ctx, "vm-app-1", RestoreInput{}); err != nil || mode != "resumed" {
		t.Fatalf("restore: %q, %v", mode, err)
	}
	if got := strings.Join(host.actions, ","); got != "vm-app-1:send,vm-app-1:kill,vm-app-1:restore" || host.sent[0] != "hello" {
		t.Fatalf("forwarded actions = %s, sent = %v", got, host.sent)
	}
	if err := svc.SendRemoteSession(ctx, "vm-app-1", SendInput{}); apiCode(err) != "MESSAGE_REQUIRED" {
		t.Fatalf("the host's refusal must keep its code, got %v", err)
	}

	host.mu.Lock()
	host.sessions = append(host.sessions, map[string]any{"id": "vm-app-99", "projectId": "vm-app", "kind": "worker"})
	host.mu.Unlock()
	if owned, _ := svc.OwnsSession(ctx, "vm-app-99"); owned {
		t.Fatal("a session this daemon did not start on the host must not be owned")
	}
	if err := svc.KillRemoteSession(ctx, "vm-app-99"); apiCode(err) != "SESSION_NOT_FOUND" {
		t.Fatalf("a session this daemon did not start must be refused, got %v", err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "nope", LocalProjectID: "app"}); apiCode(err) != "WORKER_HOST_NOT_FOUND" {
		t.Fatalf("unknown host must be refused, got %v", err)
	}
}

func TestSpawnNeedsOriginRepository(t *testing.T) {
	ctx := context.Background()
	svc, _, _, url, _ := newTestService(t, "")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); apiCode(err) != "WORKER_HOST_PROJECT_HAS_NO_REMOTE" {
		t.Fatalf("got %v", err)
	}
}

func TestRelayDeliversEachOwnedReportOnce(t *testing.T) {
	ctx := context.Background()
	svc, host, orchestrators, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", DisplayName: "task"}); err != nil {
		t.Fatal(err)
	}
	host.reports = []remoteReport{
		{ID: "rpt_1", SessionID: "vm-app-1", State: "needs_input", Note: "which database?"},
		{ID: "rpt_x", SessionID: "someone-elses", State: "done", Note: "not ours"},
	}

	// No orchestrator yet: the report waits.
	orchestrators.available = false
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 0 {
		t.Fatalf("nothing may be delivered without an orchestrator: %v", orchestrators.delivered)
	}

	orchestrators.available = true
	svc.RelayOnce(ctx)
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 1 {
		t.Fatalf("report must be delivered exactly once: %v", orchestrators.delivered)
	}
	got := orchestrators.delivered[0]
	for _, want := range []string{"app|", "vm-app-1 (task)", "worker host vm", "needs_input", "which database?", "ao send --session vm-app-1 --message"} {
		if !strings.Contains(got, want) {
			t.Fatalf("delivered report %q is missing %q", got, want)
		}
	}
}

type recordingWorkerMessageDeliverer struct {
	*fakeOrchestrators
	deliveries chan RelayMessage
}

func (o recordingWorkerMessageDeliverer) DeliverWorkerMessage(_ context.Context, projectID domain.ProjectID, message RelayMessage) error {
	o.deliveries <- message
	if projectID != "app" || message.TargetID != "app-1" {
		return apierr.NotFound("SESSION_NOT_FOUND", "Unknown session on the worker's controller")
	}
	return nil
}

func TestRelayWorkerMessagesThroughPairedHost(t *testing.T) {
	ctx := t.Context()
	svc, host, orchestrators, url, _ := newTestService(t, "https://github.com/acme/app")
	delivered := make(chan RelayMessage, 3)
	svc.orchestrators = recordingWorkerMessageDeliverer{orchestrators, delivered}
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	message := RelayMessage{ID: "sent", WorkerID: "vm-app-1", TargetID: "app-1", Text: "[from vm-app-1] hello"}
	host.set(func(h *fakeHost) {
		h.messages = []RelayMessage{
			message,
			{ID: "unknown", WorkerID: "vm-app-1", TargetID: "absent", Text: "unknown target"},
			{ID: "unowned", WorkerID: "other-1", TargetID: "app-1", Text: "unowned"},
		}
		h.messageResults = map[string]RelayMessageResult{}
	})
	svc.RelayOnce(ctx)
	svc.RelayOnce(ctx)
	close(delivered)
	got := make(map[string]RelayMessage)
	for delivery := range delivered {
		got[delivery.ID] = delivery
	}
	if len(got) != 2 || got["sent"] != message || got["unknown"].TargetID != "absent" {
		t.Fatalf("controller deliveries = %+v", got)
	}
	host.set(func(h *fakeHost) {
		if len(h.messageResults) != 2 || h.messageResults["sent"].ProjectID != "app" || h.messageResults["sent"].Code != "" ||
			h.messageResults["unknown"].Code != "SESSION_NOT_FOUND" || h.messageResults["unknown"].Kind != apierr.KindNotFound {
			t.Fatalf("host delivery results = %+v", h.messageResults)
		}
	})
}

// Regression: the host lists every report a project ever had, so the relay's
// memory must never forget one the host still returns, however many there are.
func TestRelayNeverRedeliversPastManyReports(t *testing.T) {
	ctx := context.Background()
	svc, host, orchestrators, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	const total = 2500 // above the old 2000-id cap
	reports := make([]remoteReport, 0, total)
	for i := 0; i < total; i++ {
		reports = append(reports, remoteReport{ID: fmt.Sprintf("rpt_%04d", i), SessionID: "vm-app-1", State: "checkpoint"})
	}
	host.mu.Lock()
	host.reports = reports
	host.mu.Unlock()
	orchestrators.available = true

	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != total {
		t.Fatalf("first pass delivered %d reports, want %d", len(orchestrators.delivered), total)
	}
	svc.RelayOnce(ctx)
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != total {
		t.Fatalf("later passes re-delivered %d old reports", len(orchestrators.delivered)-total)
	}

	// Memory follows the host's listing: reports the host no longer lists are
	// forgotten, so it stays bounded.
	host.mu.Lock()
	host.reports = reports[total-3:]
	host.mu.Unlock()
	svc.RelayOnce(ctx)
	ids, err := svc.registry.ListRelayedWorkerHostReports(ctx, "vm")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(ids); got != 3 {
		t.Fatalf("relayed memory holds %d ids, want the 3 the host still lists", got)
	}
	if len(orchestrators.delivered) != total {
		t.Fatalf("pruning re-delivered %d reports", len(orchestrators.delivered)-total)
	}
}

// Two local projects can be clones of the same origin. Each gets its own host
// project, and each report must reach the project its worker was spawned for.
func TestRelayRoutesReportsByWorkersLocalProject(t *testing.T) {
	ctx := context.Background()
	svc, host, orchestrators, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword, WorkerLimit: roomy()}); err != nil {
		t.Fatal(err)
	}
	a, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app-a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app-b"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a.ID, "vm-app-a-") || !strings.HasPrefix(b.ID, "vm-app-b-") || len(host.projects) != 2 {
		t.Fatalf("each local project must get its own host project: %s %s %+v", a.ID, b.ID, host.projects)
	}
	host.mu.Lock()
	host.reports = []remoteReport{
		{ID: "rpt_b", SessionID: b.ID, State: "done", Note: "from b"},
		{ID: "rpt_a", SessionID: a.ID, State: "done", Note: "from a"},
	}
	host.mu.Unlock()

	svc.RelayOnce(ctx)
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 2 {
		t.Fatalf("each report must be delivered exactly once: %v", orchestrators.delivered)
	}
	for _, got := range orchestrators.delivered {
		project, message, _ := strings.Cut(got, "|")
		if want := "from " + strings.TrimPrefix(project, "app-"); !strings.Contains(message, want) {
			t.Fatalf("project %s got %q, want the report %q", project, message, want)
		}
	}
}

func TestRemoveForgetsHost(t *testing.T) {
	ctx := context.Background()
	svc, _, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, "vm", false); err != nil {
		t.Fatal(err)
	}
	if hosts, _ := svc.List(ctx); len(hosts) != 0 {
		t.Fatalf("host must be gone: %+v", hosts)
	}
	if err := svc.Remove(ctx, "vm", false); apiCode(err) != "WORKER_HOST_NOT_FOUND" {
		t.Fatalf("got %v", err)
	}
}

// After the host is forgotten and paired again, the host's project for the
// same repository (here over SSH while the local origin is HTTPS) is reused
// rather than cloned a second time, which the host would refuse. A host
// project of that name for another repository is refused.
func TestSpawnReusesTheHostNamedProject(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/Acme/app")
	host.projects = []map[string]string{
		{"id": "app", "repo": "https://github.com/acme/app"},
		{"id": "vm-app", "repo": "git@github.com:acme/app.git"},
	}
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword, WorkerLimit: roomy()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("spawn must reuse the host's project: %v", err)
	}
	if len(host.projects) != 2 || host.spawned[0]["projectId"] != "vm-app" {
		t.Fatalf("worker must run in vm-app without a clone: %+v %+v", host.projects, host.spawned)
	}
	svc.projects = fakeProjects{repo: "https://github.com/acme/other"}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); apiCode(err) != "WORKER_HOST_PROJECT_MISMATCH" {
		t.Fatalf("a project re-registered for another repository must not reuse the linked clone, got %v", err)
	}

	other, otherHost, _, otherURL, _ := newTestService(t, "https://github.com/acme/app")
	otherHost.projects = []map[string]string{{"id": "vm-app", "repo": "https://github.com/acme/different"}}
	if _, err := other.Pair(ctx, PairInput{Name: "vm", URL: otherURL, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := other.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); apiCode(err) != "WORKER_HOST_PROJECT_MISMATCH" {
		t.Fatalf("a host project of the same name for another repository must be refused, got %v", err)
	}
}

// Regression: clone, spawn, restore and resume-agent start an agent on the host and must
// not be cut off by the short per-call timeout that bounds other calls.
func TestSetupCallsAreNotBoundByRequestTimeout(t *testing.T) {
	saved := requestTimeout
	requestTimeout = 100 * time.Millisecond
	t.Cleanup(func() { requestTimeout = saved })

	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	host.delay = 400 * time.Millisecond
	host.mu.Unlock()

	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("a slow clone and spawn must finish: %v", err)
	}
	if _, _, err := svc.RestoreRemoteSession(ctx, "vm-app-1", RestoreInput{}); err != nil {
		t.Fatalf("a slow restore must finish: %v", err)
	}
	if _, _, err := svc.UpdateRemoteSession(ctx, "vm-app-1", http.MethodPost, "resume-agent", struct{}{}); err != nil {
		t.Fatalf("a slow forwarded resume-agent must finish: %v", err)
	}
	// A short call stays bounded.
	if err := svc.KillRemoteSession(ctx, "vm-app-1"); err != nil {
		t.Fatalf("kill is not slowed by the fake: %v", err)
	}
	savedLive := liveReadTimeout
	liveReadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { liveReadTimeout = savedLive })
	rs, err := svc.GetRemoteSession(ctx, "vm-app-1")
	if err != nil || rs.HostState != domain.WorkerHostStateUnreachable {
		t.Fatalf("a read slower than its bound must answer from the mirror as unreachable: %+v, %v", rs, err)
	}
}

// Regression: the host returns a project's whole report history in one
// response. Past the response cap it must still be read in full, so a new
// report at the end is relayed.
func TestRelayReadsReportHistoryPastResponseCap(t *testing.T) {
	ctx := context.Background()
	svc, host, orchestrators, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	note := strings.Repeat("x", 512)
	var history []remoteReport
	for i := 0; len(history)*(len(note)+100) < 2*maxResponseBytes; i++ {
		history = append(history, remoteReport{ID: fmt.Sprintf("old_%06d", i), SessionID: "someone-elses", State: "checkpoint", Note: note})
	}
	history = append(history, remoteReport{ID: "rpt_new", SessionID: "vm-app-1", State: "done", Note: "finished"})
	if raw, _ := json.Marshal(map[string]any{"reports": history}); len(raw) <= maxResponseBytes {
		t.Fatalf("history is %d bytes, want more than the %d-byte cap", len(raw), maxResponseBytes)
	}
	host.mu.Lock()
	host.reports = history
	host.mu.Unlock()

	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 1 || !strings.Contains(orchestrators.delivered[0], "finished") {
		t.Fatalf("the new report must be relayed once past the cap: %d delivered", len(orchestrators.delivered))
	}
	svc.RelayOnce(ctx)
	if len(orchestrators.delivered) != 1 {
		t.Fatalf("a later pass re-delivered: %d delivered", len(orchestrators.delivered))
	}
}

func TestSameRepo(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://github.com/acme/app", "https://github.com/acme/app.git", true},
		{"https://github.com/Acme/App/", "https://github.com/acme/app", true},
		{"git@github.com:acme/app.git", "https://github.com/acme/app", true},
		{"ssh://git@github.com/acme/app.git", "https://github.com/acme/app", true},
		{"ssh://git@github.com:22/acme/app", "git@github.com:acme/app", true},
		{"https://user:token@github.com/acme/app", "https://github.com/acme/app", true},
		{"https://github.com/acme/app", "https://github.com/acme/other", false},
		{"https://github.com/acme/app", "https://gitlab.com/acme/app", false},
		{"git@github.com:acme/app.git", "git@github.com:other/app.git", false},
		{"https://github.com:443/acme/app", "git@github.com:acme/app", true},
		// Two services on one host name, told apart only by their ports.
		{"https://git.internal:3000/team/app.git", "https://git.internal:4000/team/app.git", false},
		{"https://git.internal:3000/team/app", "https://git.internal/team/app", false},
		{"ssh://git@git.internal:2222/team/app", "git@git.internal:team/app", false},
		{"https://git.internal:3000/team/app", "https://git.internal:3000/team/app.git", true},
		{"", "", false},
	} {
		if got := sameRepo(tc.a, tc.b); got != tc.want {
			t.Errorf("sameRepo(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// hostConfig returns a copy of the host project's config as JSON-decoded values.
func hostConfig(t *testing.T, host *fakeHost, projectID string) map[string]any {
	t.Helper()
	host.mu.Lock()
	defer host.mu.Unlock()
	raw, err := json.Marshal(host.configs[projectID])
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRemoteWorkersFollowThisComputersRulesAndProjectSettings(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	rules := &fakeRules{rules: "Mac global rules"}
	svc.workerRules = rules
	local := domain.ProjectConfig{
		AgentRules: "Mac project rules",
		Worker: domain.RoleOverride{Harness: domain.HarnessCodex, AgentConfig: domain.AgentConfig{
			Model: "gpt-5", Effort: "high", Permissions: domain.PermissionModeAcceptEdits,
		}},
		Env:                   map[string]string{"API_TOKEN": "mac-secret-value"},
		PostCreate:            []string{"./install-secrets.sh"},
		DefaultPipeline:       &domain.PipelineSelection{Mode: domain.PipelineModeWorkflow, WorkflowID: "review"},
		TrustPipelineCommands: true,
	}
	svc.projects = fakeProjects{repo: "https://github.com/acme/app.git", config: &local}
	host.set(func(h *fakeHost) {
		h.globalWorkerRules = "server global rules"
		h.configs = map[string]map[string]any{"vm-app": {
			"agentRules": "server rules", "agentRulesFile": "SERVER.md", "workersRequestReview": true,
			"env": map[string]any{"HOST_ONLY": "1"}, "sessionPrefix": "vm-app",
		}}
	})
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword, WorkerLimit: roomy()}); err != nil {
		t.Fatal(err)
	}
	keep := false
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{
		Host: "vm", LocalProjectID: "app", Prompt: "do it", TrackerProvider: "gitlab", IssueID: "42",
		TerminateOnPRMerge: &keep, FastMode: true, AutoCompactWindow: "500k",
	}); err != nil {
		t.Fatal(err)
	}

	host.mu.Lock()
	calls, globalRules, spawned := strings.Join(host.calls, ","), host.globalWorkerRules, host.spawned[0]
	host.mu.Unlock()
	if calls != "rules,config,spawn" {
		t.Fatalf("the host must have this computer's rules before the spawn, calls = %s", calls)
	}
	if globalRules != "Mac global rules" {
		t.Fatalf("host global worker rules = %q", globalRules)
	}
	config := hostConfig(t, host, "vm-app")
	worker, _ := config["worker"].(map[string]any)
	agentConfig, _ := worker["agentConfig"].(map[string]any)
	if config["agentRules"] != "Mac project rules" || worker["agent"] != "codex" || agentConfig["model"] != "gpt-5" || agentConfig["permissions"] != "accept-edits" {
		t.Fatalf("the host project must take this computer's worker settings: %+v", config)
	}
	if _, set := config["agentRulesFile"]; set {
		t.Fatalf("a setting this computer leaves unset must be cleared on the host: %+v", config)
	}
	if _, set := config["workersRequestReview"]; set {
		t.Fatalf("a setting this computer leaves unset must be cleared on the host: %+v", config)
	}
	if env, _ := config["env"].(map[string]any); len(env) != 1 || env["HOST_ONLY"] != "1" || config["sessionPrefix"] != "vm-app" {
		t.Fatalf("the host's own env and session prefix must stay: %+v", config)
	}
	for _, key := range []string{"postCreate", "defaultPipeline", "trustPipelineCommands"} {
		if _, set := config[key]; set {
			t.Fatalf("%s must never be copied to the host: %+v", key, config)
		}
	}
	if raw, _ := json.Marshal(config); strings.Contains(string(raw), "mac-secret-value") {
		t.Fatalf("a secret reached the host: %s", raw)
	}
	pipeline, _ := spawned["pipeline"].(map[string]any)
	if spawned["trackerProvider"] != "gitlab" || spawned["terminateOnPrMerge"] != false || spawned["fastMode"] != true ||
		spawned["autoCompactWindow"] != "500k" || pipeline["mode"] != "normal_worker" {
		t.Fatalf("the spawn's own settings must reach the host: %+v", spawned)
	}

	// Values edited on the server and a change on this computer: the next
	// spawn and a revival both put this computer's values back.
	host.set(func(h *fakeHost) {
		h.globalWorkerRules = "edited on the server"
		h.configs["vm-app"]["agentRules"] = "edited on the server"
		h.calls = nil
	})
	rules.rules = "Mac global rules v2"
	local.AgentRules = "Mac project rules v2"
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	if got := hostConfig(t, host, "vm-app")["agentRules"]; got != "Mac project rules v2" || host.globalWorkerRules != "Mac global rules v2" {
		t.Fatalf("the next spawn must carry this computer's change: rules %q, project rules %v", host.globalWorkerRules, got)
	}
	if err := svc.KillRemoteSession(ctx, "vm-app-1"); err != nil {
		t.Fatal(err)
	}
	host.set(func(h *fakeHost) {
		h.globalWorkerRules = "edited again"
		h.configs["vm-app"]["agentRules"] = "edited again"
		h.calls = nil
	})
	if _, _, err := svc.RestoreRemoteSession(ctx, "vm-app-1", RestoreInput{}); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	calls, globalRules = strings.Join(host.calls, ","), host.globalWorkerRules
	host.mu.Unlock()
	if calls != "rules,config,restore" || globalRules != "Mac global rules v2" || hostConfig(t, host, "vm-app")["agentRules"] != "Mac project rules v2" {
		t.Fatalf("a revival must follow this computer's rules: calls %s, rules %q", calls, globalRules)
	}

	host.set(func(h *fakeHost) { h.calls = nil })
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(host.calls, ","); got != "rules,spawn" {
		t.Fatalf("a host project already in line is not rewritten, calls = %s", got)
	}
}

func TestRemoteSpawnRefusedWhenHostRejectsRules(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		fail       func(*fakeHost)
	}{
		{"global worker rules", "WORKER_HOST_RULES_SYNC_FAILED", func(h *fakeHost) { h.rulesFail = true }},
		{"project settings", "WORKER_HOST_RULES_SYNC_FAILED", func(h *fakeHost) { h.configFail = true }},
		{"settings the host's release does not know", "WORKER_HOST_NEEDS_UPDATE", func(h *fakeHost) { h.configTooNew = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
			if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword, WorkerLimit: roomy()}); err != nil {
				t.Fatal(err)
			}
			host.set(tc.fail)
			_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
			if apiCode(err) != tc.code || !strings.Contains(apiMessage(err), "Server vm ") {
				t.Fatalf("spawn error = %v, want %s", err, tc.code)
			}
			host.mu.Lock()
			spawned := len(host.spawned)
			host.mu.Unlock()
			if spawned != 0 {
				t.Fatal("no worker may start with stale rules")
			}
			if workers, err := svc.LiveRemoteWorkers(ctx, "vm"); err != nil || len(workers) != 0 {
				t.Fatalf("a refused spawn must record no worker: %+v, %v", workers, err)
			}
		})
	}
}

// A server that fails one health check and answers on the next is not gone:
// forget checks again before deciding.
func TestForgetChecksAgainBeforeCallingAServerGone(t *testing.T) {
	ctx := context.Background()
	svc, fake, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	delay := forgetRecheckDelay
	forgetRecheckDelay = 300 * time.Millisecond
	t.Cleanup(func() { forgetRecheckDelay = delay })
	fake.set(func(h *fakeHost) { h.identity = "h_someone_else" })
	go func() {
		time.Sleep(100 * time.Millisecond)
		fake.set(func(h *fakeHost) { h.identity = testHostID })
	}()
	if err := svc.Remove(ctx, "vm", true); apiCode(err) != "WORKER_HOST_REACHABLE" {
		t.Fatalf("a server back on the second check must not be forgotten: %v", err)
	}
	if hosts, _ := svc.List(ctx); len(hosts) != 1 {
		t.Fatalf("the server must be kept: %+v", hosts)
	}
}

func TestRemoteSpawnAndRestoreSayTheWorkerIsPlacedByAController(t *testing.T) {
	svc, host, _, _ := pairedWithClone(t)
	svc.userTimeZone = func(context.Context) string { return "America/Edmonton" }
	rules := &fakeRules{enabled: true, idle: 15}
	svc.workerRules = rules
	ctx := context.Background()
	spawned, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if err != nil {
		t.Fatal(err)
	}
	rules.enabled = false
	if _, _, err := svc.RestoreRemoteSession(ctx, spawned.ID, RestoreInput{}); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if strings.Join(host.placed, ",") != "spawn,restore" {
		t.Fatalf("calls with the placement header = %q, want spawn and restore", host.placed)
	}
	if strings.Join(host.zones, ",") != "America/Edmonton,America/Edmonton" {
		t.Fatalf("time zones sent = %q, want the user's zone on spawn and restore", host.zones)
	}
	if got := strings.Join(host.autoPark, ","); got != "15,0" {
		t.Fatalf("auto-park idle minutes sent on spawn and restore = %q, want 15,0", got)
	}
}

// pairedWithKilledWorker pairs the fake host as "vm" and leaves one killed
// worker on it, returning its id.
func pairedWithKilledWorker(t *testing.T) (*Service, *fakeHost, string) {
	t.Helper()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	ctx := context.Background()
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.KillRemoteSession(ctx, rs.ID); err != nil {
		t.Fatal(err)
	}
	return svc, host, rs.ID
}

func refusal(t *testing.T, err error, code string, wants ...string) *apierr.Error {
	t.Helper()
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
	for _, want := range wants {
		if !strings.Contains(api.Message, want) {
			t.Fatalf("message %q lacks %q", api.Message, want)
		}
	}
	return api
}

func TestRevivalPastRetentionIsRefusedAndTheWorkerDeleted(t *testing.T) {
	svc, host, id := pairedWithKilledWorker(t)
	ctx := context.Background()
	if _, err := svc.UpdateSettings(ctx, "vm", SettingsChange{RetentionDays: intPtr(7)}); err != nil {
		t.Fatal(err)
	}
	host.set(func(f *fakeHost) { f.expired = []string{id} })

	_, _, err := svc.RestoreRemoteSession(ctx, id, RestoreInput{})
	api := refusal(t, err, "WORKER_HOST_SESSION_EXPIRED", "no longer available", "more than 7 days", "server vm")
	if api.Kind != apierr.KindNotFound || api.Details["deleted"] != true {
		t.Fatalf("refusal = %+v", api)
	}
	host.mu.Lock()
	days, actions, left := host.expireDays, strings.Join(host.actions, ","), host.session(id)
	host.mu.Unlock()
	if len(days) != 1 || days[0] != 7 {
		t.Fatalf("the host must be asked to expire with its retention period: %v", days)
	}
	if strings.Contains(actions, "restore") || left != nil {
		t.Fatalf("an expired worker is deleted and never restored: actions %s, left %v", actions, left)
	}
	// Once deleted it stays refused, and a get says why.
	_, _, err = svc.RestoreRemoteSession(ctx, id, RestoreInput{})
	refusal(t, err, "WORKER_HOST_SESSION_GONE", "no longer available")
	_, err = svc.GetRemoteSession(ctx, id)
	refusal(t, err, "SESSION_NOT_FOUND", "no longer available", "kept there for 7 days")
	if listed, err := svc.ListRemoteSessions(ctx, RemoteListFilter{Active: boolPtr(false)}); err != nil || len(listed) != 0 {
		t.Fatalf("a deleted worker is not listed: %+v, %v", listed, err)
	}
}

func TestRevivalPastRetentionIsRefusedWhileTheHostKeepsTheWorker(t *testing.T) {
	svc, host, id := pairedWithKilledWorker(t)
	ctx := context.Background()
	host.set(func(f *fakeHost) {
		f.expired = []string{id}
		f.expireKeep = map[string]string{id: "the worktree has uncommitted changes"}
	})
	_, _, err := svc.RestoreRemoteSession(ctx, id, RestoreInput{})
	if api := refusal(t, err, "WORKER_HOST_SESSION_EXPIRED", "30 days", "the worktree has uncommitted changes"); api.Details["deleted"] != false {
		t.Fatalf("refusal = %+v", api)
	}
	if worker, _, _ := svc.registry.(MirrorStore).GetMirroredRemoteWorker(ctx, id); worker.Mirror.Gone {
		t.Fatal("a worker the host still keeps is not marked gone")
	}
}

func TestRevivalPastRetentionNamesTheBranchTheHostKept(t *testing.T) {
	svc, host, id := pairedWithKilledWorker(t)
	host.set(func(f *fakeHost) {
		f.expired = []string{id}
		f.expireKeepBranch = map[string]string{id: "branch feat/worker kept: could not check it for commits on no remote"}
	})
	_, _, err := svc.RestoreRemoteSession(context.Background(), id, RestoreInput{})
	api := refusal(t, err, "WORKER_HOST_SESSION_EXPIRED", "branch feat/worker kept", "could not check")
	if api.Details["deleted"] != true || strings.Contains(api.Message, "branch are no longer kept") {
		t.Fatalf("refusal = %+v", api)
	}
}

func TestRevivalWithinRetentionOnAHostWithoutExpiry(t *testing.T) {
	svc, host, id := pairedWithKilledWorker(t)
	host.set(func(f *fakeHost) { f.noExpiry = true })
	if _, mode, err := svc.RestoreRemoteSession(context.Background(), id, RestoreInput{}); err != nil || mode != "resumed" {
		t.Fatalf("a host without the expiry route still restores: %q, %v", mode, err)
	}
}

func TestRetentionSweepDeletesExpiredWorkersOncePerInterval(t *testing.T) {
	svc, host, id := pairedWithKilledWorker(t)
	ctx := context.Background()
	host.set(func(f *fakeHost) { f.expired = []string{id} })
	svc.sweepRetention(ctx, "vm")
	svc.sweepRetention(ctx, "vm")
	host.mu.Lock()
	days, left := len(host.expireDays), host.session(id)
	host.mu.Unlock()
	if days != 1 || left != nil {
		t.Fatalf("one sweep per interval deletes the worker: %d sweeps, left %v", days, left)
	}
	if worker, _, _ := svc.registry.(MirrorStore).GetMirroredRemoteWorker(ctx, id); !worker.Mirror.Gone {
		t.Fatal("a deleted worker is marked gone")
	}
}

func TestRestoreOfAWorkerOnARemovedServerSaysSo(t *testing.T) {
	svc, _, id := pairedWithKilledWorker(t)
	ctx := context.Background()
	if err := svc.Remove(ctx, "vm", false); err != nil {
		t.Fatal(err)
	}
	if owned, err := svc.OwnsSession(ctx, id); err != nil || !owned {
		t.Fatalf("a removed server's worker is still answered for: %v, %v", owned, err)
	}
	_, _, err := svc.RestoreRemoteSession(ctx, id, RestoreInput{})
	refusal(t, err, "WORKER_HOST_REMOVED", "server vm", "removed")
	if owned, _ := svc.OwnsSession(ctx, "vm-app-99"); owned {
		t.Fatal("an unknown id is not owned")
	}
}
func boolPtr(v bool) *bool { return &v }

func TestRestoreOfAWorkerTheHostLostMeanwhileIsRefusedAsGone(t *testing.T) {
	svc, host, id := pairedWithKilledWorker(t)
	ctx := context.Background()
	host.set(func(f *fakeHost) {
		f.noExpiry = true
		for i, session := range f.sessions {
			if session["id"] == id {
				f.sessions = append(f.sessions[:i], f.sessions[i+1:]...)
				break
			}
		}
	})
	_, _, err := svc.RestoreRemoteSession(ctx, id, RestoreInput{})
	refusal(t, err, "WORKER_HOST_SESSION_GONE", "no longer available")
	if worker, _, _ := svc.registry.(MirrorStore).GetMirroredRemoteWorker(ctx, id); !worker.Mirror.Gone {
		t.Fatal("a worker the host no longer has is marked gone")
	}
}

func TestRestoreCanRetryAfterProxyNotFound(t *testing.T) {
	svc, host, id := pairedWithKilledWorker(t)
	ctx := context.Background()
	host.set(func(f *fakeHost) { f.sessionRouteNotFound = true })
	_, err := svc.GetRemoteSession(ctx, id)
	refusal(t, err, "WORKER_HOST_REQUEST_FAILED")
	_, _, err = svc.RestoreRemoteSession(ctx, id, RestoreInput{})
	refusal(t, err, "WORKER_HOST_REQUEST_FAILED")
	worker, found, err := svc.registry.(MirrorStore).GetMirroredRemoteWorker(ctx, id)
	if err != nil || !found || worker.Mirror.Gone {
		t.Fatalf("a proxy 404 must leave the worker restorable: %+v, %v, %v", worker.Mirror, found, err)
	}
	host.set(func(f *fakeHost) { f.sessionRouteNotFound = false })
	if _, mode, err := svc.RestoreRemoteSession(ctx, id, RestoreInput{}); err != nil || mode != "resumed" {
		t.Fatalf("restore after the proxy recovered = %q, %v", mode, err)
	}
}

// A server that follows the placing computer's handoff setting is sent it on
// spawn and restore; an older one is sent nothing and keeps its own.
func TestRemoteSpawnAndRestoreSendTheHandoffSettingToServersThatFollowIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		follows bool
		want    string
	}{
		{name: "a server that follows it", follows: true, want: "1,0"},
		{name: "an older server", follows: false, want: ","},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, host, _, _ := pairedWithClone(t)
			host.set(func(h *fakeHost) { h.limitRecovery = tc.follows })
			rules := &fakeRules{handoff: true}
			svc.workerRules = rules
			ctx := context.Background()
			spawned, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
			if err != nil {
				t.Fatal(err)
			}
			rules.handoff = false
			if _, _, err := svc.RestoreRemoteSession(ctx, spawned.ID, RestoreInput{}); err != nil {
				t.Fatal(err)
			}
			host.mu.Lock()
			defer host.mu.Unlock()
			if got := strings.Join(host.handoffs, ","); got != tc.want {
				t.Fatalf("handoff settings sent on spawn and restore = %q, want %q", got, tc.want)
			}
		})
	}
}

// A server that follows this computer's handoff setting takes it at its
// check, once, and again when the setting changes; one whose send failed is
// sent it at the next check. An older server is shown as needing an update
// and is sent nothing.
func TestServersTakeTheHandoffSettingAtTheirCheckAndWhenItChanges(t *testing.T) {
	svc, host, _, _ := pairedWithClone(t)
	rules := &fakeRules{handoff: true}
	svc.workerRules = rules
	ctx := context.Background()
	pushed := func() []bool {
		host.mu.Lock()
		defer host.mu.Unlock()
		return slices.Clone(host.pushed)
	}

	view, err := svc.Check(ctx, "vm")
	if err != nil {
		t.Fatal(err)
	}
	if view.AccountHandoff != HandoffNeedsUpdate || len(pushed()) != 0 {
		t.Fatalf("older server: %q, pushed %v; want needs_update and nothing sent", view.AccountHandoff, pushed())
	}

	host.set(func(h *fakeHost) { h.limitRecovery = true })
	if view, err = svc.Check(ctx, "vm"); err != nil || view.AccountHandoff != HandoffFollows || !slices.Equal(pushed(), []bool{true}) {
		t.Fatalf("first check: %q %v, pushed %v; want it sent once", view.AccountHandoff, err, pushed())
	}
	if _, err = svc.Check(ctx, "vm"); err != nil || !slices.Equal(pushed(), []bool{true}) {
		t.Fatalf("second check sent it again: %v %v", pushed(), err)
	}

	rules.handoff = false
	if views, _ := svc.List(ctx); len(views) != 1 || views[0].AccountHandoff != HandoffPending {
		t.Fatalf("after the change, before the push: %+v", views)
	}
	svc.PushAccountHandoff(ctx)
	if !slices.Equal(pushed(), []bool{true, false}) {
		t.Fatalf("after the change: pushed %v, want the new value", pushed())
	}

	rules.handoff = true
	host.set(func(h *fakeHost) { h.pushFails = true })
	svc.PushAccountHandoff(ctx)
	if view, _ = svc.Check(ctx, "vm"); view.AccountHandoff != HandoffPending {
		t.Fatalf("failed send: %q, want pending", view.AccountHandoff)
	}
	host.set(func(h *fakeHost) { h.pushFails = false })
	if view, _ = svc.Check(ctx, "vm"); view.AccountHandoff != HandoffFollows || !slices.Equal(pushed(), []bool{true, false, true}) {
		t.Fatalf("next check: %q, pushed %v; want it sent then", view.AccountHandoff, pushed())
	}
}

// A setting changed while a spawn is open can reach the server before the new
// worker exists; once the spawn returns, the server is sent the current
// setting again, also when the spawn's outcome is unknown.
func TestASettingChangedDuringASpawnIsSentAgainAfterIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost bool
	}{
		{name: "spawn returns"},
		{name: "outcome unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, host, _, _ := pairedWithClone(t)
			arrived, hold := make(chan struct{}), make(chan struct{})
			host.set(func(h *fakeHost) { h.limitRecovery, h.spawnArrived, h.spawnHold = true, arrived, hold })
			rules := &fakeRules{handoff: true}
			svc.workerRules = rules
			ctx := context.Background()
			if _, err := svc.Check(ctx, "vm"); err != nil {
				t.Fatal(err)
			}
			spawnCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := svc.SpawnRemoteSession(spawnCtx, SpawnInput{Host: "vm", LocalProjectID: "app"})
				done <- err
			}()
			<-arrived
			rules.setHandoff(false)
			svc.PushAccountHandoff(ctx)
			if tc.lost {
				cancel()
				if err := <-done; err == nil {
					t.Fatal("a spawn whose reply was lost returned no error")
				}
				close(hold)
			} else {
				close(hold)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			host.mu.Lock()
			defer host.mu.Unlock()
			if got := host.pushed; !slices.Equal(got, []bool{true, false, false}) {
				t.Fatalf("pushed %v, want the off sent again after the spawn", got)
			}
		})
	}
}

// A server removed and paired again is sent the setting at its next check,
// with no state left from before.
func TestARePairedServerIsSentTheSettingAgain(t *testing.T) {
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	host.set(func(h *fakeHost) { h.limitRecovery = true })
	svc.workerRules = &fakeRules{handoff: true}
	ctx := context.Background()
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, "vm", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.handoffs.get("vm"); ok {
		t.Fatal("a removed server kept its handoff state")
	}
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if !slices.Equal(host.pushed, []bool{true, true}) {
		t.Fatalf("pushed %v, want it sent again after pairing", host.pushed)
	}
}

// Sends to one server are held in order by its own lock, so a server that
// stalls a send does not hold up another's.
func TestEachServerHasItsOwnHandoffSendLock(t *testing.T) {
	var h handoffSyncs
	stalled := h.sendLock("vm")
	stalled.Lock()
	defer stalled.Unlock()
	if h.sendLock("vm") != stalled {
		t.Fatal("one server got two send locks")
	}
	other := h.sendLock("box")
	if !other.TryLock() {
		t.Fatal("a stalled server held up another server's send")
	}
	other.Unlock()
	h.forget("vm")
	if h.sendLock("vm") != stalled {
		t.Fatal("forgetting a server dropped the lock an in-flight send holds")
	}
}
