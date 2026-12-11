package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// WorkerHostService is the controller-facing worker-host contract.
type WorkerHostService interface {
	Pair(context.Context, workerhost.PairInput) (workerhost.HostView, error)
	List(context.Context) ([]workerhost.HostView, error)
	Get(context.Context, string) (workerhost.HostView, error)
	UpdateSettings(context.Context, string, workerhost.SettingsChange) (workerhost.HostView, error)
	Check(context.Context, string) (workerhost.HostView, error)
	Remove(context.Context, string) error
	Spawn(context.Context, workerhost.SpawnInput) (workerhost.SessionView, error)
	Sessions(context.Context, string) ([]workerhost.SessionView, error)
	Send(ctx context.Context, host, sessionID, message string) error
	Kill(ctx context.Context, host, sessionID string) error
	Restore(ctx context.Context, host, sessionID string) error
}

// WorkerHostNameParam is the {name} path parameter of the worker-host routes.
type WorkerHostNameParam struct {
	Name string `path:"name" description:"Name this computer saved the worker host under."`
}

// WorkerHostSessionParam addresses one session on a worker host.
type WorkerHostSessionParam struct {
	Name      string `path:"name" description:"Name this computer saved the worker host under."`
	SessionID string `path:"sessionId" description:"Session id on the worker host."`
}

// WorkerHostView is a paired worker host with its settings and last known
// state. Its credential is never returned.
type WorkerHostView struct {
	Name              string     `json:"name"`
	URL               string     `json:"url" description:"LAN address the host's authenticated listener answers on."`
	HostID            string     `json:"hostId" description:"Identity the host proved at pairing; every call is pinned to it."`
	AddedAt           time.Time  `json:"addedAt"`
	State             string     `json:"state" enum:"unknown,connected,unreachable,needs_sign_in,needs_update" description:"Last observed state. needs_sign_in means GitHub or a coding agent is not signed in on the host. needs_update means the host speaks a worker-host protocol this computer does not support: it takes no new workers until updated."`
	StateReason       string     `json:"stateReason,omitempty" description:"Why the host is not connected, in words for the user."`
	LiveWorkers       int        `json:"liveWorkers" description:"Live worker sessions on the host, whoever started them."`
	CheckedAt         *time.Time `json:"checkedAt,omitempty" description:"When the state was last checked."`
	WorkerLimit       int        `json:"workerLimit" description:"Most live workers the host may run."`
	RetentionDays     int        `json:"retentionDays" description:"Days a destroyed worker's conversation and branch are kept on the host."`
	IdleNoticeMinutes int        `json:"idleNoticeMinutes" description:"Minutes a worker with no PR may stay idle before the orchestrator is told."`
	ProtocolVersion   int        `json:"protocolVersion" description:"Worker-host protocol the host last announced; 0 for a release from before protocol versions."`
	UpdateCommand     string     `json:"updateCommand,omitempty" description:"Only when state is needs_update and the host is on an older protocol than this computer: the command to run on the host to install this computer's release. A host on a newer protocol gets none; update this computer instead."`
}

// UpdateWorkerHostRequest changes some of a worker host's settings. An
// omitted field keeps its value.
type UpdateWorkerHostRequest struct {
	WorkerLimit       *int `json:"workerLimit,omitempty" minimum:"1" maximum:"64"`
	RetentionDays     *int `json:"retentionDays,omitempty" minimum:"1" maximum:"3650"`
	IdleNoticeMinutes *int `json:"idleNoticeMinutes,omitempty" minimum:"1" maximum:"10080"`
}

// ListWorkerHostsResponse lists the paired worker hosts.
type ListWorkerHostsResponse struct {
	Hosts []WorkerHostView `json:"hosts"`
}

// PairWorkerHostRequest pairs this computer with a worker host. Password is the
// connection password the host prints with `ao remote-host status`; it is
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

// SpawnWorkerHostSessionRequest starts a worker on a worker host for a local
// project. The worker branches from the project's origin repository.
type SpawnWorkerHostSessionRequest struct {
	ProjectID   string `json:"projectId" minLength:"1"`
	DisplayName string `json:"displayName,omitempty" maxLength:"100"`
	Prompt      string `json:"prompt,omitempty" maxLength:"16384"`
	Harness     string `json:"harness,omitempty" maxLength:"64"`
	Model       string `json:"model,omitempty" maxLength:"256"`
	Mode        string `json:"mode,omitempty" enum:"chat,tui"`
	Branch      string `json:"branch,omitempty" maxLength:"255"`
}

