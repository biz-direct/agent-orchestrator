package workerhost_test

import (
	"context"
	"errors"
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
			err = placer.SetDefault(ctx, set.runsOn)
		} else {
			err = placer.SetProject(ctx, domain.ProjectID(set.project), set.runsOn)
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

	if err := placer.SetProject(ctx, "own-local", "default"); err != nil {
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
		"global default":  placer.SetDefault(ctx, "default"),
		"empty global":    placer.SetDefault(ctx, " "),
		"unknown server":  placer.SetDefault(ctx, "gone"),
		"unknown project": placer.SetProject(ctx, "nope", "vm"),
		"no project":      placer.SetProject(ctx, "", "vm"),
		"project server":  placer.SetProject(ctx, "own-server", "gone"),
		"no origin":       placer.SetProject(ctx, "no-origin", "vm"),
		"workspace":       placer.SetProject(ctx, "workspace", "vm"),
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
