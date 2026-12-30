// Package controllers holds the HTTP-facing controllers for the /api/v1
// surface. Each controller groups one resource's routes, exposes a Register
// method, and depends on exactly one resource-level Manager interface — never
// directly on stores, lifecycle reducers, or adapters.
package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// ProjectsController owns the /projects routes. The controller depends only on
// projectsvc.Manager; nil keeps routes registered but returns OpenAPI-backed 501s.
type ProjectsController struct {
	Mgr        projectsvc.Manager
	RoutingLog RoutingLogReader
	// Servers previews a route on a paired server; nil refuses a server preview.
	Servers ServerRoutePreviewer
}

// ServerRoutePreviewer runs a route against a paired server's sources.
type ServerRoutePreviewer interface {
	RouteOn(ctx context.Context, server string, route workerhost.ServerRoute) (*domain.RoutePreviewResult, error)
}

// Register mounts the project routes on the supplied router.
func (c *ProjectsController) Register(r chi.Router) { //nolint:dupl // route tables share one shape by design; each line is a distinct route
	r.Get("/projects", c.list)
	r.Post("/projects", c.add)
	r.Post("/projects/clone", c.clone)
	r.Post("/projects/clone/prepare", c.prepareClone)
	r.Post("/projects/clone/prepare/stream", c.prepareCloneStream)
	r.Post("/projects/clone/check", c.checkCloneDestination)
	r.Post("/projects/clone/cleanup", c.cleanupPreparedClone)
	r.Post("/projects/initialize", c.initialize)
	r.Get("/projects/{id}", c.get)
	r.Get("/projects/{id}/routing/preview", c.previewRoute)
	r.Get("/projects/{id}/routing-log", c.listRoutingLog)
	r.Get("/projects/{id}/routing-log/{decisionId}", c.getRoutingLog)
	r.Get("/projects/{id}/routing", c.routingPolicy)
	r.Patch("/projects/{id}/routing", c.editRoutingPolicy)
	r.Put("/projects/{id}", c.updateSettings)
	r.Put("/projects/{id}/config", c.setConfig)
	r.Get("/projects/{id}/orchestrator-rules-file", c.previewOrchestratorRulesFile)
	r.Get("/projects/{id}/agent-rules-file", c.previewAgentRulesFile)
	r.Patch("/projects/{id}/permissions", c.setPermissions)
	r.Delete("/projects/{id}/permissions", c.forgetPermissions)
	r.Patch("/projects/{id}/instructions", c.setInstructions)
	r.Patch("/projects/{id}/identity", c.setIdentity)
	r.Get("/projects/{id}/repos", c.listRepos)
	r.Post("/projects/{id}/repos", c.addRepo)
	r.Patch("/projects/{id}/repos/{name}", c.updateRepo)
	r.Delete("/projects/{id}/repos/{name}", c.removeRepo)
	r.Delete("/projects/{id}", c.remove)
}

func (c *ProjectsController) routingPolicy(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/projects/{id}/routing")
		return
	}
	state, err := c.Mgr.RoutingPolicy(r.Context(), projectID(r))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, state)
}

func (c *ProjectsController) editRoutingPolicy(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "PATCH", "/api/v1/projects/{id}/routing")
		return
	}
	var in smartrouting.EditInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	result, err := c.Mgr.EditRoutingPolicy(r.Context(), projectID(r), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, result)
}

func (c *ProjectsController) previewRoute(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/projects/{id}/routing/preview")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_ROUTING_QUERY", "Invalid route preview query", nil)
		return
	}
	for _, key := range []string{"category", "suggestedCategory", "effortHint", "harness", "model", "effort", "accountId", "server"} {
		if len(query[key]) > 1 {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_ROUTING_QUERY", "Specify each route preview input at most once", nil)
			return
		}
	}
	input := smartrouting.PreviewInput{
		Category: query.Get("category"), SuggestedCategory: query.Get("suggestedCategory"),
		EffortHint: query.Get("effortHint"), Harness: query.Get("harness"), Model: query.Get("model"),
		Effort: query.Get("effort"), AccountID: query.Get("accountId"),
	}
	var result smartrouting.PreviewResult
	if server := strings.TrimSpace(query.Get("server")); server != "" && server != "local" {
		result, err = c.previewOnServer(r.Context(), projectID(r), server, input)
	} else {
		result, err = c.Mgr.PreviewRoute(r.Context(), projectID(r), input)
	}
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, result)
}

