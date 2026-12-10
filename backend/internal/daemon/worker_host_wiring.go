package daemon

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// workerHostsFile holds paired worker hosts and their credentials.
const workerHostsFile = "worker-hosts.json"

// workerHostProjects resolves a local project for the worker-host service.
type workerHostProjects struct{ projects *projectsvc.Service }

func (p workerHostProjects) WorkerHostProject(ctx context.Context, projectID string) (workerhost.LocalProject, error) {
	result, err := p.projects.Get(ctx, domain.ProjectID(projectID))
	if err != nil {
		return workerhost.LocalProject{}, err
	}
	if result.Project == nil {
		return workerhost.LocalProject{}, apierr.Conflict("WORKER_HOST_PROJECT_UNAVAILABLE", "The project is not usable right now", nil)
	}
	return workerhost.LocalProject{ID: string(result.Project.ID), Name: result.Project.Name, Repo: result.Project.Repo}, nil
}

// workerHostOrchestrators delivers relayed worker reports to the newest live
// orchestrator of a local project.
type workerHostOrchestrators struct{ sessions *sessionsvc.Service }

func (o workerHostOrchestrators) DeliverToOrchestrator(ctx context.Context, projectID, message string) (bool, error) {
	active := true
	orchestrators, err := o.sessions.List(ctx, sessionsvc.ListFilter{ProjectID: domain.ProjectID(projectID), Active: &active, OrchestratorOnly: true})
	if err != nil {
		return false, err
	}
	var target domain.Session
	for _, candidate := range orchestrators {
		if candidate.IsTerminated || candidate.Activity.State == domain.ActivityExited {
			continue
		}
		if target.ID == "" || candidate.CreatedAt.After(target.CreatedAt) {
			target = candidate
		}
	}
	if target.ID == "" {
		return false, nil
	}
	if err := o.sessions.Send(ctx, target.ID, message, nil); err != nil {
		return false, err
	}
	return true, nil
}

// startWorkerHosts builds the worker-host service and starts its report relay.
func startWorkerHosts(ctx context.Context, dataDir, localHostID string, projects *projectsvc.Service, sessions *sessionsvc.Service, log *slog.Logger) *workerhost.Service {
	svc := workerhost.New(workerhost.Deps{
		StatePath:     filepath.Join(dataDir, workerHostsFile),
		LocalHostID:   localHostID,
		Projects:      workerHostProjects{projects: projects},
		Orchestrators: workerHostOrchestrators{sessions: sessions},
		Log:           log,
	})
	go svc.Run(ctx)
	return svc
}
