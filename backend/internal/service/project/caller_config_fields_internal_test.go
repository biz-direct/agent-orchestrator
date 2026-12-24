package project

import (
	"context"
	"reflect"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

func operateGrant() context.Context {
	return access.WithCaller(context.Background(), access.Caller{Kind: access.CallerToken, ID: "tok-1", Grant: &access.Grant{Level: access.LevelOperate}})
}

func refusedField(err error, field string) bool {
	var apiErr *apierr.Error
	return errors.As(err, &apiErr) && apiErr.Code == "GRANT_REFUSED" && apiErr.Details["field"] == field
}

// Settings a caller with a grant below manage may not set when it adds a
// project: changing them needs manage. They are listed so that every field is
// classified on purpose.
var grantRefusedAddFields = []string{
	"Env", "Symlinks", "PostCreate", "PreRemove",
	"AgentRules", "AgentRulesFile", "OrchestratorRules", "OrchestratorRulesFile",
	"SkipGlobalOrchestratorRules", "SkipGlobalWorkerRules",
	"AgentConfig", "SmartRouting", "ReviewerRouting", "TrackerIntake",
	"ContainerReap", "AutoPark", "WorkersRequestReview",
	"DefaultPipeline", "TrustPipelineCommands", "DefaultCrew",
	"BrowserTemporary", "Attribution",
	"ReviewerRules", "ReviewerRulesFile", "Identity", "DoneReports", "SilentWorkers",
	"Paused", "Routines", "Digest", "Retention",
}

var grantRefusedRoleAgentFields = []string{"TerminateOnPRMerge", "Launch"}

// Every field of ProjectConfig and of a role's AgentConfig is either allowed
// for an add by a grant below manage or refused. A field added later fails
// here until someone decides which; until then the check refuses it.
func TestEveryProjectSettingIsClassifiedForGrantAdds(t *testing.T) {
	classify := func(t *testing.T, kind reflect.Type, allowed map[string]bool, refused []string) {
		t.Helper()
		known := map[string]bool{}
		for _, name := range refused {
			if allowed[name] {
				t.Errorf("%s.%s is both allowed and refused", kind.Name(), name)
			}
			known[name] = true
		}
		for name := range allowed {
			known[name] = true
		}
		fields := map[string]bool{}
		for i := range kind.NumField() {
			name := kind.Field(i).Name
			fields[name] = true
			if !known[name] {
				t.Errorf("%s.%s is new: add it to grantAddFields if an add by an operate grant may set it, or to the refused list", kind.Name(), name)
			}
		}
		for name := range known {
			if !fields[name] {
				t.Errorf("%s.%s is classified but no longer exists", kind.Name(), name)
			}
		}
	}
	classify(t, reflect.TypeOf(domain.ProjectConfig{}), grantAddFields, grantRefusedAddFields)
	classify(t, reflect.TypeOf(domain.AgentConfig{}), grantRoleAgentFields, grantRefusedRoleAgentFields)
}

// Each refused setting, set alone, is refused by name; nothing is refused by
// being left out.
func TestEachRefusedSettingIsRefusedByName(t *testing.T) {
	kind := reflect.TypeOf(domain.ProjectConfig{})
	for _, name := range grantRefusedAddFields {
		var cfg domain.ProjectConfig
		field := reflect.ValueOf(&cfg).Elem().FieldByName(name)
		setNonZero(t, field)
		err := CheckCallerProjectConfig(operateGrant(), &cfg)
		structField, _ := kind.FieldByName(name)
		if want := jsonName(structField); !refusedField(err, want) {
			t.Errorf("%s set: err = %v, want GRANT_REFUSED for %s", name, err, want)
		}
	}
}

// setNonZero gives field some non-zero value of its type.
func setNonZero(t *testing.T, field reflect.Value) {
	t.Helper()
	switch field.Kind() {
	case reflect.String:
		field.SetString("x")
	case reflect.Bool:
		field.SetBool(true)
	case reflect.Slice:
		field.Set(reflect.MakeSlice(field.Type(), 1, 1))
	case reflect.Int, reflect.Int64, reflect.Int32:
		field.SetInt(1)
	case reflect.Map:
		m := reflect.MakeMap(field.Type())
		m.SetMapIndex(reflect.Zero(field.Type().Key()), reflect.Zero(field.Type().Elem()))
		field.Set(m)
	case reflect.Pointer:
		field.Set(reflect.New(field.Type().Elem()))
	case reflect.Struct:
		for i := range field.NumField() {
			if field.Type().Field(i).IsExported() {
				inner := field.Field(i)
				switch inner.Kind() {
				case reflect.String, reflect.Bool, reflect.Slice, reflect.Map, reflect.Pointer, reflect.Int, reflect.Int64, reflect.Int32:
					setNonZero(t, inner)
					return
				}
			}
		}
		t.Fatalf("cannot set a struct %s", field.Type())
	default:
		t.Fatalf("cannot set a %s", field.Kind())
	}
}

// Role settings: the agent and model may be named, and a mode of accept-edits
// or auto. Unreal Agent, bypass and default (full access for Codex, and the
// role's mode applies to any agent started later) may not, nor any other
// agent setting.
func TestGrantAddRoleSettings(t *testing.T) {
	yes := true
	for _, tc := range []struct {
		name    string
		role    domain.RoleOverride
		refused string
	}{
		{name: "agent and model", role: domain.RoleOverride{Harness: domain.HarnessCodex, AgentConfig: domain.AgentConfig{Model: "gpt-5", Effort: "high", Permissions: domain.PermissionModeAuto}}},
		{name: "Unreal", role: domain.RoleOverride{Harness: domain.HarnessUnreal}, refused: "worker.agent"},
		{name: "Codex in default (full access)", role: domain.RoleOverride{Harness: domain.HarnessCodex, AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeDefault}}, refused: "worker.agentConfig.permissions"},
		{name: "no agent, default", role: domain.RoleOverride{AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeDefault}}, refused: "worker.agentConfig.permissions"},
		{name: "Claude Code in default: another agent may start under it", role: domain.RoleOverride{Harness: domain.HarnessClaudeCode, AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeDefault}}, refused: "worker.agentConfig.permissions"},
		{name: "Codex in accept-edits", role: domain.RoleOverride{Harness: domain.HarnessCodex, AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeAcceptEdits}}},
		{name: "no agent, auto", role: domain.RoleOverride{AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeAuto}}},
		{name: "bypass", role: domain.RoleOverride{AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeBypassPermissions}}, refused: "worker.agentConfig.permissions"},
		{name: "archive on merge", role: domain.RoleOverride{AgentConfig: domain.AgentConfig{TerminateOnPRMerge: &yes}}, refused: "worker.agentConfig.terminateOnPrMerge"},
	} {
		err := CheckCallerProjectConfig(operateGrant(), &domain.ProjectConfig{Worker: tc.role})
		if (tc.refused == "" && err != nil) || (tc.refused != "" && !refusedField(err, tc.refused)) {
			t.Errorf("%s: err = %v, want refused %q", tc.name, err, tc.refused)
		}
	}
	if err := CheckCallerProjectConfig(operateGrant(), &domain.ProjectConfig{Reviewers: []domain.ReviewerConfig{{Harness: domain.ReviewerCodex, AgentConfig: domain.AgentConfig{Model: "m"}}}}); !refusedField(err, "reviewers[0].agentConfig") {
		t.Errorf("reviewer agent settings: err = %v", err)
	}
}

