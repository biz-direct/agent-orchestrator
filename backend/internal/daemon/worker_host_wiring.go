package daemon

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/hostupdate"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

const (
	// workerHostCredentialsFile holds each worker host's scoped credential.
	workerHostCredentialsFile = "worker-host-credentials.json" //nolint:gosec // a file name, not a credential.
	// spikeWorkerHostsFile is where the CLI-only spike kept worker hosts.
	spikeWorkerHostsFile = "worker-hosts.json"
)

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
	defaultBranch := result.Project.DefaultBranch
	if defaultBranch == domain.DefaultBranchAuto {
		defaultBranch = ""
	}
	local := workerhost.LocalProject{
		ID: string(result.Project.ID), Name: result.Project.Name, Repo: result.Project.Repo,
		Path: result.Project.Path, DefaultBranch: defaultBranch,
	}
	if result.Project.Config != nil {
		local.Config = *result.Project.Config
	}
	return local, nil
}

// GitHubRepoID returns GitHub's id for a github.com origin, or 0.
func (p workerHostProjects) GitHubRepoID(ctx context.Context, origin string) int64 {
	return p.projects.CanonicalGitHubRepoID(ctx, origin)
}

// workerHostOrchestrators delivers relayed worker reports to the newest live
// orchestrator of a local project.
type workerHostOrchestrators struct{ sessions *sessionsvc.Service }

func (o workerHostOrchestrators) DeliverToOrchestrator(ctx context.Context, projectID, message string) (bool, error) {
	target, err := o.ActiveOrchestrator(ctx, projectID)
	if err != nil || target == "" {
		return false, err
	}
	if err := o.sessions.Send(ctx, target, message, nil); err != nil {
		return false, err
	}
	return true, nil
}

func (o workerHostOrchestrators) ActiveOrchestrator(ctx context.Context, projectID string) (domain.SessionID, error) {
	active := true
	orchestrators, err := o.sessions.List(ctx, sessionsvc.ListFilter{ProjectID: domain.ProjectID(projectID), Active: &active, OrchestratorOnly: true})
	if err != nil {
		return "", err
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
	return target.ID, nil
}

func (o workerHostOrchestrators) DeliverWorkerMessage(ctx context.Context, projectID domain.ProjectID, message workerhost.RelayMessage) error {
	targetID := message.TargetID
	if message.OrchestratorID != "" {
		targetID = message.OrchestratorID
	}
	target, err := o.sessions.GetRecord(ctx, targetID)
	if err != nil || projectID == "" || target.ProjectID != projectID ||
		message.OrchestratorID != "" && target.Kind != domain.KindOrchestrator {
		var apiErr *apierr.Error
		if err == nil || errors.As(err, &apiErr) && apiErr.Code == "SESSION_NOT_FOUND" {
			return apierr.NotFound("SESSION_NOT_FOUND", "Unknown session on the worker's controller")
		}
		return err
	}
	return o.sessions.SendWithOptions(ctx, target.ID, domain.SanitizeControlChars(message.Text), nil,
		ports.MessageDeliveryOptions{SenderSessionID: string(message.WorkerID), ClientMessageID: message.ClientMessageID})
}

// startWorkerHosts builds the worker-host service, carries over hosts paired
// with the spike, and starts the health checks and report relay.
func startWorkerHosts(ctx context.Context, dataDir string, registry workerhost.Registry, localAccounts func(context.Context) ([]domain.AgentAccount, error), subscriptionLoads func(context.Context, domain.AgentHarness) (map[string]int, error), localHostID, version string, projects *projectsvc.Service, sessions *sessionsvc.Service, rules workerhost.WorkerRules, terminateOnPRMerge *bool, unpackagedBuild bool, liveDial, liveResponse time.Duration, log *slog.Logger) *workerhost.Service {
	svc := workerhost.New(workerhost.Deps{
		Registry:               registry,
		LocalAccounts:          localAccounts,
		LocalSubscriptionLoads: subscriptionLoads,
		CredentialsPath:        filepath.Join(dataDir, workerHostCredentialsFile),
		LocalHostID:            localHostID,
		Version:                version,
		UnpackagedBuild:        unpackagedBuild,
		Projects:               workerHostProjects{projects: projects},
		Orchestrators:          workerHostOrchestrators{sessions: sessions},
		WorkerRules:            rules,
		UserTimeZone:           func(ctx context.Context) string { return sessionmanager.UserTimeZone(ctx, dataDir) },
		// A remote worker follows this computer's merge policy default.
		TerminateOnPRMergeDefault: terminateOnPRMerge,
		Live:                      workerhost.LiveTimeouts{Dial: liveDial, ResponseHeader: liveResponse},
		Log:                       log,
	})
	if err := svc.ImportSpikeState(ctx, filepath.Join(dataDir, spikeWorkerHostsFile)); err != nil {
		log.Warn("worker hosts: import spike state", "error", err)
	}
	sessions.SetRemotePROwner(svc.RemotePROwner)
	go svc.Run(ctx)
	go svc.RunMirror(ctx)
	return svc
}

// liveSessionIDs lists this host's live sessions, for the host update that
// refuses to stop them.
func liveSessionIDs(sessions *sessionsvc.Service) hostupdate.LiveSessions {
	return func(ctx context.Context) ([]string, error) {
		return listLiveSessionIDs(ctx, sessions, "")
	}
}

// projectSessions lists a project's sessions, for the reset of a controller's
// copy of the project, which refuses to stop live ones or lose their branches.
func projectSessions(sessions *sessionsvc.Service) controllers.HostProjectSessions {
	return func(ctx context.Context, project domain.ProjectID) ([]controllers.HostProjectSession, error) {
		all, err := sessions.List(ctx, sessionsvc.ListFilter{ProjectID: project})
		if err != nil {
			return nil, err
		}
		out := make([]controllers.HostProjectSession, len(all))
		for i, session := range all {
			out[i] = controllers.HostProjectSession{ID: string(session.ID), Branch: session.Metadata.Branch, Live: !session.IsTerminated}
		}
		return out, nil
	}
}

func listLiveSessionIDs(ctx context.Context, sessions *sessionsvc.Service, project domain.ProjectID) ([]string, error) {
	active := true
	live, err := sessions.List(ctx, sessionsvc.ListFilter{ProjectID: project, Active: &active})
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(live))
	for i, session := range live {
		ids[i] = string(session.ID)
	}
	return ids, nil
}
