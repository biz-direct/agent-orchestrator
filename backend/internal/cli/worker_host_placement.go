package cli

import (
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// workerPlacementView mirrors the daemon's WorkerPlacementView.
type workerPlacementView struct {
	Default  string `json:"default"`
	Projects []struct {
		ProjectID string `json:"projectId"`
		RunsOn    string `json:"runsOn"`
	} `json:"projects"`
}

// spawnPlacementView mirrors the daemon's SpawnPlacement.
type spawnPlacementView struct {
	RunsOn     string `json:"runsOn"`
	WorkerHost string `json:"workerHost,omitempty"`
	Reason     string `json:"reason"`
}

// runsOnLabel names a placement value for people.
func runsOnLabel(runsOn string) string {
	if runsOn == "" || runsOn == "local" {
		return "this Mac"
	}
	return "server " + runsOn
}

// placementLine says where a spawned session runs and why, or "" when no
// server is registered and placement played no part.
func placementLine(p *spawnPlacementView) string {
	if p == nil || p.Reason == "no_hosts" {
		return ""
	}
	why := map[string]string{
		"override":         "chosen for this session",
		"session_kind":     "orchestrators stay on this Mac",
		"standalone":       "standalone sessions stay on this Mac",
		"requested_output": "document sessions stay on this Mac",
		"pipeline":         "pipeline tasks stay on this Mac",
		"attachments":      "sessions with attachments stay on this Mac",
		"account":          "sessions on a chosen agent account stay on this Mac",
		"no_origin":        "the project has no git origin a server can clone",
		"workspace":        "multi-repo workspaces stay on this Mac",
		"project":          "project setting",
		"global":           "global setting",
	}[p.Reason]
	if why == "" {
		why = p.Reason
	}
	return fmt.Sprintf("placed on %s (%s)", runsOnLabel(p.RunsOn), why)
}

func printWorkerPlacement(out io.Writer, view workerPlacementView) error {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "PROJECT\tRUNS ON\n")
	_, _ = fmt.Fprintf(tw, "(default)\t%s\n", runsOnLabel(view.Default))
	for _, p := range view.Projects {
		_, _ = fmt.Fprintf(tw, "%s\t%s\n", p.ProjectID, runsOnLabel(p.RunsOn))
	}
	return tw.Flush()
}

func newWorkerHostPlacementCommand(ctx *commandContext) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "placement",
		Short: "Show where development work runs, globally and per project",
		Long: "New worker sessions that will produce code and a PR run where their project's\n" +
			"placement says, or the global default when the project has no choice of its own.\n" +
			"Orchestrators, document sessions, standalone sessions, pipeline tasks, crews, cues\n" +
			"and automations always stay on this Mac. `ao spawn --local` or\n" +
			"`ao spawn --worker-host <name>` overrides placement for one session.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var view workerPlacementView
			if err := ctx.getJSON(cmd.Context(), "worker-placement", &view); err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), view)
			}
			return printWorkerPlacement(cmd.OutOrStdout(), view)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	cmd.AddCommand(newWorkerHostPlacementSetCommand(ctx))
	return cmd
}

func newWorkerHostPlacementSetCommand(ctx *commandContext) *cobra.Command {
	var project string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "set <local|server|default>",
		Short: "Set where development work runs, globally or with --project for one project",
		Long: "local runs development work on this Mac; a server name runs it on that server.\n" +
			"With --project, default makes the project follow the global choice again.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			runsOn := strings.TrimSpace(args[0])
			project = strings.TrimSpace(project)
			if runsOn == "default" && project == "" {
				return usageError{fmt.Errorf(`"default" needs --project; the global choice is "local" or a server name`)}
			}
			path := "worker-placement/default"
			if project != "" {
				path = "worker-placement/projects/" + url.PathEscape(project)
			}
			var view workerPlacementView
			if err := ctx.putJSON(cmd.Context(), path, map[string]string{"runsOn": runsOn}, &view); err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), view)
			}
			return printWorkerPlacement(cmd.OutOrStdout(), view)
		},
	}
	cmd.Flags().StringVarP(&project, "project", "p", "", "Project id to set; omitted sets the global default")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	return cmd
}
