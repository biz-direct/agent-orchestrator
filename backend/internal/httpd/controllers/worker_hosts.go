package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// WorkerHostService is the controller-facing worker-host contract.
type WorkerHostService interface {
	SetDefaultCodexAccount(ctx context.Context, name, selector string) error
	RemoveCodexAccount(ctx context.Context, name, selector string) error
	CodexAccounts(ctx context.Context, name string, refresh bool) ([]workerhost.CodexAccountView, error)
	StartAccountAdd(context.Context, string, string) (workerhost.AccountAddView, error)
	AccountAdd(context.Context, string, string, bool) (workerhost.AccountAddView, error)
	Pair(context.Context, workerhost.PairInput) (workerhost.HostView, error)
	List(context.Context) ([]workerhost.HostView, error)
	Get(context.Context, string) (workerhost.HostView, error)
	UpdateSettings(context.Context, string, workerhost.SettingsChange) (workerhost.HostView, error)
	Refresh(context.Context, string) (workerhost.HostView, error)
	RefreshAll(context.Context) ([]workerhost.HostView, error)
	Remove(ctx context.Context, name string, forget bool) error
	StartUpdate(context.Context, string, workerhost.UpdateInput) (workerhost.HostView, error)
	AutoUpdateDefaultOn(context.Context) (bool, error)
	SetAutoUpdateDefault(context.Context, bool) error
	ResetProject(ctx context.Context, name, projectID string) (workerhost.ProjectResetView, error)
	StartAgentSignIn(ctx context.Context, name, agent string) (workerhost.AgentSignInView, error)
	AgentSignIn(ctx context.Context, name, agent, operationID string) (workerhost.AgentSignInView, error)
	CancelAgentSignIn(ctx context.Context, name, agent, operationID string) (workerhost.AgentSignInView, error)
}

// WorkerHostNameParam is the {name} path parameter of the worker-host routes.
type WorkerHostNameParam struct {
	Name string `path:"name" description:"Name this computer saved the worker host under."`
}

// WorkerHostProjectParam is the {projectId} path parameter of a worker host's
// project routes.
type WorkerHostProjectParam struct {
	ProjectID string `path:"projectId" description:"This computer's project id; the server's copy is <name>-<projectId>."`
}

// WorkerHostProjectReset is what resetting a server's copy of a
// project did.
type WorkerHostProjectReset struct {
	Host          string   `json:"host"`
	ProjectID     string   `json:"projectId"`
	HostProjectID string   `json:"hostProjectId" description:"The server's project id, <host>-<projectId>."`
	Unregistered  bool     `json:"unregistered" description:"The server had the project registered and removed it."`
	RemovedFolder bool     `json:"removedFolder" description:"The server deleted its clone folder."`
	EndedWorkers  []string `json:"endedWorkers,omitempty" description:"This computer's ended workers of the project there, now gone: they can no longer be restored."`
}

// WorkerHostAgentParam is the {agent} path parameter of a worker host's
// sign-in routes.
type WorkerHostAgentParam struct {
	Agent string `path:"agent" description:"The coding agent to sign in on the server. Only codex is supported."`
}

// WorkerHostSignInParam is the {operationId} path parameter of a sign-in.
type WorkerHostSignInParam struct {
	OperationID string `path:"operationId" description:"The sign-in's id, from startWorkerHostAgentSignIn."`
}

// WorkerHostAgentSignIn is a server's own sign-in to a coding agent, started
// from this computer. The sign-in is created on the server; only its link and
// one-time device code are returned.
type WorkerHostAgentSignIn struct {
	ID         string          `json:"id"`
	Host       string          `json:"host"`
	AgentID    string          `json:"agentId"`
	Status     string          `json:"status" enum:"running,succeeded,failed,cancelled,timed_out"`
	LoginURL   string          `json:"loginUrl,omitempty" description:"Open this page in a browser on this computer to approve the sign-in."`
	DeviceCode string          `json:"deviceCode,omitempty" description:"The one-time code to enter on that page."`
	ExpiresAt  time.Time       `json:"expiresAt"`
	Server     *WorkerHostView `json:"server,omitempty" description:"The server as re-checked once the sign-in succeeded."`
}

