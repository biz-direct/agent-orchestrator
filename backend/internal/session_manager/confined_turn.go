package sessionmanager

import (
	"context"
	"os"
	"path/filepath"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionenv"
)

type chatConfinedTurnRunner interface {
	RunConfinedTurn(context.Context, domain.AgentHarness, ports.ChatStartConfig, string) (ports.ChatConfinedTurn, error)
}

// RunConfinedTurn runs one text-only turn that belongs to no session. It uses
// the provider's own sign-in through the confined environment of background
// tasks, or only req.ScratchEnv under req.ScratchHome for a self-test.
func (m *Manager) RunConfinedTurn(ctx context.Context, req ports.ConfinedTurnRequest) (ports.ChatConfinedTurn, error) {
	runner, ok := m.chat.(chatConfinedTurnRunner)
	if !ok {
		return ports.ChatConfinedTurn{}, ports.ErrChatUnsupported
	}
	releaseHarness, err := m.beginHarnessUse(req.Harness)
	if err != nil {
		return ports.ChatConfinedTurn{}, err
	}
	defer releaseHarness()

	root := filepath.Join(m.dataDir, "background-tasks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return ports.ChatConfinedTurn{}, errors.Errorf("create background task root: %w", err)
	}
	workspace, err := os.MkdirTemp(root, "chief-")
	if err != nil {
		return ports.ChatConfinedTurn{}, errors.Errorf("create confined turn workspace: %w", err)
	}
	defer func() { _ = os.RemoveAll(workspace) }()

	var env map[string]string
	if req.ScratchHome != "" {
		env = sessionenv.ConfineScratch(req.ScratchHome, req.ScratchEnv)
	} else {
		full, err := m.runtimeEnvForHarness("", "", "", nil, req.Harness)
		if err != nil {
			return ports.ChatConfinedTurn{}, err
		}
		if m.agents != nil {
			if agent, found := m.agents.Agent(req.Harness); found {
				m.augmentAgentRuntimeEnv(agent, full)
			}
		}
		env = sessionenv.Confine(full)
	}
	return runner.RunConfinedTurn(ctx, req.Harness, ports.ChatStartConfig{
		DataDir:       m.dataDir,
		WorkspacePath: workspace,
		Env:           env,
		IsolatedEnv:   true,
		Model:         req.Model,
		Permissions:   backgroundTaskPermissions(req.Harness),
		SystemPrompt:  req.SystemPrompt,
	}, req.Prompt)
}

// HarnessVersion is the installed CLI version of harness, when its adapter can read one.
func (m *Manager) HarnessVersion(ctx context.Context, harness domain.AgentHarness) (string, error) {
	if m.agents == nil {
		return "", ports.ErrChatUnsupported
	}
	agent, found := m.agents.Agent(harness)
	if !found {
		return "", ports.ErrChatUnsupported
	}
	versioned, ok := agent.(interface {
		CLIVersion(context.Context) (string, error)
	})
	if !ok {
		return "", ports.ErrChatUnsupported
	}
	return versioned.CLIVersion(ctx)
}
