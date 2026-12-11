package controllers

import (
	"context"
	"net/http"
	"sort"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// WorkerPlacementService decides and stores where development work runs.
type WorkerPlacementService interface {
	Settings(context.Context) (workerhost.PlacementSettings, error)
	SetDefault(ctx context.Context, runsOn string) error
	SetProject(ctx context.Context, projectID domain.ProjectID, runsOn string) error
	Place(context.Context, workerhost.PlacementInput) (workerhost.Placement, error)
}

// WorkerPlacementView is where development work runs, globally and for each
// project with a choice of its own.
type WorkerPlacementView struct {
	Default  string                   `json:"default" description:"\"local\" for this computer, or a server name. Projects without a choice of their own use it."`
	Projects []ProjectWorkerPlacement `json:"projects"`
}

// ProjectWorkerPlacement is one project's own placement choice.
type ProjectWorkerPlacement struct {
	ProjectID string `json:"projectId"`
	RunsOn    string `json:"runsOn" description:"\"local\" for this computer, or a server name."`
}

// SetWorkerPlacementRequest changes a placement choice.
type SetWorkerPlacementRequest struct {
	RunsOn string `json:"runsOn" minLength:"1" maxLength:"32" description:"\"local\" for this computer, a server name, or for a project \"default\" to follow the global choice."`
}

// WorkerPlacementProjectParam is the {projectId} path parameter.
type WorkerPlacementProjectParam struct {
	ProjectID string `path:"projectId" description:"Local project id."`
}

// ResolveWorkerPlacementQuery describes a spawn to place without starting it.
type ResolveWorkerPlacementQuery struct {
	ProjectID       string `query:"projectId,omitempty" description:"Project of the session; omitted for a standalone session."`
	Kind            string `query:"kind,omitempty" enum:"worker,orchestrator" description:"Session kind; omitted is worker."`
	RequestedOutput string `query:"requestedOutput,omitempty" enum:"artifact,onboarding" description:"Requested deliverable; omitted is code and a PR."`
	WorkerHost      string `query:"workerHost,omitempty" description:"Override: \"local\" or a server name."`
	Attachments     bool   `query:"attachments,omitempty" description:"The session starts with attached files."`
	Account         bool   `query:"account,omitempty" description:"The session names an agent account on this computer."`
	Pipeline        bool   `query:"pipeline,omitempty" description:"The session names a pipeline choice of its own."`
}

// SpawnPlacement is where a session runs and which input decided it.
type SpawnPlacement struct {
	RunsOn     string `json:"runsOn" description:"\"local\" for this computer, or the server's name."`
	WorkerHost string `json:"workerHost,omitempty" description:"The server the session runs on; absent on this computer."`
	Reason     string `json:"reason" enum:"override,no_hosts,session_kind,standalone,requested_output,pipeline,attachments,account,no_origin,workspace,project,global" description:"The input that decided: an explicit override, no server registered, a session kind or requested output that stays on this computer, a pipeline, attachments, an agent account on this computer, a project with no git origin or a multi-repo workspace, the project's choice, or the global choice."`
}

func spawnPlacement(p workerhost.Placement) *SpawnPlacement {
	view := &SpawnPlacement{RunsOn: workerhost.RunsOnLocal, WorkerHost: p.Host, Reason: string(p.Reason)}
	if p.Host != "" {
		view.RunsOn = p.Host
	}
	return view
}

// WorkerPlacementController owns the /worker-placement routes. They are
// loopback-only: the LAN listener blocks the whole prefix.
type WorkerPlacementController struct{ Svc WorkerPlacementService }

// Register mounts the placement routes on r.
func (c *WorkerPlacementController) Register(r chi.Router) {
	r.Get("/worker-placement", c.get)
	r.Put("/worker-placement/default", c.setDefault)
	r.Put("/worker-placement/projects/{projectId}", c.setProject)
	r.Get("/worker-placement/resolve", c.resolve)
}

func (c *WorkerPlacementController) unavailable(w http.ResponseWriter, r *http.Request, method, path string) bool {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, method, path)
		return true
	}
	return false
}

func (c *WorkerPlacementController) writeSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := c.Svc.Settings(r.Context())
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	view := WorkerPlacementView{Default: settings.Default, Projects: make([]ProjectWorkerPlacement, 0, len(settings.Projects))}
	for id, runsOn := range settings.Projects {
		view.Projects = append(view.Projects, ProjectWorkerPlacement{ProjectID: id, RunsOn: runsOn})
	}
	sort.Slice(view.Projects, func(i, j int) bool { return view.Projects[i].ProjectID < view.Projects[j].ProjectID })
	envelope.WriteJSON(w, http.StatusOK, view)
}

func (c *WorkerPlacementController) get(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "GET", "/api/v1/worker-placement") {
		return
	}
	c.writeSettings(w, r)
}

func (c *WorkerPlacementController) setDefault(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "PUT", "/api/v1/worker-placement/default") {
		return
	}
	var req SetWorkerPlacementRequest
	if !decodeWorkerHostBody(w, r, &req) {
		return
	}
	if err := c.Svc.SetDefault(r.Context(), req.RunsOn); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	c.writeSettings(w, r)
}

func (c *WorkerPlacementController) setProject(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "PUT", "/api/v1/worker-placement/projects/{projectId}") {
		return
	}
	var req SetWorkerPlacementRequest
	if !decodeWorkerHostBody(w, r, &req) {
		return
	}
	if err := c.Svc.SetProject(r.Context(), domain.ProjectID(chi.URLParam(r, "projectId")), req.RunsOn); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	c.writeSettings(w, r)
}

func (c *WorkerPlacementController) resolve(w http.ResponseWriter, r *http.Request) {
	if c.unavailable(w, r, "GET", "/api/v1/worker-placement/resolve") {
		return
	}
	q := r.URL.Query()
	kind := domain.SessionKind(q.Get("kind"))
	if kind == "" {
		kind = domain.KindWorker
	}
	output := domain.RequestedOutput(q.Get("requestedOutput"))
	if !output.Valid() {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_REQUESTED_OUTPUT", "requestedOutput must be \"artifact\", \"onboarding\" or omitted", nil)
		return
	}
	in := workerhost.PlacementInput{
		Override: q.Get("workerHost"), ProjectID: domain.ProjectID(q.Get("projectId")), Kind: kind, RequestedOutput: output,
		HasAttachments: q.Get("attachments") == "true", HasAccount: q.Get("account") == "true",
	}
	if q.Get("pipeline") == "true" {
		in.Pipeline = &domain.PipelineSelection{}
	}
	placement, err := c.Svc.Place(r.Context(), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, spawnPlacement(placement))
}