// RemoveWorkerHostQuery is the query string of DELETE /api/v1/worker-hosts/{name}.
type RemoveWorkerHostQuery struct {
	Forget bool `query:"forget,omitempty" description:"Forget a server that cannot be reached now, with its live workers: they are dropped from this computer and anything still running on that machine is left as is. Refused with WORKER_HOST_REACHABLE while the server answers."`
}

// WorkerHostView is a paired worker host with its settings and last known
// state. Its credential is never returned.
type WorkerHostView struct {
	Name              string                      `json:"name"`
	URL               string                      `json:"url" description:"LAN address the host's authenticated listener answers on."`
	HostID            string                      `json:"hostId" description:"Identity the host proved at pairing; every call is pinned to it."`
	AddedAt           time.Time                   `json:"addedAt"`
	State             string                      `json:"state" enum:"unknown,connected,unreachable,needs_sign_in,needs_update" description:"Last observed state. needs_sign_in means GitHub or a coding agent is not signed in on the host; signIns says which. needs_update means the host speaks a worker-host protocol this computer does not support: it takes no new workers until updated."`
	StateReason       string                      `json:"stateReason,omitempty" description:"Why the host is not connected, in words for the user."`
	LiveWorkers       int                         `json:"liveWorkers" description:"Live worker sessions on the host, whoever started them, counted as the worker limit counts them: from the newest listing, refreshed after each spawn, restore and stop from this computer and at each health check."`
	CheckedAt         *time.Time                  `json:"checkedAt,omitempty" description:"When the state was last checked."`
	WorkerLimit       int                         `json:"workerLimit" description:"Most live workers the host may run. This computer's setting for the host, its only source: changed only by pairing with a limit or a settings change; the host keeps none."`
	LimitMode         string                      `json:"limitMode,omitempty" enum:"fixed,auto"`
	AutoLimit         *domain.WorkerHostAutoLimit `json:"autoLimit,omitempty"`
	SupportsAutoLimit bool                        `json:"supportsAutoLimit,omitempty"`
	AccountHandoff    string                      `json:"accountHandoff,omitempty" enum:"follows,pending,needs_update" description:"Whether the host's workers follow this computer's usage-limit account handoff setting: follows (it has the current one), pending (sent again at the next check), needs_update (its release follows only its own setting). Absent before the first check."`
	Capacity          *workerhost.CapacityView    `json:"capacity,omitempty"`
	RetentionDays     int                         `json:"retentionDays" description:"Days a destroyed worker's conversation and branch are kept on the host."`
	IdleNoticeMinutes int                         `json:"idleNoticeMinutes" description:"Minutes a worker with no PR may stay idle before the orchestrator is told."`
	ProtocolVersion   int                         `json:"protocolVersion" description:"Worker-host protocol the host last announced; 0 for a release from before protocol versions."`
	UpdateCommand     string                      `json:"updateCommand,omitempty" description:"Only when state is needs_update and the host is on an older protocol than this computer: the command to run on the host to install this computer's release. A host on a newer protocol gets none; update this computer instead."`
	Version           string                      `json:"version,omitempty" description:"The release the host last reported; absent until it is checked, or for an unversioned build."`
	UpdateAvailable   bool                        `json:"updateAvailable" description:"This computer can update the host to its own release (POST /api/v1/worker-hosts/{name}/update): the host runs an older release or an older worker-host protocol."`
	Update            *WorkerHostUpdateView       `json:"update,omitempty" description:"The last update this computer started on the host since this daemon started."`
	AutoUpdate        string                      `json:"autoUpdate" enum:"default,on,off" description:"The host's own choice to be kept on this computer's release: default follows GET /api/v1/worker-host-settings autoUpdate."`
	AutoUpdateStatus  *WorkerHostAutoUpdate       `json:"autoUpdateStatus,omitempty" description:"Where keeping the host on this computer's release stands, since this daemon started; absent while it is not kept updated or nothing was checked yet."`
	LastUpdatedAt     *time.Time                  `json:"lastUpdatedAt,omitempty" description:"When the host's last successful update from this computer finished."`
	LastUpdatedTo     string                      `json:"lastUpdatedTo,omitempty" description:"The release that update installed."`
	SignIns           []WorkerHostSignIn          `json:"signIns,omitempty" description:"The sign-ins the last check observed on the host: GitHub, then each coding agent installed there. Absent until a check reached them since this daemon started, or when the host could not be checked."`
	Projects          []string                    `json:"projects,omitempty" description:"This computer's projects linked to a copy on the host; POST /api/v1/worker-hosts/{name}/projects/{projectId}/reset removes a copy, and the project's next spawn there clones it again."`
}

