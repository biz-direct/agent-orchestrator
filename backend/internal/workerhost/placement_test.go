package workerhost_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

type placementProjects map[domain.ProjectID]workerhost.ProjectPlacementInfo

func (p placementProjects) ProjectPlacementInfo(_ context.Context, id domain.ProjectID) (workerhost.ProjectPlacementInfo, bool, error) {
	info, ok := p[id]
	return info, ok, nil
}

var testProjects = placementProjects{
	"own-server": {HasOrigin: true}, "follows-global": {HasOrigin: true}, "own-local": {HasOrigin: true},
	"workflow":  {HasOrigin: true, DefaultWorkflow: true},
	"no-origin": {}, "workspace": {HasOrigin: true, Workspace: true},
}

func newPlacer(t *testing.T, hosts ...string) (*workerhost.Placer, *sqlite.Store) {
	t.Helper()
	st := sqlitetest.MustOpen(t)
	for _, name := range hosts {
		host := domain.WorkerHost{Name: name, URL: "http://" + name + ":3011", HostID: "h_" + name, Settings: domain.DefaultWorkerHostSettings(), AddedAt: time.Now().UTC()}
		if err := st.InsertWorkerHost(context.Background(), host); err != nil {
			t.Fatal(err)
		}
	}
	return workerhost.NewPlacer(st, testProjects), st
}

