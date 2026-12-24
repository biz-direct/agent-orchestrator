package claudecode

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// ResolveBinary resolves the executable path for the plugin.
func (p *Plugin) ResolveBinary(ctx context.Context) (string, error) {
	return p.claudeBinary(ctx)
}

// CLIVersion is the installed Claude Code version.
func (p *Plugin) CLIVersion(ctx context.Context) (string, error) {
	binary, err := p.ResolveBinary(ctx)
	if err != nil {
		return "", err
	}
	version, ok := InstalledVersion(ctx, binary)
	if !ok {
		return "", errors.New("the Claude Code version could not be read")
	}
	return version, nil
}
