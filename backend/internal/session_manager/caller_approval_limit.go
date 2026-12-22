package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// callerApprovalLimit is the most permissive approval mode the verified caller
// of a request may start or switch a session to, and what that limit is, for
// a refusal.
//
// A caller with a grant (an access token; a limited paired device signs in
// with one) stays at or below the project's approval mode for the role, or
// auto when the project sets none, judged by what the agent does with the
// mode (Codex's default is full access, Unreal Agent runs only in bypass). A
// mode it leaves out starts at the limit.
//
// A calling session may not name a mode above the project's mode, or, when
// the project sets none, above its own: the rule a parent session already
// applies, compared by mode name, now whichever parent the request names or
// leaves out, in any project. A mode it leaves out resolves as before. A
// calling session is known only by the header its CLI sends, which any
// process on this computer can set or leave out, so for it this is a
// guardrail that keeps an agent from asking for more than its own mode, not a
// security boundary.
//
// The person at the desktop and full-trust devices have no such limit.
type callerApprovalLimit struct {
	mode  domain.PermissionMode
	limit string
	// grant is a caller with a grant, held to the strict rule.
	grant bool
}

// callerLimit is the limit of ctx's caller for a session whose project and
// role set projectPermission; false when the caller has none.
func (m *Manager) callerLimit(ctx context.Context, projectPermission domain.PermissionMode) (callerApprovalLimit, bool, error) {
	who := access.CallerFrom(ctx)
	grant := who.Grant != nil
	session := !grant && who.Kind == access.CallerSession && who.ID != ""
	if !grant && !session {
		return callerApprovalLimit{}, false, nil
	}
	if projectPermission != "" {
		return callerApprovalLimit{mode: projectPermission, limit: "the project's approval mode", grant: grant}, true, nil
	}
	if grant {
		return callerApprovalLimit{mode: ports.PermissionModeAuto, limit: "the limit for an access grant when the project sets no approval mode", grant: true}, true, nil
	}
	own, err := m.sessionApprovalMode(ctx, domain.SessionID(who.ID))
	if err != nil {
		return callerApprovalLimit{}, false, err
	}
	return callerApprovalLimit{mode: own, limit: "the approval mode of the calling session " + who.ID}, true, nil
}

// sessionApprovalMode is the approval mode session id is set to, by name: its
// chat's setting, else the mode it started with, else auto. An id no session
// has is held to auto.
func (m *Manager) sessionApprovalMode(ctx context.Context, id domain.SessionID) (domain.PermissionMode, error) {
	rec, ok, err := m.store.GetSession(ctx, id)
	if err != nil {
		return "", errors.Errorf("load calling session %s: %w", id, err)
	}
	if !ok {
		return ports.PermissionModeAuto, nil
	}
	return m.storedApprovalMode(ctx, rec)
}

// storedApprovalMode is the mode rec is set to: its chat's setting, else the
// mode it started with, else auto.
func (m *Manager) storedApprovalMode(ctx context.Context, rec domain.SessionRecord) (domain.PermissionMode, error) {
	id := rec.ID
	mode := rec.Metadata.Permissions
	if conversations, ok := m.store.(conversationSettingsStore); ok {
		conversation, err := conversations.ConversationForSession(ctx, id)
		switch {
		case err == nil && conversation.Settings.ApprovalMode != "":
			mode = conversation.Settings.ApprovalMode
		case err != nil && !errors.Is(err, domain.ErrNoConversation):
			return "", errors.Errorf("load calling conversation %s: %w", id, err)
		}
	}
	if mode == "" {
		mode = ports.PermissionModeAuto
	}
	return mode, nil
}

// permissionWithin reports whether mode asks at least as often as ceiling.
func permissionWithin(mode, ceiling domain.PermissionMode) bool {
	mode, ceiling = ports.NormalizePermissionMode(mode), ports.NormalizePermissionMode(ceiling)
	for _, candidate := range ports.PermissionModesStrictestFirst {
		if candidate == mode {
			return true
		}
		if candidate == ceiling {
			return false
		}
	}
	return false
}

// projectApprovalMode is the approval mode the project sets for kind: the
// role's, else the project's; empty when neither does. Harness defaults are
// not part of it.
func projectApprovalMode(kind domain.SessionKind, cfg domain.ProjectConfig) domain.PermissionMode {
	if role := roleOverride(kind, cfg).AgentConfig.Permissions; role != "" {
		return role
	}
	return cfg.AgentConfig.Permissions
}

// effectiveWithin reports whether mode, as harness acts on it, asks at least
// as often as ceiling. Codex's default mode runs with no approvals and no
// sandbox, so it counts as bypass-permissions.
func effectiveWithin(harness domain.AgentHarness, mode, ceiling domain.PermissionMode) bool {
	return permissionWithin(domain.PortablePermissionMode(harness, ports.NormalizePermissionMode(mode)), ceiling)
}

