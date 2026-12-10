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

// WorkerHostView is a paired worker host. Its credential is never returned.
type WorkerHostView struct {
	Name    string    `json:"name"`
	URL     string    `json:"url"`
	HostID  string    `json:"hostId"`
	AddedAt time.Time `json:"addedAt"`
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
	URL      string `json:"url" minLength:"1" maxLength:"2048"`
	Password string `json:"password" minLength:"1" maxLength:"256"`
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
	return WorkerHostView{Name: h.Name, URL: h.URL, HostID: h.HostID, AddedAt: h.AddedAt}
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
	host, err := c.Svc.Pair(r.Context(), workerhost.PairInput{Name: req.Name, URL: req.URL, Password: req.Password})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, WorkerHostResponse{Host: workerHostView(host)})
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
