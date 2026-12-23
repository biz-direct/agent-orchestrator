package project

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// Changing a project's settings needs a manage grant, and so does adding one.
// Should an add or clone be reached below manage, the caller may set only
// what registering a project needs, and what the CLI's and the app's add
// send: these ProjectConfig fields. Every other field, including one added
// later, is refused when it is set.
var grantAddFields = map[string]bool{
	"CanonicalRepoURL": true,
	"DefaultBranch":    true,
	"SessionPrefix":    true,
	"Worker":           true, // the agent and model, see checkGrantRole
	"Orchestrator":     true,
	"Reviewers":        true, // the reviewer agent only
	// The app's add sends the user's onboarding choices for finished work.
	"AutoReview":         true,
	"TerminateOnPRMerge": true,
	"AutoInjectCI":       true,
	"AutoInjectReview":   true,
}

// grantRoleAgentFields are the AgentConfig fields such a caller may set for a
// role; the approval mode only from grantRoleModes.
var grantRoleAgentFields = map[string]bool{
	"Model":        true,
	"DefaultModel": true,
	"Effort":       true,
	"Mode":         true,
	"Permissions":  true,
}

// grantConfigApprovalLimit is the most permissive approval mode a caller
// whose grant is below manage may write into a project's settings. The
// project's mode is the limit such a caller's sessions are held to.
const grantConfigApprovalLimit = ports.PermissionModeAuto

// CheckCallerProjectConfig refuses project settings beyond what registering a
// project needs (grantAddFields) when ctx's caller holds a grant below
// manage, naming the first such field. Adding a project, a clone, a workspace
// and an archived project coming back all call it. The person at the desktop,
// full-trust devices, sessions and manage grants are not limited here.
func CheckCallerProjectConfig(ctx context.Context, cfg *domain.ProjectConfig) error {
	if cfg == nil || !access.BelowLevel(ctx, access.LevelManage) {
		return nil
	}
	value, kind := reflect.ValueOf(*cfg), reflect.TypeOf(*cfg)
	for i := range kind.NumField() {
		field := kind.Field(i)
		if value.Field(i).IsZero() {
			continue
		}
		if !grantAddFields[field.Name] {
			return grantRefused(jsonName(field), "changing it needs a grant at manage")
		}
	}
	for _, role := range []struct {
		name     string
		override domain.RoleOverride
	}{{"worker", cfg.Worker}, {"orchestrator", cfg.Orchestrator}} {
		if err := checkGrantRole(role.name, role.override); err != nil {
			return err
		}
	}
	for i, reviewer := range cfg.Reviewers {
		if !reviewer.AgentConfig.IsZero() {
			return grantRefused(fmt.Sprintf("reviewers[%d].agentConfig", i), "changing it needs a grant at manage")
		}
	}
	return nil
}

// checkGrantRole allows a role's agent (not Unreal Agent, which runs only in
// bypass) and its model, effort, session mode and an approval mode of
// accept-edits or auto (grantRoleModes).
func checkGrantRole(name string, role domain.RoleOverride) error {
	if role.Harness == domain.HarnessUnreal {
		return grantRefused(name+".agent", "Unreal Agent runs only in bypass-permissions, above "+string(grantConfigApprovalLimit))
	}
	value, kind := reflect.ValueOf(role.AgentConfig), reflect.TypeOf(role.AgentConfig)
	for i := range kind.NumField() {
		field := kind.Field(i)
		if !value.Field(i).IsZero() && !grantRoleAgentFields[field.Name] {
			return grantRefused(name+".agentConfig."+jsonName(field), "changing it needs a grant at manage")
		}
	}
	if mode := role.AgentConfig.Permissions; mode != "" && !grantRoleModes[mode] {
		return grantRefused(name+".agentConfig.permissions",
			fmt.Sprintf("%q can mean full access (Codex runs its default mode with no approvals and no sandbox, and any agent may start under a role's mode); a grant below %s may set only accept-edits or auto", mode, access.LevelManage))
	}
	return nil
}

// grantRoleModes are the role approval modes a caller with a grant below
// manage may set. Bypass is above the limit, and default is full access for
// Codex; a role's mode also applies to any agent a spawn or Smart Routing
// starts later, so it cannot be tied to one agent.
var grantRoleModes = map[domain.PermissionMode]bool{
	ports.PermissionModeAcceptEdits: true,
	ports.PermissionModeAuto:        true,
}

// checkGrantReAdd keeps an archived project's settings when a caller with a
// grant below manage adds it again: it comes back with the settings it had.
// The request may repeat them but not change one; a field it sets to another
// value is refused, naming the field.
func checkGrantReAdd(ctx context.Context, request *domain.ProjectConfig, prior domain.ProjectConfig) error {
	if request == nil || !access.BelowLevel(ctx, access.LevelManage) {
		return nil
	}
	if field, changed := changedField("", reflect.ValueOf(*request), reflect.ValueOf(prior)); changed {
		return grantRefused(field, "an archived project comes back with the settings it had, and changing them needs a grant at manage")
	}
	return nil
}

// changedField is the first field request sets to a value other than
// prior's; structs are compared field by field, so a role's agent can repeat
// the old one while its model is left out.
func changedField(prefix string, request, prior reflect.Value) (string, bool) {
	kind := request.Type()
	for i := range kind.NumField() {
		field, got, had := kind.Field(i), request.Field(i), prior.Field(i)
		if !field.IsExported() || got.IsZero() {
			continue
		}
		name := prefix + jsonName(field)
		if got.Kind() == reflect.Struct {
			if inner, changed := changedField(name+".", got, had); changed {
				return inner, true
			}
			continue
		}
		if !reflect.DeepEqual(got.Interface(), had.Interface()) {
			return name, true
		}
	}
	return "", false
}

func grantRefused(field, why string) error {
	return apierr.New(apierr.KindForbidden, "GRANT_REFUSED", fmt.Sprintf("%s: %s", field, why),
		map[string]any{"reason": access.ReasonLevel, "level": access.LevelManage, "field": field})
}

// jsonName is the name field has in the request body.
func jsonName(field reflect.StructField) string {
	if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "" && name != "-" {
		return name
	}
	return field.Name
}