// An archived project added again by an operate grant may repeat its old
// settings but not change one.
func TestGrantReAddKeepsTheOldSettings(t *testing.T) {
	prior := domain.ProjectConfig{
		DefaultBranch: "main", PostCreate: []string{"make setup"},
		Worker: domain.RoleOverride{Harness: domain.HarnessClaudeCode, AgentConfig: domain.AgentConfig{Model: "opus", Permissions: domain.PermissionModeDefault}},
	}
	for _, tc := range []struct {
		name    string
		request *domain.ProjectConfig
		refused string
	}{
		{name: "no settings"},
		{name: "the same agent", request: &domain.ProjectConfig{Worker: domain.RoleOverride{Harness: domain.HarnessClaudeCode}}},
		{name: "the same branch", request: &domain.ProjectConfig{DefaultBranch: "main"}},
		{name: "another agent", request: &domain.ProjectConfig{Worker: domain.RoleOverride{Harness: domain.HarnessCodex}}, refused: "worker.agent"},
		{name: "a looser mode", request: &domain.ProjectConfig{Worker: domain.RoleOverride{AgentConfig: domain.AgentConfig{Permissions: domain.PermissionModeAuto}}}, refused: "worker.agentConfig.permissions"},
		{name: "another branch", request: &domain.ProjectConfig{DefaultBranch: "dev"}, refused: "defaultBranch"},
	} {
		err := checkGrantReAdd(operateGrant(), tc.request, prior)
		if (tc.refused == "" && err != nil) || (tc.refused != "" && !refusedField(err, tc.refused)) {
			t.Errorf("%s: err = %v, want refused %q", tc.name, err, tc.refused)
		}
	}
	if err := checkGrantReAdd(context.Background(), &domain.ProjectConfig{DefaultBranch: "dev"}, prior); err != nil {
		t.Errorf("the desktop: %v", err)
	}
}