func (c *ProjectsController) checkCloneDestination(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/projects/clone/check")
		return
	}
	var in projectsvc.CloneInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	result, err := c.Mgr.CheckCloneDestination(r.Context(), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, result)
}

func (c *ProjectsController) prepareClone(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/projects/clone/prepare")
		return
	}
	var in projectsvc.CloneInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	result, err := c.Mgr.PrepareClone(r.Context(), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, result)
}

// prepareCloneStream runs the same clone as prepareClone and reports each git
// step as a server-sent event while it runs, so a long clone can show what it
// is doing. The final event carries the result or the error envelope.
func (c *ProjectsController) prepareCloneStream(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/projects/clone/prepare/stream")
		return
	}
	var in projectsvc.CloneInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		envelope.WriteAPIError(w, r, http.StatusInternalServerError, "internal", "SSE_UNSUPPORTED", "Streaming is not supported by this server", nil)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Progress is reported from git's stderr reader; the lock keeps a late
	// report from interleaving with, or following, the final event.
	var mu sync.Mutex
	done := false
	send := func(event ClonePrepareStreamEvent, final bool) {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		done = final
		data, err := json.Marshal(event)
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return
		}
		flusher.Flush()
	}
	result, err := c.Mgr.PrepareCloneWithProgress(r.Context(), in, func(progress projectsvc.CloneProgress) {
		send(ClonePrepareStreamEvent{Progress: &progress}, false)
	})
	if err != nil {
		apiErr := envelope.StreamError(r, err)
		send(ClonePrepareStreamEvent{Error: &apiErr}, true)
		return
	}
	send(ClonePrepareStreamEvent{Result: &result}, true)
}

func (c *ProjectsController) cleanupPreparedClone(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/projects/clone/cleanup")
		return
	}
	var in projectsvc.ClonePreparationCleanupInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	if err := c.Mgr.CleanupPreparedClone(r.Context(), in); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *ProjectsController) clone(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/projects/clone")
		return
	}
	var in projectsvc.CloneInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	p, err := c.Mgr.Clone(r.Context(), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, ProjectResponse{Project: p})
}

func (c *ProjectsController) list(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/projects")
		return
	}
	projects, err := c.Mgr.List(r.Context())
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	if projects == nil {
		projects = []projectsvc.Summary{}
	}
	envelope.WriteJSON(w, http.StatusOK, ListProjectsResponse{Projects: projects})
}

func (c *ProjectsController) add(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/projects")
		return
	}
	var in projectsvc.AddInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	p, err := c.Mgr.Add(r.Context(), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, ProjectResponse{Project: p})
}

func (c *ProjectsController) initialize(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/projects/initialize")
		return
	}
	var in projectsvc.InitializeRepositoryInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	result, err := c.Mgr.InitializeRepository(r.Context(), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, result)
}
func (c *ProjectsController) get(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/projects/{id}")
		return
	}
	got, err := c.Mgr.Get(r.Context(), projectID(r))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	resp, err := newGetProjectResponse(got)
	if err != nil {
		envelope.WriteAPIError(w, r, http.StatusInternalServerError, "internal", "INTERNAL_ERROR", "Internal server error", nil)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, resp)
}

func (c *ProjectsController) updateSettings(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "PUT", "/api/v1/projects/{id}")
		return
	}
	var in projectsvc.UpdateSettingsInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	p, err := c.Mgr.UpdateSettings(r.Context(), projectID(r), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ProjectResponse{Project: p})
}

func (c *ProjectsController) setConfig(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "PUT", "/api/v1/projects/{id}/config")
		return
	}
	var in projectsvc.SetConfigInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	p, err := c.Mgr.SetConfig(r.Context(), projectID(r), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ProjectResponse{Project: p})
}

func (c *ProjectsController) remove(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "DELETE", "/api/v1/projects/{id}")
		return
	}
	result, err := c.Mgr.Remove(r.Context(), projectID(r))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, result)
}

func projectID(r *http.Request) domain.ProjectID {
	return domain.ProjectID(chi.URLParam(r, "id"))
}

func decodeJSON(r *http.Request, out any) error {
	return json.NewDecoder(r.Body).Decode(out)
}

