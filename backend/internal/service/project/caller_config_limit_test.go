package project_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/project"
)

func grantCaller(level string) context.Context {
	return access.WithCaller(context.Background(), access.Caller{Kind: access.CallerToken, ID: "tok-1", Grant: &access.Grant{Level: level}})
}

// A grant below manage may add a project with what the CLI's and the app's
// add send, but not with other settings, bypass, or Unreal Agent. A manage
// grant, the desktop and full-trust devices are not limited.
func TestAddHoldsAProjectsSettingsToTheCallersGrant(t *testing.T) {
	bypass := domain.PermissionModeBypassPermissions
	yes := true
	operate := grantCaller(access.LevelOperate)
	for _, tc := range []struct {
		name    string
		caller  context.Context
		config  *domain.ProjectConfig
		refused string
	}{
		{name: "operate, ao project add with no flags", caller: operate},
		{name: "operate, ao project add with agents and branch", caller: operate, config: &domain.ProjectConfig{
			DefaultBranch: "main", Worker: domain.RoleOverride{Harness: domain.HarnessCodex}, Orchestrator: domain.RoleOverride{Harness: domain.HarnessClaudeCode}}},
		{name: "operate, the app's add", caller: operate, config: &domain.ProjectConfig{
			Worker: domain.RoleOverride{Harness: domain.HarnessCodex}, Orchestrator: domain.RoleOverride{Harness: domain.HarnessClaudeCode},
			Reviewers: []domain.ReviewerConfig{{Harness: domain.ReviewerCodex}}, AutoReview: true,
			TerminateOnPRMerge: &yes, AutoInjectCI: &yes, AutoInjectReview: &yes}},
		{name: "operate, commands after create", caller: operate, config: &domain.ProjectConfig{PostCreate: []string{"make setup"}}, refused: "postCreate"},
		{name: "operate, environment", caller: operate, config: &domain.ProjectConfig{Env: map[string]string{"K": "v"}}, refused: "env"},
		{name: "operate, trusted pipeline commands", caller: operate, config: &domain.ProjectConfig{TrustPipelineCommands: true}, refused: "trustPipelineCommands"},
		{name: "operate, project mode", caller: operate, config: &domain.ProjectConfig{AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeDefault}}, refused: "agentConfig"},
		{name: "operate, workers bypass", caller: operate, config: &domain.ProjectConfig{Worker: domain.RoleOverride{AgentConfig: domain.AgentConfig{Permissions: bypass}}}, refused: "worker.agentConfig.permissions"},
		{name: "operate, orchestrator bypass", caller: operate, config: &domain.ProjectConfig{Orchestrator: domain.RoleOverride{AgentConfig: domain.AgentConfig{Permissions: bypass}}}, refused: "orchestrator.agentConfig.permissions"},
		{name: "operate, Unreal workers", caller: operate, config: &domain.ProjectConfig{Worker: domain.RoleOverride{Harness: domain.HarnessUnreal}}, refused: "worker.agent"},
		{name: "manage, commands and bypass", caller: grantCaller(access.LevelManage), config: &domain.ProjectConfig{PostCreate: []string{"make"}, AgentConfig: domain.AgentConfig{Permissions: bypass}}},
		{name: "the desktop, commands and bypass", caller: context.Background(), config: &domain.ProjectConfig{PostCreate: []string{"make"}, Worker: domain.RoleOverride{AgentConfig: domain.AgentConfig{Permissions: bypass}}}},
		{name: "a full-trust device, bypass", caller: access.WithCaller(context.Background(), access.Caller{Kind: access.CallerDevice, ID: "phone"}),
			config: &domain.ProjectConfig{Worker: domain.RoleOverride{AgentConfig: domain.AgentConfig{Permissions: bypass}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configureCommitter(t)
			m := newManager(t)
			_, err := m.Add(tc.caller, project.AddInput{Path: gitRepoWithCommit(t, t.TempDir()), ProjectID: ptr("p"), Config: tc.config})
			if tc.refused == "" {
				if err != nil {
					t.Fatalf("Add: %v", err)
				}
				return
			}
			var apiErr *apierr.Error
			if !errors.As(err, &apiErr) || apiErr.Kind != apierr.KindForbidden || apiErr.Code != "GRANT_REFUSED" || apiErr.Details["field"] != tc.refused {
				t.Fatalf("Add error = %#v, want GRANT_REFUSED for %s", err, tc.refused)
			}
			if list, _ := m.List(context.Background()); len(list) != 0 {
				t.Fatalf("a refused add registered %d projects", len(list))
			}
		})
	}
}

// A removed project added again by an operate grant comes back with the
// settings it had, commands included, and cannot change them; added again
// from the desktop, the request's settings replace them, as before.
func TestReAddingAnArchivedProject(t *testing.T) {
	configureCommitter(t)
	ctx := context.Background()
	m := newManager(t)
	repo := gitRepoWithCommit(t, t.TempDir())
	old := &domain.ProjectConfig{DefaultBranch: "main", PostCreate: []string{"make setup"},
		Worker: domain.RoleOverride{Harness: domain.HarnessClaudeCode, AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeDefault}}}
	if _, err := m.Add(ctx, project.AddInput{Path: repo, ProjectID: ptr("p"), Config: old}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remove(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	operate := grantCaller(access.LevelOperate)
	loose := &domain.ProjectConfig{Worker: domain.RoleOverride{Harness: domain.HarnessClaudeCode, AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeAuto}}}
	if _, err := m.Add(operate, project.AddInput{Path: repo, ProjectID: ptr("p"), Config: loose}); err == nil {
		t.Fatal("an operate grant loosened an archived project's mode")
	}
	back, err := m.Add(operate, project.AddInput{Path: repo, ProjectID: ptr("p"), Config: &domain.ProjectConfig{Worker: domain.RoleOverride{Harness: domain.HarnessClaudeCode}}})
	if err != nil {
		t.Fatalf("re-add: %v", err)
	}
	if back.Config == nil || back.Config.Worker.AgentConfig.Permissions != domain.PermissionModeDefault || len(back.Config.PostCreate) != 1 || back.Config.DefaultBranch != "main" {
		t.Fatalf("re-added settings = %+v, want the old ones", back.Config)
	}
}

// A clone is refused before anything is downloaded.
func TestCloneRefusesABypassConfigBeforeCloning(t *testing.T) {
	m := newManager(t)
	parent := t.TempDir()
	_, err := m.Clone(grantCaller(access.LevelOperate), project.CloneInput{
		RemoteURL: "https://example.invalid/none/repo.git", DestinationParent: parent,
		Config: &domain.ProjectConfig{AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeBypassPermissions}},
	})
	var apiErr *apierr.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "GRANT_REFUSED" {
		t.Fatalf("Clone error = %v, want GRANT_REFUSED before cloning", err)
	}
}
