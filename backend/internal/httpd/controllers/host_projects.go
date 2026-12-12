package controllers

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// HostCloneRemover removes a project a controller cloned on this worker host.
type HostCloneRemover interface {
	RemoveClone(ctx context.Context, in projectsvc.RemoveCloneInput) (projectsvc.RemoveCloneResult, error)
}

// HostProjectSession is one session of a project, live or ended.
type HostProjectSession struct {
	ID     string
	Branch string
	Live   bool
}

// HostProjectSessions lists a project's sessions, ended ones included.
type HostProjectSessions func(ctx context.Context, id domain.ProjectID) ([]HostProjectSession, error)

// HostProjectsController serves a controller's reset of its copy of a project
// on this worker host.
type HostProjectsController struct {
	Projects HostCloneRemover
	Sessions HostProjectSessions
}

// HostProjectParam is the {id} path parameter of /remote-host/projects/{id}.
type HostProjectParam struct {
	ID string `path:"id" description:"The host project's id, <server>-<project>."`
}

// Register mounts the host project routes.
func (c *HostProjectsController) Register(r chi.Router) {
	r.Delete("/remote-host/projects/{id}", c.remove)
}

func (c *HostProjectsController) remove(w http.ResponseWriter, r *http.Request) {
	if c.Projects == nil || c.Sessions == nil {
		apispec.NotImplemented(w, r, "DELETE", "/api/v1/remote-host/projects/{id}")
		return
	}
	id := domain.ProjectID(chi.URLParam(r, "id"))
	sessions, err := c.Sessions(r.Context(), id)
	if err != nil {
		envelope.WriteAPIError(w, r, http.StatusInternalServerError, "internal", "HOST_PROJECT_REMOVE_FAILED", "Could not list the project's sessions", nil)
		return
	}
	live := []string{}
	branches := map[string][]string{}
	for _, session := range sessions {
		if session.Live {
			live = append(live, session.ID)
		}
		if session.Branch != "" {
			branches[session.Branch] = append(branches[session.Branch], session.ID)
		}
	}
	if len(live) > 0 {
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "HOST_PROJECT_HAS_LIVE_SESSIONS",
			fmt.Sprintf("Project %s still has live sessions: %s", id, strings.Join(live, ", ")),
			map[string]any{"sessions": live})
		return
	}
	result, err := c.Projects.RemoveClone(r.Context(), projectsvc.RemoveCloneInput{
		ProjectID: id, Folder: workerhost.RemoteProjectsDir + "/" + string(id), BranchSessions: branches,
	})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, result)
}
