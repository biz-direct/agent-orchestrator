package sessionmanager

import (
	"context"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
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

// attachedApprovalMode is the approval mode a workflow step or crew role on
// agent starts with: its owner's current mode, carried by meaning
// (attachedPermission). what names the session for the refusal.
func (m *Manager) attachedApprovalMode(ctx context.Context, owner domain.SessionRecord, project domain.ProjectConfig, agent domain.AgentHarness, what string) (domain.PermissionMode, error) {
	ownerMode, err := m.ownerRunningMode(ctx, owner, project)
	if err != nil {
		return "", err
	}
	var available []domain.PermissionMode
	if lister, ok := m.chat.(chatPermissionModeLister); ok {
		if modes, lerr := lister.PermissionModes(ctx, agent); lerr == nil {
			available = modes
		}
	}
	if mode, ok := attachedPermission(owner.Harness, ownerMode, agent, available); ok {
		return mode, nil
	}
	return "", errors.Errorf("%w: %s runs on %s, which has no approval mode that asks as often as the task's %q on %s; give the %s another agent, or start the task in %q or a wider approval mode",
		ports.ErrAttachedApprovalMode, what, harnessName(agent), ports.NormalizePermissionMode(ownerMode), harnessName(owner.Harness), what, strictestMeaning(agent, available))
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
			return "", errors.Errorf("load owner conversation %s: %w", owner.ID, err)
		}
	}
	return mode, nil
}