// WorkerHostAutoUpdate is where keeping a worker host on this computer's
// release stands.
type WorkerHostAutoUpdate struct {
	State         string     `json:"state" enum:"current,waiting,retrying,newer,blocked" description:"current: the host runs this computer's release. waiting: an update is due but would interrupt a session mid-turn, would stop sessions on restart, or the host is not answering. retrying: the last update failed and is tried again at nextAttemptAt. newer: the host runs a newer release and is never downgraded; update this computer. blocked: nothing is tried until this computer's release changes: it is a development build, its release is not published with a server package, or the host cannot be updated to it from here."`
	Message       string     `json:"message,omitempty" description:"Why, in words for the user."`
	Failures      int        `json:"failures,omitempty" description:"Updates to this release that failed in a row."`
	NextAttemptAt *time.Time `json:"nextAttemptAt,omitempty"`
}

// WorkerHostSettingsView is the settings every worker host shares.
type WorkerHostSettingsView struct {
	AutoUpdate bool `json:"autoUpdate" description:"Keep every server whose own choice is default on this computer's release. Off until switched on."`
}

// UpdateWorkerHostSettingsRequest changes the settings every worker host
// shares. An omitted field keeps its value.
type UpdateWorkerHostSettingsRequest struct {
	AutoUpdate *bool `json:"autoUpdate,omitempty"`
}

// WorkerHostSignIn is one sign-in a worker needs on a worker host.
type WorkerHostSignIn struct {
	ID    string `json:"id" description:"github, or the coding agent's id such as claude-code."`
	Label string `json:"label" description:"The sign-in's name for the user, such as GitHub or Claude Code."`
	State string `json:"state" enum:"signed_in,signed_out,unknown" description:"unknown: the check failed or the host could not tell."`
	Fix   string `json:"fix,omitempty" description:"The command to run on the host to sign in, when one is known."`
}