func placementCode(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

func TestPlacementPrecedence(t *testing.T) {
	ctx := context.Background()
	placer, st := newPlacer(t, "vm", "big")
	for _, set := range []struct{ project, runsOn string }{
		{"", "vm"}, {"own-server", "big"}, {"own-local", "local"}, {"workflow", "big"},
	} {
		var err error
		if set.project == "" {
			err = placer.SetDefault(ctx, set.runsOn, nil)
		} else {
			err = placer.SetProject(ctx, domain.ProjectID(set.project), set.runsOn, nil)
		}
		if err != nil {
			t.Fatalf("set %q to %q: %v", set.project, set.runsOn, err)
		}
	}
	normalWorker := &domain.PipelineSelection{Mode: domain.PipelineModeNormalWorker}
	workflow := &domain.PipelineSelection{Mode: domain.PipelineModeWorkflow, WorkflowID: "review"}

	cases := []struct {
		name   string
		in     workerhost.PlacementInput
		host   string
		reason workerhost.PlacementReason
	}{
		{"override names a server for an orchestrator", workerhost.PlacementInput{Override: "vm", ProjectID: "own-local", Kind: domain.KindOrchestrator}, "vm", workerhost.PlacementOverride},
		{"override keeps a server project here", workerhost.PlacementInput{Override: "local", ProjectID: "own-server"}, "", workerhost.PlacementOverride},
		{"orchestrators stay here", workerhost.PlacementInput{ProjectID: "own-server", Kind: domain.KindOrchestrator}, "", workerhost.PlacementSessionKind},
		{"standalone stays here", workerhost.PlacementInput{Kind: domain.KindWorker}, "", workerhost.PlacementStandalone},
		{"artifact stays here", workerhost.PlacementInput{ProjectID: "own-server", RequestedOutput: domain.RequestedOutputArtifact}, "", workerhost.PlacementRequestedOutput},
		{"explicit workflow stays here", workerhost.PlacementInput{ProjectID: "own-server", Pipeline: workflow}, "", workerhost.PlacementPipeline},
		{"attachments stay here", workerhost.PlacementInput{ProjectID: "own-server", HasAttachments: true}, "", workerhost.PlacementAttachments},
		{"project default workflow stays here", workerhost.PlacementInput{ProjectID: "workflow"}, "", workerhost.PlacementPipeline},
		{"an explicit normal worker follows the project", workerhost.PlacementInput{ProjectID: "own-server", Pipeline: normalWorker}, "big", workerhost.PlacementProject},
		{"an explicit normal worker overrides a default workflow", workerhost.PlacementInput{ProjectID: "workflow", Pipeline: normalWorker}, "big", workerhost.PlacementProject},
		{"a chosen agent account stays here", workerhost.PlacementInput{ProjectID: "own-server", HasAccount: true}, "", workerhost.PlacementAccount},
		{"project's server", workerhost.PlacementInput{ProjectID: "own-server", Kind: domain.KindWorker}, "big", workerhost.PlacementProject},
		{"project's own local beats a server default", workerhost.PlacementInput{ProjectID: "own-local"}, "", workerhost.PlacementProject},
		{"global default", workerhost.PlacementInput{ProjectID: "follows-global"}, "vm", workerhost.PlacementGlobal},
		{"no origin ignores a server global default", workerhost.PlacementInput{ProjectID: "no-origin"}, "", workerhost.PlacementNoOrigin},
		{"workspace ignores a server global default", workerhost.PlacementInput{ProjectID: "workspace"}, "", workerhost.PlacementWorkspace},
	}
	for _, tc := range cases {
		got, err := placer.Place(ctx, tc.in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Host != tc.host || got.Reason != tc.reason {
			t.Errorf("%s: got %+v, want host %q reason %q", tc.name, got, tc.host, tc.reason)
		}
	}

	if _, err := placer.Place(ctx, workerhost.PlacementInput{Override: "gone", ProjectID: "own-server"}); placementCode(err) != "WORKER_HOST_NOT_FOUND" {
		t.Fatalf("unknown override host: %v", err)
	}
	if _, err := placer.Place(ctx, workerhost.PlacementInput{ProjectID: "nope"}); placementCode(err) != "PROJECT_NOT_FOUND" {
		t.Fatalf("unknown project: %v", err)
	}
	for _, id := range []string{"no-origin", "workspace"} {
		if err := st.SetWorkerHostPlacement(ctx, domain.WorkerHostPlacement{ProjectID: id, Host: "big"}); err != nil {
			t.Fatal(err)
		}
		if got, err := placer.Place(ctx, workerhost.PlacementInput{ProjectID: domain.ProjectID(id)}); err != nil || got.Host != "" {
			t.Fatalf("%s with its own server choice: %+v, %v", id, got, err)
		}
	}

	if err := placer.SetProject(ctx, "own-local", "default", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := placer.Place(ctx, workerhost.PlacementInput{ProjectID: "own-local"}); got.Host != "vm" || got.Reason != workerhost.PlacementGlobal {
		t.Fatalf("project set back to default: %+v", got)
	}

	if _, err := st.DeleteWorkerHost(ctx, "big"); err != nil {
		t.Fatal(err)
	}
	if got, _ := placer.Place(ctx, workerhost.PlacementInput{ProjectID: "own-server"}); got.Host != "" || got.Reason != workerhost.PlacementProject {
		t.Fatalf("project on a removed server should run here: %+v", got)
	}
	settings, err := placer.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Default != "vm" || settings.Projects["own-server"] != "local" || settings.Projects["workflow"] != "local" {
		t.Fatalf("settings after removal: %+v", settings)
	}
}

func TestPlacementWithNoServerIsAlwaysLocal(t *testing.T) {
	ctx := context.Background()
	placer, _ := newPlacer(t)
	for _, in := range []workerhost.PlacementInput{
		{ProjectID: "own-server"},
		{ProjectID: "own-server", Override: "local"},
		{ProjectID: "own-server", Kind: domain.KindOrchestrator},
		{},
	} {
		got, err := placer.Place(ctx, in)
		if err != nil || got.Host != "" || got.Reason != workerhost.PlacementNoHosts {
			t.Fatalf("%+v: got %+v, %v", in, got, err)
		}
	}
	if _, err := placer.Place(ctx, workerhost.PlacementInput{ProjectID: "own-server", Override: "vm"}); placementCode(err) != "WORKER_HOST_NOT_FOUND" {
		t.Fatalf("override to an unknown server: %v", err)
	}
}

func TestPlacementSettingsRefuseBadChoices(t *testing.T) {
	ctx := context.Background()
	placer, _ := newPlacer(t, "vm")
	for name, err := range map[string]error{
		"global default":  placer.SetDefault(ctx, "default", nil),
		"empty global":    placer.SetDefault(ctx, " ", nil),
		"unknown server":  placer.SetDefault(ctx, "gone", nil),
		"unknown project": placer.SetProject(ctx, "nope", "vm", nil),
		"no project":      placer.SetProject(ctx, "", "vm", nil),
		"project server":  placer.SetProject(ctx, "own-server", "gone", nil),
		"no origin":       placer.SetProject(ctx, "no-origin", "vm", nil),
		"workspace":       placer.SetProject(ctx, "workspace", "vm", nil),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	settings, err := placer.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Default != "local" || len(settings.Projects) != 0 {
		t.Fatalf("refused changes were saved: %+v", settings)
	}
}

// A pool choice is kept with its servers in name order, picked by ordinary
// placement and by the "pool" override, and loses a server that is removed.
func TestPlacementPools(t *testing.T) {
	ctx := context.Background()
	placer, st := newPlacer(t, "a", "b", "c")
	if err := placer.SetDefault(ctx, "pool", []string{"c", "a", " a "}); err != nil {
		t.Fatal(err)
	}
	if err := placer.SetProject(ctx, "own-server", "pool", []string{"b", "c"}); err != nil {
		t.Fatal(err)
	}
	if err := placer.SetProject(ctx, "own-local", "local", nil); err != nil {
		t.Fatal(err)
	}
	settings, err := placer.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Default != "pool" || !slices.Equal(settings.DefaultPool, []string{"a", "c"}) ||
		settings.Projects["own-server"] != "pool" || !slices.Equal(settings.ProjectPools["own-server"], []string{"b", "c"}) {
		t.Fatalf("settings = %+v", settings)
	}
	for _, tc := range []struct {
		name   string
		in     workerhost.PlacementInput
		pool   []string
		reason workerhost.PlacementReason
	}{
		{"project pool", workerhost.PlacementInput{ProjectID: "own-server"}, []string{"b", "c"}, workerhost.PlacementProject},
		{"global pool", workerhost.PlacementInput{ProjectID: "follows-global"}, []string{"a", "c"}, workerhost.PlacementGlobal},
		{"override uses the project's pool", workerhost.PlacementInput{ProjectID: "own-server", Override: "pool"}, []string{"b", "c"}, workerhost.PlacementOverride},
		{"override uses the global pool", workerhost.PlacementInput{ProjectID: "follows-global", Override: "pool"}, []string{"a", "c"}, workerhost.PlacementOverride},
		{"override on a local project uses the global pool", workerhost.PlacementInput{ProjectID: "own-local", Override: "pool"}, []string{"a", "c"}, workerhost.PlacementOverride},
		{"an orchestrator stays here", workerhost.PlacementInput{ProjectID: "own-server", Kind: domain.KindOrchestrator}, nil, workerhost.PlacementSessionKind},
	} {
		got, err := placer.Place(ctx, tc.in)
		if err != nil || got.Host != "" || !slices.Equal(got.Pool, tc.pool) || got.Reason != tc.reason {
			t.Errorf("%s: got %+v, %v", tc.name, got, err)
		}
	}
	if err := placer.SetDefault(ctx, "local", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := placer.Place(ctx, workerhost.PlacementInput{ProjectID: "own-local", Override: "pool"}); !slices.Equal(got.Pool, []string{"a", "b", "c"}) {
		t.Fatalf("with no pool configured the override uses every server: %+v", got)
	}

	for _, name := range []string{"b", "c"} {
		if _, err := st.DeleteWorkerHost(ctx, name); err != nil {
			t.Fatal(err)
		}
		settings, _ := placer.Settings(ctx)
		got, _ := placer.Place(ctx, workerhost.PlacementInput{ProjectID: "own-server"})
		if name == "b" && (!slices.Equal(settings.ProjectPools["own-server"], []string{"c"}) || !slices.Equal(got.Pool, []string{"c"})) {
			t.Fatalf("after removing b: %+v, %+v", settings, got)
		}
		if name == "c" && (settings.Projects["own-server"] != "local" || got.Host != "" || len(got.Pool) != 0) {
			t.Fatalf("an emptied pool runs here: %+v, %+v", settings, got)
		}
	}
}

func TestPlacementSettingsRefuseBadPools(t *testing.T) {
	ctx := context.Background()
	placer, _ := newPlacer(t, "vm")
	for name, err := range map[string]error{
		"empty pool":           placer.SetDefault(ctx, "pool", nil),
		"blank pool":           placer.SetDefault(ctx, "pool", []string{" "}),
		"unknown pool server":  placer.SetDefault(ctx, "pool", []string{"vm", "gone"}),
		"local in a pool":      placer.SetDefault(ctx, "pool", []string{"local"}),
		"servers without pool": placer.SetDefault(ctx, "vm", []string{"vm"}),
		"no origin pool":       placer.SetProject(ctx, "no-origin", "pool", []string{"vm"}),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if settings, _ := placer.Settings(ctx); settings.Default != "local" || len(settings.Projects) != 0 {
		t.Fatalf("refused changes were saved: %+v", settings)
	}
}
