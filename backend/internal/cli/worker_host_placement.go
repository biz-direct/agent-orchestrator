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
	Default     string   `json:"default"`
	DefaultPool []string `json:"defaultPool,omitempty"`
	Projects    []struct {
		ProjectID string   `json:"projectId"`
		RunsOn    string   `json:"runsOn"`
		Pool      []string `json:"pool,omitempty"`
	} `json:"projects"`
}

// spawnPlacementView mirrors the daemon's SpawnPlacement.
type spawnPlacementView struct {
	RunsOn     string          `json:"runsOn"`
	WorkerHost string          `json:"workerHost,omitempty"`
	Pool       []string        `json:"pool,omitempty"`
	PoolChoice *poolChoiceView `json:"poolChoice,omitempty"`
	Reason     string          `json:"reason"`
}

// poolChoiceView mirrors the daemon's WorkerPoolChoiceView.
type poolChoiceView struct {
	Pool        []string `json:"pool"`
	Rule        string   `json:"rule"`
	FreeSlots   int      `json:"freeSlots"`
	WorkerLimit int      `json:"workerLimit"`
	HeadroomGB  *float64 `json:"headroomGB,omitempty"`
	Skipped     []struct {
		Host   string `json:"host"`
		Code   string `json:"code"`
		Reason string `json:"reason"`
	} `json:"skipped"`
}

// runsOnLabel names a placement value for people.
func runsOnLabel(runsOn string, pool ...string) string {
	switch runsOn {
	case "", "local":
		return "this Mac"
	case "pool":
		return "the least-loaded server of " + strings.Join(pool, ", ")
	}
	return "server " + runsOn
}

// poolChoiceLine says how a server was picked from a pool.
func poolChoiceLine(choice *poolChoiceView) string {
	rule := "least loaded"
	switch choice.Rule {
	case "round_robin":
		rule = "tied, next in turn"
	case "most_usage":
		rule = "most usage left for Smart Routing's choice"
	}
	line := fmt.Sprintf("%s of pool %s: %d of %d slots were free", rule, strings.Join(choice.Pool, ", "), choice.FreeSlots, choice.WorkerLimit)
	if choice.HeadroomGB != nil {
		line = fmt.Sprintf("%s of pool %s: %.2f GB of memory headroom", rule, strings.Join(choice.Pool, ", "), *choice.HeadroomGB)
	}
	if len(choice.Skipped) > 0 {
		skipped := make([]string, 0, len(choice.Skipped))
		for _, skip := range choice.Skipped {
			skipped = append(skipped, skip.Host+" ("+poolSkipLabel(skip.Code)+")")
		}
		line += "; skipped " + strings.Join(skipped, ", ")
	}
	return line
}

func poolSkipLabel(code string) string {
	switch code {
	case "WORKER_HOST_FULL", "WORKER_HOST_AT_CAPACITY":
		return "full"
	case "WORKER_HOST_UNREACHABLE":
		return "unreachable"
	case "WORKER_HOST_NEEDS_SIGN_IN":
		return "needs sign-in"
	case "WORKER_HOST_NEEDS_UPDATE":
		return "needs update"
	case "ROUTING_MANUAL_CHOICE_REQUIRED":
		return "no approved choice can run there"
	case "AGENT_ACCOUNT_USAGE_EXHAUSTED":
		return "usage used up"
	}
	return "unavailable"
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
	if p.PoolChoice != nil {
		why += "; " + poolChoiceLine(p.PoolChoice)
	}
	return fmt.Sprintf("placed on %s (%s)", runsOnLabel(p.RunsOn, p.Pool...), why)
}

func printWorkerPlacement(out io.Writer, view workerPlacementView) error {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "PROJECT\tRUNS ON\n")
	_, _ = fmt.Fprintf(tw, "(default)\t%s\n", runsOnLabel(view.Default, view.DefaultPool...))
	for _, p := range view.Projects {
		_, _ = fmt.Fprintf(tw, "%s\t%s\n", p.ProjectID, runsOnLabel(p.RunsOn, p.Pool...))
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
			"and automations always stay on this Mac. A pool of servers sends each new worker\n" +
			"to the least-loaded one that can take it. `ao spawn --local`,\n" +
			"`ao spawn --worker-host <name>` or `ao spawn --worker-host pool` overrides\n" +
			"placement for one session.",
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
	markJSON(cmd).Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	cmd.AddCommand(newWorkerHostPlacementSetCommand(ctx))
	return cmd
}

func newWorkerHostPlacementSetCommand(ctx *commandContext) *cobra.Command {
	var project string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "set <local|server|pool <server>...|default>",
		Short: "Set where development work runs, globally or with --project for one project",
		Long: "local runs development work on this Mac; a server name runs it on that server;\n" +
			"pool followed by server names runs each new worker on the least-loaded of them.\n" +
			"With --project, default makes the project follow the global choice again.",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			runsOn := strings.TrimSpace(args[0])
			project = strings.TrimSpace(project)
			if runsOn == "default" && project == "" {
				return usageError{fmt.Errorf(`"default" needs --project; the global choice is "local", "pool" or a server name`)}
			}
			body := map[string]any{"runsOn": runsOn}
			switch {
			case runsOn == "pool" && len(args) < 2:
				return usageError{fmt.Errorf(`"pool" needs one or more server names, such as: pool vm big`)}
			case runsOn == "pool":
				body["pool"] = args[1:]
			case len(args) > 1:
				return usageError{fmt.Errorf("only pool takes more than one server name")}
			}
			path := "worker-placement/default"
			if project != "" {
				path = "worker-placement/projects/" + url.PathEscape(project)
			}
			var view workerPlacementView
			if err := ctx.putJSON(cmd.Context(), path, body, &view); err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), view)
			}
			return printWorkerPlacement(cmd.OutOrStdout(), view)
		},
	}
	cmd.Flags().StringVarP(&project, "project", "p", "", "Project id to set; omitted sets the global default")
	markJSON(cmd).Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	return cmd
}