// decodeJSONStrict rejects request bodies that include keys outside the target
// type. It is used where misspelled or retired fields must surface as a 400
// instead of being silently dropped.
func decodeJSONStrict(r *http.Request, out any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(out)
}

func (c *ProjectsController) setPermissions(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "PATCH", "/api/v1/projects/{id}/permissions")
		return
	}
	var in projectsvc.SetPermissionsInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	p, err := c.Mgr.SetPermissions(r.Context(), projectID(r), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ProjectResponse{Project: p})
}

func (c *ProjectsController) previewAgentRulesFile(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/projects/{id}/agent-rules-file")
		return
	}
	preview, err := c.Mgr.PreviewAgentRulesFile(r.Context(), projectID(r), r.URL.Query().Get("path"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, preview)
}

func (c *ProjectsController) previewOrchestratorRulesFile(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/projects/{id}/orchestrator-rules-file")
		return
	}
	preview, err := c.Mgr.PreviewOrchestratorRulesFile(r.Context(), projectID(r), r.URL.Query().Get("path"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, preview)
}

func (c *ProjectsController) forgetPermissions(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "DELETE", "/api/v1/projects/{id}/permissions")
		return
	}
	p, err := c.Mgr.ForgetPermissions(r.Context(), projectID(r))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ProjectResponse{Project: p})
}

func (c *ProjectsController) setInstructions(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "PATCH", "/api/v1/projects/{id}/instructions")
		return
	}
	var in projectsvc.SetInstructionsInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	p, err := c.Mgr.SetInstructions(r.Context(), projectID(r), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ProjectResponse{Project: p})
}

func (c *ProjectsController) listRepos(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/projects/{id}/repos")
		return
	}
	repos, err := c.Mgr.ListRepos(r.Context(), projectID(r))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ProjectReposResponse{Repos: repos})
}

func (c *ProjectsController) addRepo(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/projects/{id}/repos")
		return
	}
	var in projectsvc.AddRepoInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	p, err := c.Mgr.AddRepo(r.Context(), projectID(r), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, ProjectResponse{Project: p})
}

func (c *ProjectsController) updateRepo(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "PATCH", "/api/v1/projects/{id}/repos/{name}")
		return
	}
	// setup replaces the stored setup, so it is required: a body without it
	// must not clear a saved command. {"setup":{}} is an explicit reset.
	var body struct {
		Setup *domain.WorkspaceRepoSetup `json:"setup"`
	}
	if err := decodeJSONStrict(r, &body); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	if body.Setup == nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "REPO_SETUP_REQUIRED", "setup is required; send {\"setup\":{}} to clear it", nil)
		return
	}
	in := projectsvc.UpdateRepoInput{Setup: *body.Setup}
	p, err := c.Mgr.UpdateRepo(r.Context(), projectID(r), chi.URLParam(r, "name"), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ProjectResponse{Project: p})
}

func (c *ProjectsController) removeRepo(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "DELETE", "/api/v1/projects/{id}/repos/{name}")
		return
	}
	p, err := c.Mgr.RemoveRepo(r.Context(), projectID(r), chi.URLParam(r, "name"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ProjectResponse{Project: p})
}

func (c *ProjectsController) setIdentity(w http.ResponseWriter, r *http.Request) {
	if c.Mgr == nil {
		apispec.NotImplemented(w, r, "PATCH", "/api/v1/projects/{id}/identity")
		return
	}
	var in projectsvc.SetIdentityInput
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	p, err := c.Mgr.SetIdentity(r.Context(), projectID(r), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ProjectResponse{Project: p})
}

func (c *ProjectsController) previewOnServer(ctx context.Context, id domain.ProjectID, server string, input smartrouting.PreviewInput) (smartrouting.PreviewResult, error) {
	if c.Servers == nil {
		return smartrouting.PreviewResult{}, apierr.Invalid("WORKER_HOSTS_UNAVAILABLE", "Servers are not available on this computer", nil)
	}
	decision, err := c.Servers.RouteOn(ctx, server, func(ctx context.Context, _ string, sources smartrouting.PreviewSources) (*domain.RoutePreviewResult, error) {
		result, err := c.Mgr.PreviewRouteOn(ctx, id, input, &sources)
		return &result, err
	})
	if err != nil || decision == nil {
		return smartrouting.PreviewResult{}, err
	}
	return *decision, nil
}