// WorkerHostUpdateView is the last update this computer started on a worker
// host and how it went.
type WorkerHostUpdateView struct {
	State      string     `json:"state" enum:"updating,succeeded,failed"`
	From       string     `json:"from,omitempty" description:"The release the host ran when the update started."`
	To         string     `json:"to" description:"The release being installed."`
	Path       string     `json:"path" enum:"endpoint,bootstrap" description:"endpoint: the host's own update route. bootstrap: a host from before that route, started through a shell terminal on the paired channel."`
	Automatic  bool       `json:"automatic,omitempty" description:"This computer started the update on its own to keep the host on its release."`
	Message    string     `json:"message,omitempty" description:"The step under way, or why the update failed."`
	LogTail    []string   `json:"logTail,omitempty" description:"The host's last update log lines."`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// UpdateWorkerHostReleaseRequest is the optional body of POST
// /api/v1/worker-hosts/{name}/update.
type UpdateWorkerHostReleaseRequest struct {
	Version string `json:"version,omitempty" maxLength:"64" description:"The release of this fork to install, such as 0.3.3. Omitted installs this computer's own release."`
	Force   bool   `json:"force,omitempty" description:"Reinstall the release the host runs, allow an older one, and restart a host whose restart would stop its sessions."`
}

// UpdateWorkerHostRequest changes some of a worker host's settings. An
// omitted field keeps its value.
type UpdateWorkerHostRequest struct {
	LimitMode         string                      `json:"limitMode,omitempty" enum:"fixed,auto"`
	AutoLimit         *workerhost.AutoLimitChange `json:"autoLimit,omitempty"`
	WorkerLimit       *int                        `json:"workerLimit,omitempty" minimum:"1" maximum:"64"`
	RetentionDays     *int                        `json:"retentionDays,omitempty" minimum:"1" maximum:"3650"`
	IdleNoticeMinutes *int                        `json:"idleNoticeMinutes,omitempty" minimum:"1" maximum:"10080"`
	AutoUpdate        *string                     `json:"autoUpdate,omitempty" enum:"default,on,off" description:"Keep this server on this computer's release: on, off, or default to follow the global setting."`
}

// ListWorkerHostsResponse lists the paired worker hosts.
type ListWorkerHostsResponse struct {
	Hosts []WorkerHostView `json:"hosts"`
}

// PairWorkerHostRequest pairs this computer with a worker host. Password is the
// connection password the host prints with `ao remote --show-password`; it is
// exchanged for a scoped credential and not stored.
type PairWorkerHostRequest struct {
	Name     string `json:"name" minLength:"1" maxLength:"32"`
	URL      string `json:"url" minLength:"1" maxLength:"2048" description:"The host's LAN address and port, such as 192.168.1.20:3011 or http://192.168.1.20:3011."`
	Password string `json:"password" minLength:"1" maxLength:"256"`
	// WorkerLimit is the host's worker limit; omitted, a new host gets 3 and a
	// paired one keeps its own.
	WorkerLimit *int `json:"workerLimit,omitempty" minimum:"1" maximum:"64"`
}

// WorkerHostResponse wraps one paired worker host.
type WorkerHostResponse struct {
	Host WorkerHostView `json:"host"`
}

// WorkerHostsController owns the /worker-hosts routes. They are loopback-only:
// the LAN listener blocks the whole prefix.
type WorkerHostsController struct{ Svc WorkerHostService }

// Register mounts the worker-host routes on r.
func (c *WorkerHostsController) Register(r chi.Router) {
	r.Get("/worker-hosts", c.list)
	r.Post("/worker-hosts", c.pair)
	r.Get("/worker-hosts/{name}", c.get)
	r.Patch("/worker-hosts/{name}", c.update)
	r.Post("/worker-hosts/refresh", c.refreshAll)
	r.Post("/worker-hosts/{name}/refresh", c.refresh)
	// check is the older name of refresh.
	r.Post("/worker-hosts/{name}/check", c.refresh)
	r.Post("/worker-hosts/{name}/update", c.startUpdate)
	r.Post("/worker-hosts/{name}/projects/{projectId}/reset", c.resetProject)
	r.Get("/worker-hosts/{name}/accounts", c.codexAccounts)
	r.Post("/worker-hosts/{name}/accounts/{accountId}/default", c.changeCodexAccount)
	r.Delete("/worker-hosts/{name}/accounts/{accountId}", c.changeCodexAccount)
	r.Post("/worker-hosts/{name}/accounts/add", c.startAccountAdd)
	r.Get("/worker-hosts/{name}/accounts/add/{operationId}", c.accountAdd)
	r.Delete("/worker-hosts/{name}/accounts/add/{operationId}", c.accountAdd)
	r.Post("/worker-hosts/{name}/agents/{agent}/sign-in", c.startAgentSignIn)
	r.Get("/worker-hosts/{name}/agents/{agent}/sign-in/{operationId}", c.agentSignIn)
	r.Delete("/worker-hosts/{name}/agents/{agent}/sign-in/{operationId}", c.agentSignIn)
	r.Delete("/worker-hosts/{name}", c.remove)
	r.Get("/worker-host-settings", c.settings)
	r.Patch("/worker-host-settings", c.updateSharedSettings)
}

func (c *WorkerHostsController) settings(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "GET", "/api/v1/worker-host-settings") {
		return
	}
	on, err := c.Svc.AutoUpdateDefaultOn(r.Context())
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostSettingsView{AutoUpdate: on})
}

func (c *WorkerHostsController) updateSharedSettings(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "PATCH", "/api/v1/worker-host-settings") {
		return
	}
	var req UpdateWorkerHostSettingsRequest
	if !decodeWorkerHostBody(w, r, &req) {
		return
	}
	if req.AutoUpdate != nil {
		if err := c.Svc.SetAutoUpdateDefault(r.Context(), *req.AutoUpdate); err != nil {
			envelope.WriteError(w, r, err)
			return
		}
	}
	c.settings(w, r)
}

func (c *WorkerHostsController) unavailable(w http.ResponseWriter, r *http.Request, method, path string) bool {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, method, path)
		return true
	}
	return false
}

func decodeWorkerHostBody(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return false
	}
	return true
}

