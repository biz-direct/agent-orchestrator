package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

// Fork: ao update installs this fork's releases, never upstream's.
const (
	installScriptURL = "https://raw.githubusercontent.com/biz-direct/agent-orchestrator/main/scripts/install.sh"
	updateScript     = `script="$(curl --proto =https --tlsv1.2 -fsSL --retry 3 --connect-timeout 20 --max-time 120 "$1")" || exit
shell="$2"
shift 2
printf '%s\n' "$script" | AO_INSTALL_BASE_URL=https://github.com/biz-direct/agent-orchestrator/releases AO_INSTALL_API_URL=https://api.github.com/repos/biz-direct/agent-orchestrator "$shell" -s -- "$@"`
)

func newUpdateCommand(ctx *commandContext) *cobra.Command {
	return &cobra.Command{
		Use:   "update",
		Short: "Update ao to the newest release",
		Long: "Run the CLI installer again: it downloads the newest release (the newest nightly\n" +
			"when the installed ao is one), checks it, and switches ao to it. A self-hosted\n" +
			"server updates from the computer that added it (Settings > Servers). An ao that\n" +
			"comes with the Orchestrator app updates with the app instead.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			current, ok := ctx.installedByScript()
			if !ok {
				return errors.New("the CLI installer did not install this ao. If it came with the Orchestrator app, update the app")
			}
			version, err := ctx.deps.CommandOutput(cmd.Context(), current, "version")
			if err != nil {
				return fmt.Errorf("read the version of %s: %w", current, err)
			}
			if selfHostedServiceInstalled() {
				return errors.New("this server updates from the computer that added it: Settings > Servers > Update server")
			}
			args := []string{"-c", updateScript, "ao-update", installScriptURL, "sh"}
			if strings.Contains(string(version), "-nightly.") {
				args = append(args, "--nightly")
			}
			return ctx.deps.RunInteractiveCommand(cmd.Context(), "sh", "", args, ctx.deps.In, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}

func selfHostedServiceInstalled() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	file := filepath.Join(home, ".config", "systemd", "user", selfHostedServiceNames[serviceManagerSystemd])
	if runtime.GOOS == "darwin" {
		file = filepath.Join(home, "Library", "LaunchAgents", selfHostedServiceNames[serviceManagerLaunchd])
	}
	_, err = os.Stat(file)
	return err == nil
}

func (c *commandContext) installedByScript() (current string, ok bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	root := filepath.Join(home, ".ao", "host")
	releases, err := filepath.EvalSymlinks(filepath.Join(root, "releases"))
	if err != nil {
		return "", false
	}
	exe, err := c.deps.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	return filepath.Join(root, "current", "resources", "daemon", "ao"), err == nil && strings.HasPrefix(exe, releases+string(filepath.Separator))
}
