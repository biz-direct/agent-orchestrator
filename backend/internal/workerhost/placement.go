package workerhost

import (
	"context"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// Placement keywords. Pairing refuses them as host names.
const (
	// RunsOnLocal is this computer.
	RunsOnLocal = "local"
	// RunsOnDefault makes a project follow the global placement.
	RunsOnDefault = "default"
	// RunsOnPool runs each worker on the least-loaded server of a pool.
	RunsOnPool = "pool"
)

// PlacementReason names the input that decided where a session runs.
type PlacementReason string

// Placement reasons, one per input to the decision.
const (
	PlacementOverride        PlacementReason = "override"
	PlacementNoHosts         PlacementReason = "no_hosts"
	PlacementSessionKind     PlacementReason = "session_kind"
	PlacementStandalone      PlacementReason = "standalone"
	PlacementRequestedOutput PlacementReason = "requested_output"
	PlacementPipeline        PlacementReason = "pipeline"
	PlacementAttachments     PlacementReason = "attachments"
	PlacementAccount         PlacementReason = "account"
	PlacementNoOrigin        PlacementReason = "no_origin"
	PlacementWorkspace       PlacementReason = "workspace"
	PlacementProject         PlacementReason = "project"
	PlacementGlobal          PlacementReason = "global"
)

// PlacementInput is what a spawn asks for that bears on where it runs.
type PlacementInput struct {
	// Override is "" to let placement decide, RunsOnLocal, RunsOnPool or a
	// host name.
	Override        string
	ProjectID       domain.ProjectID
	Kind            domain.SessionKind
	RequestedOutput domain.RequestedOutput
	Pipeline        *domain.PipelineSelection
	HasAttachments  bool
	// HasAccount is a spawn that names an agent account on this computer.
	HasAccount bool
}

// Placement is where a session runs: one Host, a Pool the spawn picks a
// server from, or neither for this computer.
type Placement struct {
	Host   string
	Pool   []string
	Reason PlacementReason
}

// PlacementSettings are the global and per-project placement choices. Values
// are RunsOnLocal, RunsOnPool or a host name; a project absent from Projects
// follows Default. A RunsOnPool choice has its servers in DefaultPool or
// ProjectPools.
type PlacementSettings struct {
	Default      string
	DefaultPool  []string
	Projects     map[string]string
	ProjectPools map[string][]string
}

// poolOf is the pool a project's workers use: its own, else the global one.
func (s PlacementSettings) poolOf(projectID string) []string {
	if s.Projects[projectID] == RunsOnPool {
		return s.ProjectPools[projectID]
	}
	if s.Default == RunsOnPool {
		return s.DefaultPool
	}
	return nil
}

// ProjectPlacementInfo is what placement needs to know about a local project.
type ProjectPlacementInfo struct {
	DefaultWorkflow bool
	// HasOrigin is a git project with an origin a server can clone.
	HasOrigin bool
	// Workspace is a multi-repo project; a server would clone only its root.
	Workspace bool
}

// localOnly reports why a server can never run the project's workers.
func (i ProjectPlacementInfo) localOnly() (PlacementReason, bool) {
	switch {
	case i.Workspace:
		return PlacementWorkspace, true
	case !i.HasOrigin:
		return PlacementNoOrigin, true
	}
	return "", false
}

// PlacementProjects resolves a local project; ok is false when there is none.
type PlacementProjects interface {
	ProjectPlacementInfo(ctx context.Context, projectID domain.ProjectID) (info ProjectPlacementInfo, ok bool, err error)
}

// PlacementStore is the durable placement state and the hosts it may name.
type PlacementStore interface {
	ListWorkerHosts(ctx context.Context) ([]domain.WorkerHost, error)
	GetWorkerHost(ctx context.Context, name string) (domain.WorkerHost, bool, error)
	ListWorkerHostPlacements(ctx context.Context) ([]domain.WorkerHostPlacement, error)
	SetWorkerHostPlacement(ctx context.Context, placement domain.WorkerHostPlacement) error
	ClearWorkerHostPlacement(ctx context.Context, projectID string) error
}

// Placer decides where a session asked for by a person or an orchestrator
// runs, and keeps the global and per-project choices it decides from.
type Placer struct {
	store    PlacementStore
	projects PlacementProjects
}

// NewPlacer constructs a Placer.
func NewPlacer(store PlacementStore, projects PlacementProjects) *Placer {
	return &Placer{store: store, projects: projects}
}

// Settings returns the global and per-project placement choices.
func (p *Placer) Settings(ctx context.Context) (PlacementSettings, error) {
	rows, err := p.store.ListWorkerHostPlacements(ctx)
	if err != nil {
		return PlacementSettings{}, err
	}
	settings := PlacementSettings{Default: RunsOnLocal, Projects: map[string]string{}, ProjectPools: map[string][]string{}}
	for _, row := range rows {
		runsOn := row.Host
		switch {
		case len(row.Pool) > 0:
			runsOn = RunsOnPool
		case runsOn == "":
			runsOn = RunsOnLocal
		}
		if row.ProjectID == "" {
			settings.Default = runsOn
			if runsOn == RunsOnPool {
				settings.DefaultPool = row.Pool
			}
		} else {
			settings.Projects[row.ProjectID] = runsOn
			if runsOn == RunsOnPool {
				settings.ProjectPools[row.ProjectID] = row.Pool
			}
		}
	}
	return settings, nil
}

// SetDefault sets where development work runs for projects without a choice
// of their own: RunsOnLocal, a host name, or RunsOnPool with its servers.
func (p *Placer) SetDefault(ctx context.Context, runsOn string, pool []string) error {
	runsOn = strings.TrimSpace(runsOn)
	if runsOn == RunsOnDefault {
		return apierr.Invalid("WORKER_PLACEMENT_INVALID", `The global choice is "local", "pool" or a server name`, nil)
	}
	placement, err := p.placementFor(ctx, runsOn, pool)
	if err != nil {
		return err
	}
	return p.store.SetWorkerHostPlacement(ctx, placement)
}

// SetProject sets where a project's development work runs: RunsOnLocal, a
// host name, RunsOnPool with its servers, or RunsOnDefault to follow the
// global choice.
func (p *Placer) SetProject(ctx context.Context, projectID domain.ProjectID, runsOn string, pool []string) error {
	id := strings.TrimSpace(string(projectID))
	if id == "" {
		return apierr.Invalid("WORKER_PLACEMENT_PROJECT_REQUIRED", "A project is required", nil)
	}
	info, ok, err := p.projects.ProjectPlacementInfo(ctx, domain.ProjectID(id))
	if err != nil {
		return err
	}
	if !ok {
		return apierr.NotFound("PROJECT_NOT_FOUND", "Unknown project")
	}
	runsOn = strings.TrimSpace(runsOn)
	if runsOn == RunsOnDefault {
		return p.store.ClearWorkerHostPlacement(ctx, id)
	}
	placement, err := p.placementFor(ctx, runsOn, pool)
	if err != nil {
		return err
	}
	if _, local := info.localOnly(); local && (placement.Host != "" || len(placement.Pool) > 0) {
		return apierr.Invalid("WORKER_PLACEMENT_PROJECT_LOCAL_ONLY", "A server cannot run this project's workers: it needs a single git repository with an origin", nil)
	}
	placement.ProjectID = id
	return p.store.SetWorkerHostPlacement(ctx, placement)
}

// placementFor checks a choice: a pool must name one or more known servers,
// and only a pool may name any.
func (p *Placer) placementFor(ctx context.Context, runsOn string, pool []string) (domain.WorkerHostPlacement, error) {
	if runsOn != RunsOnPool {
		if len(pool) > 0 {
			return domain.WorkerHostPlacement{}, apierr.Invalid("WORKER_PLACEMENT_INVALID", `Only "pool" takes a list of servers`, nil)
		}
		host, err := p.hostFor(ctx, runsOn)
		return domain.WorkerHostPlacement{Host: host}, err
	}
	members := make([]string, 0, len(pool))
	for _, name := range pool {
		name = strings.TrimSpace(name)
		if name == "" || slices.Contains(members, name) {
			continue
		}
		if _, err := p.hostFor(ctx, name); err != nil || name == RunsOnLocal || name == RunsOnPool {
			if err == nil {
				err = apierr.Invalid("WORKER_PLACEMENT_INVALID", "A pool lists servers by name", nil)
			}
			return domain.WorkerHostPlacement{}, err
		}
		members = append(members, name)
	}
	if len(members) == 0 {
		return domain.WorkerHostPlacement{}, apierr.Invalid("WORKER_PLACEMENT_POOL_EMPTY", "A pool needs at least one server", nil)
	}
	slices.Sort(members)
	return domain.WorkerHostPlacement{Pool: members}, nil
}

func (p *Placer) hostFor(ctx context.Context, runsOn string) (string, error) {
	switch runsOn {
	case "":
		return "", apierr.Invalid("WORKER_PLACEMENT_INVALID", `Say where work runs: "local" or a server name`, nil)
	case RunsOnLocal:
		return "", nil
	}
	if _, ok, err := p.store.GetWorkerHost(ctx, runsOn); err != nil {
		return "", err
	} else if !ok {
		return "", apierr.NotFound("WORKER_HOST_NOT_FOUND", "Unknown worker host")
	}
	return runsOn, nil
}

// Place decides where a spawn runs. It never falls back from a host to this
// computer: whether the host can take the worker is the spawn's concern.
func (p *Placer) Place(ctx context.Context, in PlacementInput) (Placement, error) {
	override := strings.TrimSpace(in.Override)
	if override == RunsOnPool {
		return p.overridePool(ctx, string(in.ProjectID))
	}
	if override != "" && override != RunsOnLocal {
		if _, err := p.hostFor(ctx, override); err != nil {
			return Placement{}, err
		}
		return Placement{Host: override, Reason: PlacementOverride}, nil
	}
	hosts, err := p.store.ListWorkerHosts(ctx)
	if err != nil {
		return Placement{}, err
	}
	if len(hosts) == 0 {
		return Placement{Reason: PlacementNoHosts}, nil
	}
	if override == RunsOnLocal {
		return Placement{Reason: PlacementOverride}, nil
	}
	if reason, local := staysLocal(in); local {
		return Placement{Reason: reason}, nil
	}
	project, ok, err := p.projects.ProjectPlacementInfo(ctx, in.ProjectID)
	if err != nil {
		return Placement{}, err
	}
	if !ok {
		return Placement{}, apierr.NotFound("PROJECT_NOT_FOUND", "Unknown project. Register it with `ao project add`")
	}
	if reason, local := project.localOnly(); local {
		return Placement{Reason: reason}, nil
	}
	if project.DefaultWorkflow && in.Pipeline == nil {
		return Placement{Reason: PlacementPipeline}, nil
	}
	settings, err := p.Settings(ctx)
	if err != nil {
		return Placement{}, err
	}
	return decideBySettings(settings, string(in.ProjectID)), nil
}

// overridePool places a spawn that asks for the pool: the project's pool, or
// the global one, or else every server.
func (p *Placer) overridePool(ctx context.Context, projectID string) (Placement, error) {
	settings, err := p.Settings(ctx)
	if err != nil {
		return Placement{}, err
	}
	pool := settings.poolOf(projectID)
	if len(pool) == 0 {
		hosts, err := p.store.ListWorkerHosts(ctx)
		if err != nil {
			return Placement{}, err
		}
		for _, host := range hosts {
			pool = append(pool, host.Name)
		}
	}
	if len(pool) == 0 {
		return Placement{}, apierr.Invalid("WORKER_PLACEMENT_POOL_EMPTY", "No server is registered, so there is no pool to place the session in", nil)
	}
	return Placement{Pool: pool, Reason: PlacementOverride}, nil
}

// staysLocal reports the first input that keeps a spawn on this computer
// whatever the settings say.
func staysLocal(in PlacementInput) (PlacementReason, bool) {
	switch {
	case in.Kind != "" && in.Kind != domain.KindWorker:
		return PlacementSessionKind, true
	case strings.TrimSpace(string(in.ProjectID)) == "":
		return PlacementStandalone, true
	case in.RequestedOutput != "":
		return PlacementRequestedOutput, true
	case in.Pipeline != nil && in.Pipeline.Mode != domain.PipelineModeNormalWorker:
		return PlacementPipeline, true
	case in.HasAttachments:
		return PlacementAttachments, true
	case in.HasAccount:
		return PlacementAccount, true
	}
	return "", false
}

func decideBySettings(settings PlacementSettings, projectID string) Placement {
	runsOn, reason := settings.Default, PlacementGlobal
	if own, ok := settings.Projects[projectID]; ok {
		runsOn, reason = own, PlacementProject
	}
	switch runsOn {
	case RunsOnLocal:
		return Placement{Reason: reason}
	case RunsOnPool:
		pool := settings.poolOf(projectID)
		if len(pool) == 0 {
			return Placement{Reason: reason}
		}
		return Placement{Pool: pool, Reason: reason}
	}
	return Placement{Host: runsOn, Reason: reason}
}