// WorkerHostSessionView is a worker session as its host reports it.
type WorkerHostSessionView struct {
	Host        string `json:"host"`
	ID          string `json:"id"`
	ProjectID   string `json:"projectId"`
	DisplayName string `json:"displayName,omitempty"`
	Status      string `json:"status,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Harness     string `json:"harness,omitempty"`
}

// WorkerHostSessionResponse wraps one worker-host session.
type WorkerHostSessionResponse struct {
	Session WorkerHostSessionView `json:"session"`
}

// ListWorkerHostSessionsResponse lists the sessions this computer started on a
// worker host.
type ListWorkerHostSessionsResponse struct {
	Sessions []WorkerHostSessionView `json:"sessions"`
}

// SendWorkerHostMessageRequest is a message for a worker on a worker host.
type SendWorkerHostMessageRequest struct {
	Message string `json:"message" minLength:"1" maxLength:"16384"`
}

// WorkerHostActionResponse acknowledges a forwarded session action.
type WorkerHostActionResponse struct {
	OK bool `json:"ok"`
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
	r.Post("/worker-hosts/{name}/check", c.check)
	r.Delete("/worker-hosts/{name}", c.remove)
	r.Get("/worker-hosts/{name}/sessions", c.sessions)
	r.Post("/worker-hosts/{name}/sessions", c.spawn)
	r.Post("/worker-hosts/{name}/sessions/{sessionId}/send", c.send)
	r.Post("/worker-hosts/{name}/sessions/{sessionId}/kill", c.kill)
	r.Post("/worker-hosts/{name}/sessions/{sessionId}/restore", c.restore)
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
		WorkerLimit: h.WorkerLimit, RetentionDays: h.RetentionDays, IdleNoticeMinutes: h.IdleNoticeMinutes,
		ProtocolVersion: h.ProtocolVersion, UpdateCommand: h.UpdateCommand,
	}
}

func workerHostSessionView(s workerhost.SessionView) WorkerHostSessionView {
	return WorkerHostSessionView{Host: s.Host, ID: s.ID, ProjectID: s.ProjectID, DisplayName: s.DisplayName, Status: s.Status, Branch: s.Branch, Harness: s.Harness}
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
		WorkerLimit: req.WorkerLimit, RetentionDays: req.RetentionDays, IdleNoticeMinutes: req.IdleNoticeMinutes,
	})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostResponse{Host: workerHostView(host)})
}

func (c *WorkerHostsController) check(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/{name}/check") {
		return
	}
	host, err := c.Svc.Check(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostResponse{Host: workerHostView(host)})
}

func (c *WorkerHostsController) remove(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "DELETE", "/api/v1/worker-hosts/{name}") {
		return
	}
	if err := c.Svc.Remove(r.Context(), chi.URLParam(r, "name")); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *WorkerHostsController) sessions(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "GET", "/api/v1/worker-hosts/{name}/sessions") {
		return
	}
	sessions, err := c.Svc.Sessions(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	response := ListWorkerHostSessionsResponse{Sessions: make([]WorkerHostSessionView, len(sessions))}
	for i, session := range sessions {
		response.Sessions[i] = workerHostSessionView(session)
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

func (c *WorkerHostsController) spawn(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/{name}/sessions") {
		return
	}
	var req SpawnWorkerHostSessionRequest
	if !decodeWorkerHostBody(w, r, &req) {
		return
	}
	session, err := c.Svc.Spawn(r.Context(), workerhost.SpawnInput{
		Host: chi.URLParam(r, "name"), LocalProjectID: req.ProjectID, DisplayName: req.DisplayName,
		Prompt: req.Prompt, Harness: req.Harness, Model: req.Model, Mode: req.Mode, Branch: req.Branch,
	})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, WorkerHostSessionResponse{Session: workerHostSessionView(session)})
}

func (c *WorkerHostsController) send(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/{name}/sessions/{sessionId}/send") {
		return
	}
	var req SendWorkerHostMessageRequest
	if !decodeWorkerHostBody(w, r, &req) {
		return
	}
	if err := c.Svc.Send(r.Context(), chi.URLParam(r, "name"), chi.URLParam(r, "sessionId"), req.Message); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostActionResponse{OK: true})
}

func (c *WorkerHostsController) kill(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/{name}/sessions/{sessionId}/kill") {
		return
	}
	if err := c.Svc.Kill(r.Context(), chi.URLParam(r, "name"), chi.URLParam(r, "sessionId")); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostActionResponse{OK: true})
}

func (c *WorkerHostsController) restore(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "POST", "/api/v1/worker-hosts/{name}/sessions/{sessionId}/restore") {
		return
	}
	if err := c.Svc.Restore(r.Context(), chi.URLParam(r, "name"), chi.URLParam(r, "sessionId")); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, WorkerHostActionResponse{OK: true})
}