func workerHostView(h workerhost.HostView) WorkerHostView {
	return WorkerHostView{
		Name: h.Name, URL: h.URL, HostID: h.HostID, AddedAt: h.AddedAt,
		State: string(h.State), StateReason: h.StateReason, LiveWorkers: h.LiveWorkers, CheckedAt: h.CheckedAt,
		WorkerLimit: h.WorkerLimit, LimitMode: h.LimitMode, AutoLimit: h.AutoLimit, SupportsAutoLimit: h.SupportsAutoLimit, AccountHandoff: h.AccountHandoff, Capacity: h.Capacity, RetentionDays: h.RetentionDays, IdleNoticeMinutes: h.IdleNoticeMinutes,
		ProtocolVersion: h.ProtocolVersion, UpdateCommand: h.UpdateCommand,
		Version: h.Version, UpdateAvailable: h.UpdateAvailable, Update: workerHostUpdateView(h.Update),
		AutoUpdate: h.AutoUpdate, AutoUpdateStatus: workerHostAutoUpdate(h.AutoUpdateStatus),
		LastUpdatedAt: h.LastUpdatedAt, LastUpdatedTo: h.LastUpdatedTo,
		SignIns: workerHostSignIns(h.SignIns), Projects: h.Projects,
	}
}

func workerHostAutoUpdate(a *workerhost.AutoUpdateView) *WorkerHostAutoUpdate {
	if a == nil {
		return nil
	}
	return &WorkerHostAutoUpdate{State: a.State, Message: a.Message, Failures: a.Failures, NextAttemptAt: a.NextAttemptAt}
}

func workerHostSignIns(signIns []workerhost.SignIn) []WorkerHostSignIn {
	if len(signIns) == 0 {
		return nil
	}
	out := make([]WorkerHostSignIn, len(signIns))
	for i, signIn := range signIns {
		out[i] = WorkerHostSignIn{ID: signIn.ID, Label: signIn.Label, State: signIn.State, Fix: signIn.Fix}
	}
	return out
}

func workerHostUpdateView(u *workerhost.UpdateView) *WorkerHostUpdateView {
	if u == nil {
		return nil
	}
	return &WorkerHostUpdateView{
		State: u.State, From: u.From, To: u.To, Path: u.Path, Automatic: u.Automatic, Message: u.Message, LogTail: u.LogTail,
		StartedAt: u.StartedAt, FinishedAt: u.FinishedAt,
	}
}

func (c *WorkerHostsController) list(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "GET", "/api/v1/worker-hosts") {
		return
	}
	hosts, err := c.Svc.List(r.Context())
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	response := ListWorkerHostsResponse{Hosts: make([]WorkerHostView, len(hosts))}
	for i, host := range hosts {
		response.Hosts[i] = workerHostView(host)
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

func (c *WorkerHostsController) pair(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts") {
		return
	}
	var req PairWorkerHostRequest
	if !decodeWorkerHostBody(w, r, &req) {
		return
	}
	host, err := c.Svc.Pair(r.Context(), workerhost.PairInput{Name: req.Name, URL: req.URL, Password: req.Password, WorkerLimit: req.WorkerLimit})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, WorkerHostResponse{Host: workerHostView(host)})
}

func (c *WorkerHostsController) get(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "GET", "/api/v1/worker-hosts/{name}") {
		return
	}
	host, err := c.Svc.Get(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostResponse{Host: workerHostView(host)})
}

func (c *WorkerHostsController) update(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "PATCH", "/api/v1/worker-hosts/{name}") {
		return
	}
	var req UpdateWorkerHostRequest
	if !decodeWorkerHostBody(w, r, &req) {
		return
	}
	host, err := c.Svc.UpdateSettings(r.Context(), chi.URLParam(r, "name"), workerhost.SettingsChange{
		WorkerLimit: req.WorkerLimit, LimitMode: req.LimitMode, AutoLimit: req.AutoLimit, RetentionDays: req.RetentionDays, IdleNoticeMinutes: req.IdleNoticeMinutes, AutoUpdate: req.AutoUpdate,
	})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostResponse{Host: workerHostView(host)})
}

// refresh re-runs one host's full check now; concurrent refreshes share one
// check and one within a few seconds of the last returns its result.
func (c *WorkerHostsController) refresh(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/{name}/refresh") {
		return
	}
	host, err := c.Svc.Refresh(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostResponse{Host: workerHostView(host)})
}

