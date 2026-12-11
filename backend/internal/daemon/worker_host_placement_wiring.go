package daemon

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// placementProjects tells placement whether a project exists and whether its
// tasks run a repository workflow by default.
type placementProjects struct{ store *store.Store }

func (p placementProjects) ProjectPlacementInfo(ctx context.Context, projectID domain.ProjectID) (workerhost.ProjectPlacementInfo, bool, error) {
	project, ok, err := p.store.GetProject(ctx, string(projectID))
	if err != nil || !ok {
		return workerhost.ProjectPlacementInfo{}, ok, err
	}
	pipeline := project.Config.DefaultPipeline
	kind := project.Kind.WithDefault()
	return workerhost.ProjectPlacementInfo{
		DefaultWorkflow: pipeline != nil && pipeline.Mode == domain.PipelineModeWorkflow,
		HasOrigin:       kind != domain.ProjectKindScratch && strings.TrimSpace(project.RepoOriginURL) != "",
		Workspace:       kind == domain.ProjectKindWorkspace,
	}, true, nil
}

func newWorkerPlacement(st *store.Store) *workerhost.Placer {
	return workerhost.NewPlacer(st, placementProjects{store: st})
}
