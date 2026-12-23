package sessionmanager

import (
	"context"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/pipeline"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// attachedPermission is the approval mode a session on agent takes from an
// owner on ownerAgent that runs in ownerMode: ownerMode itself when it means
// no more on agent than it does for the owner, else the widest mode agent can
// run in (available, strictest first; empty means every mode) that means no
// more. ok is false when agent has no such mode.
func attachedPermission(ownerAgent domain.AgentHarness, ownerMode domain.PermissionMode, agent domain.AgentHarness, available []domain.PermissionMode) (domain.PermissionMode, bool) {
	ceiling := domain.PortablePermissionMode(ownerAgent, ports.NormalizePermissionMode(ownerMode))
	if len(available) == 0 {
		available = ports.PermissionModesStrictestFirst
	}
	runs := func(mode domain.PermissionMode) bool {
		return slices.Contains(available, ports.NormalizePermissionMode(mode)) && effectiveWithin(agent, mode, ceiling)
	}
	if runs(ownerMode) {
		return ownerMode, true
	}
	for i := len(available) - 1; i >= 0; i-- {
		if runs(available[i]) {
			return available[i], true
		}
	}
	return "", false
}

// strictestMeaning is the mode, by AO's meaning, that the strictest of agent's
// modes runs as: what an owner needs at least for agent to take its mode.
func strictestMeaning(agent domain.AgentHarness, available []domain.PermissionMode) domain.PermissionMode {
	if len(available) == 0 {
		available = ports.PermissionModesStrictestFirst
	}
	for _, mode := range ports.PermissionModesStrictestFirst {
		for _, candidate := range available {
			if domain.PortablePermissionMode(agent, candidate) == mode {
				return mode
			}
		}
	}
	return ports.PermissionModeBypassPermissions
}

// attachedApprovalMode is the approval mode a workflow step or crew role
// (kind) on agent starts with: its owner's mode, read now, carried by meaning
// (attachedPermission). A mode that cannot be read refuses.
func (m *Manager) attachedApprovalMode(ctx context.Context, ownerID domain.SessionID, project domain.ProjectConfig, agent domain.AgentHarness, kind string) (domain.PermissionMode, error) {
	owner, err := m.getRecord(ctx, ownerID)
	if err != nil {
		return "", errors.Errorf("read the approval mode of %s: %w", ownerID, err)
	}
	ownerMode, err := m.ownerRunningMode(ctx, owner, project)
	if err != nil {
		return "", err
	}
	return m.carryApprovalMode(ctx, owner.Harness, ownerMode, agent, kind)
}

// carryApprovalMode is attachedPermission for agent with the modes it can run
// in, or the refusal that says what to change.
func (m *Manager) carryApprovalMode(ctx context.Context, ownerAgent domain.AgentHarness, ownerMode domain.PermissionMode, agent domain.AgentHarness, kind string) (domain.PermissionMode, error) {
	if !ownerMode.Valid() {
		return "", errors.Errorf("the task's approval mode %q is not one Orchestrator knows", ownerMode)
	}
	// A driver with no list of modes takes every mode; one whose list cannot
	// be read refuses, so an agent is never given a mode it may not have.
	var available []domain.PermissionMode
	if lister, ok := m.chat.(chatPermissionModeLister); ok {
		modes, err := lister.PermissionModes(ctx, agent)
		if err != nil {
			return "", errors.Errorf("could not check which approval modes %s supports, try again: %w", accountusage.AgentLabel(agent), err)
		}
		available = modes
	}
	if mode, ok := attachedPermission(ownerAgent, ownerMode, agent, available); ok {
		return mode, nil
	}
	return "", &ports.AttachedApprovalRefusal{
		Kind: kind, Agent: accountusage.AgentLabel(agent), OwnerAgent: accountusage.AgentLabel(ownerAgent),
		OwnerMode: ownerMode, Needed: strictestMeaning(agent, available),
	}
}

// ownerRunningMode is the approval mode owner runs in now, by name: its
// chat's setting, else the mode its own resume launches with (the project's
// when it stored none). Empty is its agent's own default.
func (m *Manager) ownerRunningMode(ctx context.Context, owner domain.SessionRecord, project domain.ProjectConfig) (domain.PermissionMode, error) {
	mode := m.importedChatPermissions(ctx, owner, restoredAgentConfig(owner, project).Permissions)
	if conversations, ok := m.store.(conversationSettingsStore); ok {
		conversation, err := conversations.ConversationForSession(ctx, owner.ID)
		switch {
		case err == nil && conversation.Settings.ApprovalMode != "":
			mode = conversation.Settings.ApprovalMode
		case err != nil && !errors.Is(err, domain.ErrNoConversation):
			return "", errors.Errorf("read the approval mode of %s: %w", owner.ID, err)
		}
	}
	return mode, nil
}

// holdWorkflowToStepModes refuses, before anything is created, a worker whose
// workflow (named, else the project's default) has a step on an agent with no
// approval mode within the one the worker starts in. The run reads the same
// files from the project's folder when it starts, and checks again then.
func (m *Manager) holdWorkflowToStepModes(ctx context.Context, cfg ports.SpawnConfig, project domain.ProjectRecord, mode domain.SessionMode, permission domain.PermissionMode) error {
	if !cfg.RecordsPipeline || cfg.Kind != domain.KindWorker || mode != domain.SessionModeChat || !runsWorkflow(cfg.Pipeline, project.Config) || project.Path == "" {
		return nil
	}
	id := ""
	if cfg.Pipeline != nil {
		id = cfg.Pipeline.WorkflowID
	} else if project.Config.DefaultPipeline != nil {
		id = project.Config.DefaultPipeline.WorkflowID
	}
	catalog := pipeline.Discover(project.Path)
	entry, ok := catalog.FindWorkflow(strings.TrimSpace(id))
	if !ok || !entry.Valid || entry.Workflow == nil {
		return nil
	}
	for _, st := range entry.Workflow.Stages {
		profile, found := catalog.FindProfile(st.Profile)
		if st.Kind != pipeline.StageSpecialist || !found || profile.Profile == nil || profile.Profile.Harness == "" {
			continue
		}
		if _, err := m.carryApprovalMode(ctx, cfg.Harness, permission, domain.AgentHarness(profile.Profile.Harness), "step"); err != nil {
			if refusal := (*ports.AttachedApprovalRefusal)(nil); errors.As(err, &refusal) {
				refusal.Name = st.ID
			}
			return errors.Errorf("spawn: workflow %q: %w", id, err)
		}
	}
	return nil
}

// projectNotFound is the error for a project lookup that failed or found none.
func projectNotFound(id domain.ProjectID, err error) error {
	if err != nil {
		return errors.Errorf("load project %s: %w", id, err)
	}
	return errors.Errorf("%w: %s", ErrProjectNotFound, id)
}

// ErrProjectNotFound means a session's project is no longer registered.
var ErrProjectNotFound = errors.New("project not found")
