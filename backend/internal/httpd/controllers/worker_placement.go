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
	SetDefault(ctx context.Context, runsOn string, pool []string) error
	SetProject(ctx context.Context, projectID domain.ProjectID, runsOn string, pool []string) error
	Place(context.Context, workerhost.PlacementInput) (workerhost.Placement, error)
}

// WorkerPlacementView is where development work runs, globally and for each
// project with a choice of its own.
type WorkerPlacementView struct {
	Default     string                   `json:"default" description:"\"local\" for this computer, \"pool\" for the least-loaded server of defaultPool, or a server name. Projects without a choice of their own use it."`
	DefaultPool []string                 `json:"defaultPool,omitempty" description:"The servers of the global pool, when default is \"pool\"."`
	Projects    []ProjectWorkerPlacement `json:"projects"`
}

// ProjectWorkerPlacement is one project's own placement choice.
type ProjectWorkerPlacement struct {
	ProjectID string   `json:"projectId"`
	RunsOn    string   `json:"runsOn" description:"\"local\" for this computer, \"pool\" for the least-loaded server of pool, or a server name."`
	Pool      []string `json:"pool,omitempty" description:"The servers of the project's pool, when runsOn is \"pool\"."`
}

// SetWorkerPlacementRequest changes a placement choice.
type SetWorkerPlacementRequest struct {
	RunsOn string   `json:"runsOn" minLength:"1" maxLength:"32" description:"\"local\" for this computer, a server name, \"pool\" with pool, or for a project \"default\" to follow the global choice."`
	Pool   []string `json:"pool,omitempty" maxItems:"64" description:"With runsOn \"pool\": the servers each new worker is placed on, the least-loaded first."`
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
	WorkerHost      string `query:"workerHost,omitempty" description:"Override: \"local\", \"pool\" or a server name."`
	Attachments     bool   `query:"attachments,omitempty" description:"The session starts with attached files."`
	Account         bool   `query:"account,omitempty" description:"The session names an agent account on this computer."`
	Pipeline        bool   `query:"pipeline,omitempty" description:"The session names a pipeline choice of its own."`
}

// SpawnPlacement is where a session runs and which input decided it.
type SpawnPlacement struct {
	RunsOn     string                `json:"runsOn" description:"\"local\" for this computer, the server's name, or \"pool\" before a server of pool is picked."`
	WorkerHost string                `json:"workerHost,omitempty" description:"The server the session runs on; absent on this computer and before a pool server is picked."`
	Pool       []string              `json:"pool,omitempty" description:"The servers the session is placed among, least-loaded first."`
	PoolChoice *WorkerPoolChoiceView `json:"poolChoice,omitempty" description:"How the server was picked from the pool, once it was."`
	Reason     string                `json:"reason" enum:"override,no_hosts,session_kind,standalone,requested_output,pipeline,attachments,account,no_origin,workspace,project,global" description:"The input that decided: an explicit override, no server registered, a session kind or requested output that stays on this computer, a pipeline, attachments, an agent account on this computer, a project with no git origin or a multi-repo workspace, the project's choice, or the global choice."`
}

// WorkerPoolChoiceView is how a worker's server was picked from a pool.
type WorkerPoolChoiceView struct {
	Pool        []string             `json:"pool" description:"The pool's servers."`
	Rule        string               `json:"rule" enum:"least_loaded,round_robin,most_usage" description:"least_loaded: the server with the largest share of free slots; round_robin: a tie between equally loaded servers, broken by rotating past the one picked last; most_usage: among servers with a free slot, the one where Smart Routing's choice has the most usage left."`
	FreeSlots   int                  `json:"freeSlots" description:"The chosen server's free slots before this worker."`
	WorkerLimit int                  `json:"workerLimit" description:"The chosen server's worker limit."`
	HeadroomGB  *float64             `json:"headroomGB,omitempty" description:"Available memory within the auto limit, after reservations and before this worker."`
	Skipped     []WorkerPoolSkipView `json:"skipped" description:"Pool servers that could not take the worker, with why."`
}

// WorkerPoolSkipView is a pool server that could not take a worker.
type WorkerPoolSkipView struct {
	Host   string `json:"host"`
	Code   string `json:"code" description:"The refusal's error code, such as WORKER_HOST_FULL or WORKER_HOST_UNREACHABLE."`
	Reason string `json:"reason"`
}

func poolChoiceView(choice *domain.WorkerPoolChoice) *WorkerPoolChoiceView {
	if choice == nil {
		return nil
	}
	view := &WorkerPoolChoiceView{Pool: choice.Pool, Rule: choice.Rule, FreeSlots: choice.FreeSlots, WorkerLimit: choice.WorkerLimit, HeadroomGB: choice.HeadroomGB, Skipped: []WorkerPoolSkipView{}}
	for _, skip := range choice.Skipped {
		view.Skipped = append(view.Skipped, WorkerPoolSkipView(skip))
	}
	return view
}

func spawnPlacement(p workerhost.Placement) *SpawnPlacement {
	view := &SpawnPlacement{RunsOn: workerhost.RunsOnLocal, WorkerHost: p.Host, Pool: p.Pool, Reason: string(p.Reason)}
	switch {
	case p.Host != "":
		view.RunsOn = p.Host
	case len(p.Pool) > 0:
		view.RunsOn = workerhost.RunsOnPool
	}
	return view
}

// placedFromPool fills in the server a pool spawn was put on.
func placedFromPool(placement *SpawnPlacement, rs workerhost.RemoteSession) *SpawnPlacement {
	if placement == nil || rs.PoolChoice == nil {
		return placement
	}
	placed := *placement
	placed.RunsOn, placed.WorkerHost, placed.PoolChoice = rs.Host, rs.Host, poolChoiceView(rs.PoolChoice)
	return &placed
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
	view := WorkerPlacementView{Default: settings.Default, DefaultPool: settings.DefaultPool, Projects: make([]ProjectWorkerPlacement, 0, len(settings.Projects))}
	for id, runsOn := range settings.Projects {
		view.Projects = append(view.Projects, ProjectWorkerPlacement{ProjectID: id, RunsOn: runsOn, Pool: settings.ProjectPools[id]})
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
	if err := c.Svc.SetDefault(r.Context(), req.RunsOn, req.Pool); err != nil {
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
	if err := c.Svc.SetProject(r.Context(), domain.ProjectID(chi.URLParam(r, "projectId")), req.RunsOn, req.Pool); err != nil {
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