// holdSpawnToCallerLimit keeps a spawn within its caller's limit. resolved is
// the mode the session would start with; requested is the one the request
// named. A calling session is refused only a named mode above the limit. For
// a caller with a grant, a named mode above it is refused, and so is Unreal
// Agent (bypass only); a mode the request left out (a parent's, or a default)
// starts at the limit instead, unless the agent has no mode within it (Codex
// below accept-edits), which is refused too.
func (m *Manager) holdSpawnToCallerLimit(ctx context.Context, cfg *ports.SpawnConfig, resolved *ports.AgentConfig, projectPermission, requested domain.PermissionMode) error {
	limit, ok, err := m.callerLimit(ctx, projectPermission)
	if err != nil || !ok {
		return err
	}
	if !limit.grant {
		if requested == "" || permissionWithin(requested, limit.mode) {
			return nil
		}
		return errors.Errorf("spawn: %w: %q is above %q, %s", ErrSpawnPermissionExceedsPolicy, requested, limit.mode, limit.limit)
	}
	if effectiveWithin(cfg.Harness, resolved.Permissions, limit.mode) {
		return nil
	}
	if requested != "" || cfg.Harness == domain.HarnessUnreal || !effectiveWithin(cfg.Harness, limit.mode, limit.mode) {
		return errors.Errorf("spawn: %w: %s in %q is above %q, %s", ErrSpawnPermissionExceedsPolicy,
			harnessName(cfg.Harness), resolved.Permissions, limit.mode, limit.limit)
	}
	cfg.AgentConfig.Permissions, resolved.Permissions = limit.mode, limit.mode
	return nil
}

// holdWorkflowToCallerLimit refuses a caller with a grant a worker that would
// run a workflow, named or the project's default, in a mode a stage could go
// above the limit with. A stage takes the worker's approval mode by name, on
// its own agent, read from the repository's workflow files when the run
// starts; that agent may be Codex, which runs default with full access, so
// the worker's mode is judged as Codex would run it.
func (m *Manager) holdWorkflowToCallerLimit(ctx context.Context, cfg ports.SpawnConfig, project domain.ProjectConfig, mode domain.SessionMode, resolved, projectPermission domain.PermissionMode) error {
	if !cfg.RecordsPipeline || cfg.Kind != domain.KindWorker || cfg.ProjectID == "" || mode != domain.SessionModeChat || !runsWorkflow(cfg.Pipeline, project) {
		return nil
	}
	limit, ok, err := m.callerLimit(ctx, projectPermission)
	if err != nil || !ok || !limit.grant || effectiveWithin(domain.HarnessCodex, resolved, limit.mode) {
		return err
	}
	return errors.Errorf("spawn: %w: a workflow's stages run in the worker's mode %q, which is full access for Codex, above %q, %s; ask for no workflow (pipeline mode %q), or have the project's approval mode changed",
		ErrSpawnPermissionExceedsPolicy, resolved, limit.mode, limit.limit, domain.PipelineModeNormalWorker)
}

// runsWorkflow reports whether a worker started with the request's pipeline
// choice runs a workflow: the one it names, else the project's default.
func runsWorkflow(sel *domain.PipelineSelection, project domain.ProjectConfig) bool {
	if sel != nil {
		return sel.Mode == domain.PipelineModeWorkflow
	}
	return project.DefaultPipeline != nil && project.DefaultPipeline.Mode == domain.PipelineModeWorkflow
}

func harnessName(harness domain.AgentHarness) string {
	if harness == "" {
		return "the agent"
	}
	return string(harness)
}

// CheckCallerApprovalMode refuses switching session id to the target agent
// with mode when the verified caller may not choose that (callerLimit). A
// calling session is refused only a named mode above its limit. For a caller
// with a grant an empty mode keeps the session's own, which is checked too,
// as the target agent acts on it: Codex runs a default mode with full access.
func (m *Manager) CheckCallerApprovalMode(ctx context.Context, id domain.SessionID, target domain.AgentHarness, mode domain.PermissionMode) error {
	rec, ok, err := m.store.GetSession(ctx, id)
	if err != nil || !ok {
		return err
	}
	project, err := m.loadProject(ctx, rec.ProjectID)
	if err != nil {
		return errors.Errorf("switch: %w", err)
	}
	limit, limited, err := m.callerLimit(ctx, projectApprovalMode(rec.Kind, project.Config))
	if err != nil || !limited {
		return err
	}
	if !limit.grant {
		if mode == "" || permissionWithin(mode, limit.mode) {
			return nil
		}
		return errors.Errorf("switch: %w: %q is above %q, %s", ErrSpawnPermissionExceedsPolicy, mode, limit.mode, limit.limit)
	}
	if mode == "" {
		if mode, err = m.storedApprovalMode(ctx, rec); err != nil {
			return err
		}
	}
	if target == "" {
		target = rec.Harness
	}
	if effectiveWithin(target, mode, limit.mode) {
		return nil
	}
	return errors.Errorf("switch: %w: %s in %q is above %q, %s", ErrSpawnPermissionExceedsPolicy, harnessName(target), mode, limit.mode, limit.limit)
}