func (c *WorkerHostsController) refreshAll(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/refresh") {
		return
	}
	hosts, err := c.Svc.RefreshAll(r.Context())
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	response := ListWorkerHostsResponse{Hosts: make([]WorkerHostView, len(hosts))}
	for i, host := range hosts {
		response.Hosts[i] = workerHostView(host)
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

// startUpdate tells the host to update itself; the update then runs there and
// GET /api/v1/worker-hosts/{name} reports it.
func (c *WorkerHostsController) startUpdate(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/{name}/update") {
		return
	}
	var req UpdateWorkerHostReleaseRequest
	if r.ContentLength != 0 && !decodeWorkerHostBody(w, r, &req) {
		return
	}
	host, err := c.Svc.StartUpdate(r.Context(), chi.URLParam(r, "name"), workerhost.UpdateInput{Version: req.Version, Force: req.Force})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusAccepted, WorkerHostResponse{Host: workerHostView(host)})
}

// resetProject removes the server's copy of a project, so the next spawn there
// clones the project's current origin.
func (c *WorkerHostsController) resetProject(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/{name}/projects/{projectId}/reset") {
		return
	}
	reset, err := c.Svc.ResetProject(r.Context(), chi.URLParam(r, "name"), chi.URLParam(r, "projectId"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostProjectReset(reset))
}

func (c *WorkerHostsController) startAgentSignIn(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/{name}/agents/{agent}/sign-in") {
		return
	}
	signIn, err := c.Svc.StartAgentSignIn(r.Context(), chi.URLParam(r, "name"), chi.URLParam(r, "agent"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusAccepted, workerHostAgentSignIn(signIn))
}

func (c *WorkerHostsController) agentSignIn(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if c.unavailable(w, r, r.Method, "/api/v1/worker-hosts/{name}/agents/{agent}/sign-in/{operationId}") {
		return
	}
	read := c.Svc.AgentSignIn
	if r.Method == http.MethodDelete {
		read = c.Svc.CancelAgentSignIn
	}
	signIn, err := read(r.Context(), chi.URLParam(r, "name"), chi.URLParam(r, "agent"), chi.URLParam(r, "operationId"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, workerHostAgentSignIn(signIn))
}

func workerHostAgentSignIn(s workerhost.AgentSignInView) WorkerHostAgentSignIn {
	out := WorkerHostAgentSignIn{
		ID: s.ID, Host: s.Host, AgentID: s.AgentID, Status: s.Status,
		LoginURL: s.LoginURL, DeviceCode: s.DeviceCode, ExpiresAt: s.ExpiresAt,
	}
	if s.Server != nil {
		server := workerHostView(*s.Server)
		out.Server = &server
	}
	return out
}

func (c *WorkerHostsController) remove(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "DELETE", "/api/v1/worker-hosts/{name}") {
		return
	}
	if err := c.Svc.Remove(r.Context(), chi.URLParam(r, "name"), r.URL.Query().Get("forget") == "true"); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *WorkerHostsController) codexAccounts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if c.unavailable(w, r, http.MethodGet, "/api/v1/worker-hosts/{name}/accounts") {
		return
	}
	accounts, err := c.Svc.CodexAccounts(r.Context(), chi.URLParam(r, "name"), r.URL.Query().Get("refresh") == "true")
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostCodexAccountsResponse{Accounts: accounts})
}

func (c *WorkerHostsController) startAccountAdd(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if c.unavailable(w, r, http.MethodPost, "/api/v1/worker-hosts/{name}/accounts/add") {
		return
	}
	var in StartWorkerHostAccountAddRequest
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	op, err := c.Svc.StartAccountAdd(r.Context(), chi.URLParam(r, "name"), in.Account)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusAccepted, op)
}

func (c *WorkerHostsController) accountAdd(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if c.unavailable(w, r, r.Method, "/api/v1/worker-hosts/{name}/accounts/add/{operationId}") {
		return
	}
	op, err := c.Svc.AccountAdd(r.Context(), chi.URLParam(r, "name"), chi.URLParam(r, "operationId"), r.Method == http.MethodDelete)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, op)
}
