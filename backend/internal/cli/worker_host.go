package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// workerHostPasswordEnv supplies the pairing password without putting it in argv.
const workerHostPasswordEnv = "AO_WORKER_HOST_PASSWORD" //nolint:gosec // the name of an environment variable, not a credential.

// workerHostView mirrors a paired worker host from the daemon API.
type workerHostView struct {
	Name              string               `json:"name"`
	URL               string               `json:"url"`
	HostID            string               `json:"hostId"`
	AddedAt           time.Time            `json:"addedAt"`
	State             string               `json:"state"`
	StateReason       string               `json:"stateReason,omitempty"`
	LiveWorkers       int                  `json:"liveWorkers"`
	CheckedAt         *time.Time           `json:"checkedAt,omitempty"`
	WorkerLimit       int                  `json:"workerLimit"`
	LimitMode         string               `json:"limitMode"`
	AutoLimit         *workerHostAutoLimit `json:"autoLimit"`
	Capacity          *workerHostCapacity  `json:"capacity"`
	RetentionDays     int                  `json:"retentionDays"`
	IdleNoticeMinutes int                  `json:"idleNoticeMinutes"`
	UpdateCommand     string               `json:"updateCommand,omitempty"`
	Version           string               `json:"version,omitempty"`
	UpdateAvailable   bool                 `json:"updateAvailable"`
	Update            *workerHostUpdate    `json:"update,omitempty"`
	SignIns           []workerHostSignIn   `json:"signIns,omitempty"`
	AutoUpdate        string               `json:"autoUpdate"`
	AutoUpdateStatus  *workerHostAuto      `json:"autoUpdateStatus,omitempty"`
	LastUpdatedAt     *time.Time           `json:"lastUpdatedAt,omitempty"`
	LastUpdatedTo     string               `json:"lastUpdatedTo,omitempty"`
}

type workerHostAutoLimit struct {
	MemoryTarget float64 `json:"memoryTarget"`
	MinFreeGB    float64 `json:"minFreeGB"`
	LoadPerCore  float64 `json:"loadPerCore"`
	MaxWorkers   int     `json:"maxWorkers"`
}

type workerHostCapacity struct {
	Resources struct {
		TotalBytes     uint64  `json:"totalBytes"`
		AvailableBytes uint64  `json:"availableBytes"`
		Load5          float64 `json:"load5"`
		CPUCount       int     `json:"cpuCount"`
	} `json:"resources"`
	FootprintGB    float64 `json:"footprintGB,omitempty"`
	PressureReason string  `json:"pressureReason,omitempty"`
	AdmittedLimit  *int    `json:"admittedLimit,omitempty"`
}

func (c *workerHostCapacity) describe() string {
	r := c.Resources
	line := fmt.Sprintf("%.2f GB available of %.2f GB", float64(r.AvailableBytes)/1e9, float64(r.TotalBytes)/1e9)
	if r.Load5 >= 0 && r.CPUCount > 0 {
		line += fmt.Sprintf(", %.2f five-minute load/core", r.Load5/float64(r.CPUCount))
	}
	if c.PressureReason != "" {
		line += " (under pressure: " + c.PressureReason + ")"
	}
	return line
}

// workerHostAuto mirrors where keeping a host on this computer's release stands.
type workerHostAuto struct {
	State         string     `json:"state"`
	Message       string     `json:"message,omitempty"`
	NextAttemptAt *time.Time `json:"nextAttemptAt,omitempty"`
}

// workerHostSignIn mirrors one sign-in a worker needs on a host.
type workerHostSignIn struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	State string `json:"state"`
	Fix   string `json:"fix,omitempty"`
}

// describeWorkerHostSignIn is one line about a sign-in on a host.
func describeWorkerHostSignIn(hostName string, signIn workerHostSignIn) string {
	switch signIn.State {
	case "signed_in":
		return "signed in"
	case "signed_out":
		if signIn.ID == workerHostRemoteSignInAgent {
			return "signed out; sign in from here with `ao worker-host sign-in " + hostName + " --agent codex`, or run on the server: " + signIn.Fix
		}
		if signIn.Fix != "" {
			return "signed out; run on the server: " + signIn.Fix
		}
		return "signed out; sign in on the server"
	}
	return "could not be checked"
}

// workerHostUpdate mirrors the last update this computer started on a host.
type workerHostUpdate struct {
	State   string   `json:"state"`
	From    string   `json:"from,omitempty"`
	To      string   `json:"to"`
	Path    string   `json:"path"`
	Message string   `json:"message,omitempty"`
	LogTail []string `json:"logTail,omitempty"`
}

// workerHostStateLabel is how the CLI names a worker host state.
func workerHostStateLabel(state string) string {
	switch state {
	case "":
		return "unknown"
	case "needs_sign_in":
		return "needs sign-in"
	case "needs_update":
		return "needs update"
	}
	return state
}

func printWorkerHost(out io.Writer, host workerHostView) error {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "Name:\t%s\n", host.Name)
	_, _ = fmt.Fprintf(tw, "Address:\t%s\n", host.URL)
	_, _ = fmt.Fprintf(tw, "Host ID:\t%s\n", host.HostID)
	_, _ = fmt.Fprintf(tw, "State:\t%s\n", workerHostStateLabel(host.State))
	if host.StateReason != "" {
		_, _ = fmt.Fprintf(tw, "Reason:\t%s\n", host.StateReason)
	}
	if host.Version != "" {
		_, _ = fmt.Fprintf(tw, "Release:\t%s\n", host.Version)
	}
	if host.UpdateAvailable {
		_, _ = fmt.Fprintf(tw, "Update:\tavailable; run ao worker-host update %s\n", host.Name)
	} else if host.UpdateCommand != "" {
		_, _ = fmt.Fprintf(tw, "Update:\trun on the server: %s\n", host.UpdateCommand)
	}
	if u := host.Update; u != nil {
		_, _ = fmt.Fprintf(tw, "Last update:\t%s\n", describeWorkerHostUpdate(*u))
	}
	if host.LastUpdatedAt != nil {
		_, _ = fmt.Fprintf(tw, "Last updated:\t%s to %s\n", host.LastUpdatedAt.Local().Format(time.RFC3339), host.LastUpdatedTo)
	}
	if host.AutoUpdate != "" {
		_, _ = fmt.Fprintf(tw, "Keep updated:\t%s\n", host.AutoUpdate)
	}
	if a := host.AutoUpdateStatus; a != nil {
		line := a.State
		if a.Message != "" {
			line += ": " + a.Message
		}
		if a.NextAttemptAt != nil {
			line += "; next try " + a.NextAttemptAt.Local().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(tw, "Auto update:\t%s\n", line)
	}
	for _, signIn := range host.SignIns {
		_, _ = fmt.Fprintf(tw, "%s:\t%s\n", signIn.Label, describeWorkerHostSignIn(host.Name, signIn))
	}
	if host.CheckedAt != nil {
		_, _ = fmt.Fprintf(tw, "Checked:\t%s\n", host.CheckedAt.Local().Format(time.RFC3339))
	}
	if limit := host.AutoLimit; limit != nil && host.LimitMode == "auto" {
		_, _ = fmt.Fprintf(tw, "Live workers:\t%d\n", host.LiveWorkers)
		_, _ = fmt.Fprintf(tw, "Worker limit:\tauto (%g%% memory target, %.2f GB minimum free)\n", limit.MemoryTarget, limit.MinFreeGB)
		if limit.LoadPerCore > 0 {
			_, _ = fmt.Fprintf(tw, "CPU limit:\t%.2f five-minute load/core\n", limit.LoadPerCore)
		}
		if limit.MaxWorkers > 0 {
			_, _ = fmt.Fprintf(tw, "Hard cap:\t%d workers\n", limit.MaxWorkers)
		}
		if host.Capacity != nil && host.Capacity.FootprintGB > 0 {
			_, _ = fmt.Fprintf(tw, "Worker footprint:\t%.2f GB reserved per start\n", host.Capacity.FootprintGB)
		}
	} else {
		_, _ = fmt.Fprintf(tw, "Live workers:\t%d of %d\n", host.LiveWorkers, host.WorkerLimit)
		_, _ = fmt.Fprintf(tw, "Worker limit:\t%d (this computer's setting; change it with ao worker-host set %s --worker-limit N)\n", host.WorkerLimit, host.Name)
	}
	if host.Capacity != nil {
		_, _ = fmt.Fprintf(tw, "Resources:\t%s\n", host.Capacity.describe())
	}
	_, _ = fmt.Fprintf(tw, "Retention:\t%d days\n", host.RetentionDays)
	_, _ = fmt.Fprintf(tw, "Idle notice:\t%s\n", (time.Duration(host.IdleNoticeMinutes) * time.Minute).String())
	return tw.Flush()
}

func newWorkerHostCommand(ctx *commandContext) *cobra.Command {
	root := &cobra.Command{
		Use:   "worker-host",
		Short: "Pair servers (worker hosts) and run worker sessions on them",
		Long: "Pair this computer with a worker host (another machine running the AO daemon with\n" +
			"its listener on the LAN), then start workers there with `ao worker-host spawn <server>`\n" +
			"or `ao spawn --worker-host <server>`. A remote worker is an ordinary session: `ao send`,\n" +
			"`ao session ls`, `ao session kill` and `ao session restore` work on its id.\n" +
			"`ao worker-host ls` shows each server's state: connected, unreachable, or needs\n" +
			"sign-in when GitHub or a coding agent is not signed in on it.\n" +
			"A remote worker branches from the project's origin repository: commits that exist\n" +
			"only on this computer are not visible to it. Its reports are delivered to the\n" +
			"project's orchestrator on this computer.",
	}
	root.AddCommand(newWorkerHostAddCommand(ctx))
	root.AddCommand(&cobra.Command{
		Use: "ls", Short: "List paired worker hosts with their state", Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var res struct {
				Hosts []workerHostView `json:"hosts"`
			}
			if err := ctx.getJSON(cmd.Context(), "worker-hosts", &res); err != nil {
				return err
			}
			if len(res.Hosts) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "No worker hosts paired. Add one with `ao worker-host add <name> --url <address>`.")
				return err
			}
			return printWorkerHosts(cmd.OutOrStdout(), res.Hosts)
		},
	})
	root.AddCommand(&cobra.Command{
		Use: "show <name>", Short: "Show a worker host's state and settings", Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var res struct {
				Host workerHostView `json:"host"`
			}
			if err := ctx.getJSON(cmd.Context(), "worker-hosts/"+url.PathEscape(args[0]), &res); err != nil {
				return err
			}
			return printWorkerHost(cmd.OutOrStdout(), res.Host)
		},
	})
	root.AddCommand(newWorkerHostRefreshCommand(ctx))
	root.AddCommand(newWorkerHostSignInCommand(ctx))
	root.AddCommand(newWorkerHostAccountCommand(ctx))
	root.AddCommand(newWorkerHostSetCommand(ctx))
	root.AddCommand(newWorkerHostAutoUpdateCommand(ctx))
	root.AddCommand(newWorkerHostUpdateCommand(ctx))
	root.AddCommand(newWorkerHostPlacementCommand(ctx))
	root.AddCommand(newWorkerHostRemoveCommand(ctx))
	root.AddCommand(newWorkerHostProjectCommand(ctx))
	root.AddCommand(newWorkerHostSpawnCommand(ctx))
	return root
}

// printWorkerHosts lists hosts as a table, then how to update each one that
// needs it and how to sign in on each one that needs a sign-in.
func printWorkerHosts(out io.Writer, hosts []workerHostView) error {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tADDRESS\tSTATE\tWORKERS\tREASON")
	for _, host := range hosts {
		slots := fmt.Sprintf("%d/%d", host.LiveWorkers, host.WorkerLimit)
		if host.LimitMode == "auto" {
			if host.Capacity != nil && host.Capacity.AdmittedLimit != nil && host.State != "unreachable" {
				slots = fmt.Sprintf("%d/%d (auto)", host.LiveWorkers, *host.Capacity.AdmittedLimit)
			} else {
				slots = fmt.Sprintf("%d (auto)", host.LiveWorkers)
			}
		}
		detail := host.StateReason
		if host.Capacity != nil {
			if detail != "" {
				detail += ". "
			}
			detail += host.Capacity.describe()
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", host.Name, host.URL, workerHostStateLabel(host.State), slots, detail)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, host := range hosts {
		if host.UpdateAvailable {
			if _, err := fmt.Fprintf(out, "\nServer %s runs an older release; update it with: ao worker-host update %s\n", host.Name, host.Name); err != nil {
				return err
			}
		} else if host.UpdateCommand != "" {
			if _, err := fmt.Fprintf(out, "\nUpdate %s by running on it:\n  %s\n", host.Name, host.UpdateCommand); err != nil {
				return err
			}
		}
	}
	return nil
}

func newWorkerHostRefreshCommand(ctx *commandContext) *cobra.Command {
	return &cobra.Command{
		Use: "refresh [name]", Aliases: []string{"check"},
		Short: "Check a worker host's state now, or every host's",
		Long: "Re-check a worker host now instead of waiting for the next check, which runs every 30 seconds:\n" +
			"whether it answers as itself, its release and whether this computer can update it, its live\n" +
			"workers, and whether GitHub and a coding agent are signed in on it (and how to sign in there if\n" +
			"not). Use it right after signing in on the server, fixing its network or updating it. Without a\n" +
			"name it checks every paired host. Refreshes running at once share one check, and one within a\n" +
			"few seconds of the last shows the state that check recorded.",
		Args: usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				var res struct {
					Hosts []workerHostView `json:"hosts"`
				}
				if err := ctx.postJSON(cmd.Context(), "worker-hosts/refresh", struct{}{}, &res); err != nil {
					return err
				}
				if len(res.Hosts) == 0 {
					_, err := fmt.Fprintln(cmd.OutOrStdout(), "No worker hosts paired. Add one with `ao worker-host add <name> --url <address>`.")
					return err
				}
				if err := printWorkerHosts(cmd.OutOrStdout(), res.Hosts); err != nil {
					return err
				}
				for _, host := range res.Hosts {
					for _, signIn := range host.SignIns {
						if signIn.State != "signed_out" {
							continue
						}
						if _, err := fmt.Fprintf(cmd.OutOrStdout(), "\n%s on %s: %s\n", signIn.Label, host.Name, describeWorkerHostSignIn(host.Name, signIn)); err != nil {
							return err
						}
					}
				}
				return nil
			}
			var res struct {
				Host workerHostView `json:"host"`
			}
			if err := ctx.postJSON(cmd.Context(), "worker-hosts/"+url.PathEscape(args[0])+"/refresh", struct{}{}, &res); err != nil {
				return err
			}
			return printWorkerHost(cmd.OutOrStdout(), res.Host)
		},
	}
}

const workerHostRemoteSignInAgent = "codex"

var workerHostSignInPoll = 2 * time.Second

type workerHostAgentSignIn struct {
	ID         string          `json:"id"`
	Status     string          `json:"status"`
	LoginURL   string          `json:"loginUrl,omitempty"`
	DeviceCode string          `json:"deviceCode,omitempty"`
	Server     *workerHostView `json:"server,omitempty"`
}

func newWorkerHostSignInCommand(ctx *commandContext) *cobra.Command {
	var agent string
	cmd := &cobra.Command{
		Use:   "sign-in <name> --agent codex",
		Short: "Sign a server in to Codex from this computer (no shell on the server)",
		Long: "Start Codex's own device sign-in on a paired server, as `codex login --device-auth` there\n" +
			"would, and print its link and one-time code. Open the link in a browser on this computer,\n" +
			"enter the code and approve. The Codex login is created on the server and never crosses the\n" +
			"network; this computer's own Codex login is never sent. The command waits until the sign-in\n" +
			"finishes, then shows the server re-checked. Ctrl-C stops the sign-in. Only Codex is supported.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if agent != workerHostRemoteSignInAgent {
				return usageError{fmt.Errorf("--agent must be %s: only Codex can be signed in on a server from here", workerHostRemoteSignInAgent)}
			}
			path := "worker-hosts/" + url.PathEscape(args[0]) + "/agents/" + url.PathEscape(agent) + "/sign-in"
			runCtx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			var signIn workerHostAgentSignIn
			if err := ctx.postJSON(runCtx, path, struct{}{}, &signIn); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if _, err := fmt.Fprintf(out, "Starting the Codex sign-in on server %s (Ctrl-C to stop)...\n", args[0]); err != nil {
				return err
			}
			shown := false
			for signIn.Status == "running" {
				if !shown && signIn.LoginURL != "" && signIn.DeviceCode != "" {
					shown = true
					if _, err := fmt.Fprintf(out, "Open %s in a browser here and enter the code %s\nWaiting for the sign-in to finish...\n", signIn.LoginURL, signIn.DeviceCode); err != nil {
						return err
					}
				}
				select {
				case <-runCtx.Done():
				case <-time.After(workerHostSignInPoll):
				}
				if runCtx.Err() == nil {
					if err := ctx.getJSON(runCtx, path+"/"+url.PathEscape(signIn.ID), &signIn); err != nil && runCtx.Err() == nil {
						return err
					}
				}
				if runCtx.Err() != nil {
					_ = ctx.deleteJSON(context.WithoutCancel(runCtx), path+"/"+url.PathEscape(signIn.ID), nil)
					return runCtx.Err()
				}
			}
			if signIn.Status != "succeeded" {
				return fmt.Errorf("the Codex sign-in on server %s did not finish: %s", args[0], strings.ReplaceAll(signIn.Status, "_", " "))
			}
			if _, err := fmt.Fprintf(out, "Server %s is signed in to Codex.\n", args[0]); err != nil {
				return err
			}
			if signIn.Server == nil {
				return nil
			}
			return printWorkerHost(out, *signIn.Server)
		},
	}
	cmd.Flags().StringVar(&agent, "agent", workerHostRemoteSignInAgent, "Coding agent to sign in on the server (only codex)")
	return cmd
}

func newWorkerHostRemoveCommand(ctx *commandContext) *cobra.Command {
	var forget bool
	cmd := &cobra.Command{
		Use: "rm <name>", Aliases: []string{"remove"}, Short: "Forget a worker host that has no live workers",
		Long: "Forget a worker host: its registry entry and stored credential. It is refused while the host has live workers\n" +
			"started from this computer; the refusal lists them, so stop each one (ao session kill <id>) or let it finish first.\n" +
			"Projects and the global default that named the host fall back to this computer. Destroyed workers do not block\n" +
			"removal; their conversation and branch stay on the host, but this computer no longer lists or revives them.\n\n" +
			"--forget is for a host that is gone for good. It is allowed only while the host cannot be reached, and drops its\n" +
			"workers from this computer; anything still running on that machine is left as is.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "worker-hosts/" + url.PathEscape(args[0])
			if forget {
				path += "?forget=true"
			}
			if err := ctx.deleteJSON(cmd.Context(), path, nil); err != nil {
				return err
			}
			verb := "Removed"
			if forget {
				verb = "Forgot"
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s worker host %s\n", verb, args[0])
			return err
		},
	}
	cmd.Flags().BoolVar(&forget, "forget", false, "Forget a host that cannot be reached, with its workers (anything still running there is left as is)")
	return cmd
}

// workerHostProjectReset mirrors the daemon's WorkerHostProjectReset.
type workerHostProjectReset struct {
	Host          string   `json:"host"`
	ProjectID     string   `json:"projectId"`
	HostProjectID string   `json:"hostProjectId"`
	Unregistered  bool     `json:"unregistered"`
	RemovedFolder bool     `json:"removedFolder"`
	EndedWorkers  []string `json:"endedWorkers,omitempty"`
}

func newWorkerHostProjectCommand(ctx *commandContext) *cobra.Command {
	root := &cobra.Command{Use: "project", Short: "Manage a worker host's copies of this computer's projects"}
	var projectID string
	reset := &cobra.Command{
		Use:   "reset <server> --project <id>",
		Short: "Remove a server's copy of a project so the next spawn clones the current origin",
		Long: "Remove a server's copy of a project: the server unregisters its project <server>-<id> and deletes its clone\n" +
			"under ~/ao-projects, and the next spawn there clones the project's current origin. Use it when the project's\n" +
			"origin moved to another repository (WORKER_HOST_PROJECT_MISMATCH). No shell on the server is needed.\n" +
			"It is refused while a worker of the project runs on the server; the refusal lists them, so stop each one\n" +
			"(ao session kill <id>) or let it finish first. It is also refused while a branch in the server's copy has commits\n" +
			"on no remote, such as an ended worker's unpushed branch; the refusal lists them. Ended workers of the project\n" +
			"can no longer be restored afterwards. A server from before worker-host protocol 2 must be updated first (ao worker-host update).",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(projectID) == "" {
				return usageError{errors.New("--project is required")}
			}
			var res workerHostProjectReset
			path := "worker-hosts/" + url.PathEscape(args[0]) + "/projects/" + url.PathEscape(projectID) + "/reset"
			if err := ctx.postJSON(cmd.Context(), path, struct{}{}, &res); err != nil {
				return err
			}
			what := "nothing to remove"
			switch {
			case res.Unregistered && res.RemovedFolder:
				what = "removed the project and its clone"
			case res.Unregistered:
				what = "removed the project"
			case res.RemovedFolder:
				what = "removed the clone"
			}
			out := cmd.OutOrStdout()
			if _, err := fmt.Fprintf(out, "Reset %s on %s (%s); the next spawn there clones the project's current origin\n", res.HostProjectID, res.Host, what); err != nil {
				return err
			}
			if len(res.EndedWorkers) > 0 {
				_, err := fmt.Fprintf(out, "Ended workers that can no longer be restored: %s\n", strings.Join(res.EndedWorkers, ", "))
				return err
			}
			return nil
		},
	}
	reset.Flags().StringVar(&projectID, "project", "", "This computer's project id")
	root.AddCommand(reset)
	return root
}

// workerHostUpdatePoll is how often `ao worker-host update` reads progress.
var workerHostUpdatePoll = 2 * time.Second

// describeWorkerHostUpdate is one line about an update.
func describeWorkerHostUpdate(u workerHostUpdate) string {
	from := u.From
	if from == "" {
		from = "unknown"
	}
	switch u.State {
	case "succeeded":
		return fmt.Sprintf("updated from %s to %s", from, u.To)
	case "failed":
		return fmt.Sprintf("update to %s failed: %s", u.To, u.Message)
	}
	if u.Message != "" {
		return fmt.Sprintf("updating from %s to %s: %s", from, u.To, u.Message)
	}
	return fmt.Sprintf("updating from %s to %s", from, u.To)
}

func newWorkerHostUpdateCommand(ctx *commandContext) *cobra.Command {
	var version string
	var force, noWait bool
	cmd := &cobra.Command{
		Use:   "update <name>",
		Short: "Update a server to this computer's release, from here (no shell on the server)",
		Long: "Tell a paired server to update itself to a release of this fork: this computer's own\n" +
			"release, or --version. The server downloads that release's worker host package, checks its\n" +
			"SHA-256 and installs it in place; its service restarts on the same address, running workers\n" +
			"keep going and the pairing stays. A server whose restart would stop its sessions is refused,\n" +
			"listing them, unless --force. A server from before the update route is started through a\n" +
			"shell terminal on the paired channel, so no SSH is needed. The command waits and shows\n" +
			"progress until the server answers on the new release, or prints why it failed.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]any{}
			if version != "" {
				body["version"] = version
			}
			if force {
				body["force"] = true
			}
			path := "worker-hosts/" + url.PathEscape(args[0])
			var res struct {
				Host workerHostView `json:"host"`
			}
			if err := ctx.postSetupJSON(cmd.Context(), path+"/update", body, &res); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			u := res.Host.Update
			if u == nil {
				return errors.New("the daemon accepted the update but reports none")
			}
			if _, err := fmt.Fprintf(out, "Updating server %s to %s\n", args[0], u.To); err != nil {
				return err
			}
			if noWait {
				_, err := fmt.Fprintf(out, "The update runs on the server; follow it with ao worker-host show %s\n", args[0])
				return err
			}
			last := ""
			for {
				if u.Message != "" && u.Message != last && u.State == "updating" {
					last = u.Message
					if _, err := fmt.Fprintf(out, "  %s\n", u.Message); err != nil {
						return err
					}
				}
				switch u.State {
				case "succeeded":
					_, err := fmt.Fprintf(out, "Server %s now runs %s\n", args[0], u.To)
					return err
				case "failed":
					for _, line := range u.LogTail {
						_, _ = fmt.Fprintf(out, "  | %s\n", line)
					}
					return fmt.Errorf("server %s did not update to %s: %s", args[0], u.To, u.Message)
				}
				select {
				case <-cmd.Context().Done():
					return cmd.Context().Err()
				case <-time.After(workerHostUpdatePoll):
				}
				if err := ctx.getJSON(cmd.Context(), path, &res); err != nil {
					return err
				}
				if res.Host.Update == nil {
					return errors.New("the daemon no longer reports the update")
				}
				u = res.Host.Update
			}
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "Release of this fork to install, e.g. 0.3.3 (default: this computer's release)")
	cmd.Flags().BoolVar(&force, "force", false, "Reinstall the release the server runs, allow an older one, and restart even if that would stop its sessions")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return once the server has accepted the update")
	return cmd
}

// newWorkerHostAutoUpdateCommand shows or sets whether servers are kept on
// this computer's release by default.
func newWorkerHostAutoUpdateCommand(ctx *commandContext) *cobra.Command {
	return &cobra.Command{
		Use:   "auto-update [on|off]",
		Short: "Show or set whether servers are kept on this computer's release by default",
		Long:  "Keep servers on this computer's release: after this computer updates, or when the daemon starts, each server whose own choice is default (see ao worker-host set --auto-update) is updated to this computer's release. It never interrupts a session mid-turn, never downgrades a newer server, and retries a failed update with growing delays. Off until switched on.",
		Args:  usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var res struct {
				AutoUpdate bool `json:"autoUpdate"`
			}
			if len(args) == 0 {
				if err := ctx.getJSON(cmd.Context(), "worker-host-settings", &res); err != nil {
					return err
				}
			} else {
				var on bool
				switch args[0] {
				case "on":
					on = true
				case "off":
				default:
					return usageError{errors.New("usage: ao worker-host auto-update [on|off]")}
				}
				if err := ctx.patchJSON(cmd.Context(), "worker-host-settings", map[string]bool{"autoUpdate": on}, &res); err != nil {
					return err
				}
			}
			state := "off"
			if res.AutoUpdate {
				state = "on"
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "Keep servers updated by default: %s\n", state)
			return err
		},
	}
}

func newWorkerHostSetCommand(ctx *commandContext) *cobra.Command {
	var workerLimit string
	var retentionDays, maxWorkers int
	var memoryTarget, minFreeGB, loadPerCore, footprintGB float64
	var idleNotice time.Duration
	var autoUpdate string
	cmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Change a worker host's worker limit, retention period, idle-notice period or automatic updates",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]any{}
			if cmd.Flags().Changed("worker-limit") {
				if workerLimit == "auto" {
					body["limitMode"] = "auto"
				} else {
					limit, err := strconv.Atoi(workerLimit)
					if err != nil || limit < 1 || limit > 64 {
						return usageError{errors.New("usage: --worker-limit must be auto or a whole number from 1 to 64")}
					}
					body["workerLimit"] = limit
				}
			}
			auto := map[string]any{}
			for _, option := range []struct {
				flag, field     string
				value, min, max float64
			}{
				{"memory-target", "memoryTarget", memoryTarget, 1, 100},
				{"min-free-gb", "minFreeGB", minFreeGB, 0, math.MaxFloat64},
				{"load-per-core", "loadPerCore", loadPerCore, 0, math.MaxFloat64},
				{"worker-footprint-gb", "footprintGB", footprintGB, 0, math.MaxFloat64},
				{"max-workers", "maxWorkers", float64(maxWorkers), 0, 64},
			} {
				if !cmd.Flags().Changed(option.flag) {
					continue
				}
				if !(option.value >= option.min && option.value <= option.max) {
					return usageError{fmt.Errorf("usage: --%s is outside the supported range", option.flag)}
				}
				auto[option.field] = option.value
			}
			if len(auto) > 0 {
				if _, fixed := body["workerLimit"]; fixed {
					return usageError{errors.New("usage: auto options require auto worker limits")}
				}
				body["autoLimit"] = auto
			}
			if cmd.Flags().Changed("retention-days") {
				body["retentionDays"] = retentionDays
			}
			if cmd.Flags().Changed("idle-notice") {
				if idleNotice < time.Minute || idleNotice%time.Minute != 0 {
					return usageError{errors.New("usage: --idle-notice must be a whole number of minutes, such as 90m or 2h")}
				}
				body["idleNoticeMinutes"] = int(idleNotice / time.Minute)
			}
			if cmd.Flags().Changed("auto-update") {
				if autoUpdate != "on" && autoUpdate != "off" && autoUpdate != "default" {
					return usageError{errors.New("usage: --auto-update must be on, off or default")}
				}
				body["autoUpdate"] = autoUpdate
			}
			if len(body) == 0 {
				return usageError{errors.New("usage: pass --worker-limit, --retention-days, --idle-notice, --auto-update or an auto limit option")}
			}
			var res struct {
				Host workerHostView `json:"host"`
			}
			if err := ctx.patchJSON(cmd.Context(), "worker-hosts/"+url.PathEscape(args[0]), body, &res); err != nil {
				return err
			}
			return printWorkerHost(cmd.OutOrStdout(), res.Host)
		},
	}
	cmd.Flags().StringVar(&workerLimit, "worker-limit", "", "Fixed worker limit (1-64) or auto")
	cmd.Flags().Float64Var(&memoryTarget, "memory-target", 80, "Auto limit: maximum used memory percentage")
	cmd.Flags().Float64Var(&minFreeGB, "min-free-gb", 4, "Auto limit: minimum available memory in GB")
	cmd.Flags().Float64Var(&loadPerCore, "load-per-core", 0, "Auto limit: maximum five-minute load per core (0 disables)")
	cmd.Flags().IntVar(&maxWorkers, "max-workers", 0, "Auto limit: hard cap on live workers (0 disables)")
	cmd.Flags().Float64Var(&footprintGB, "worker-footprint-gb", 0, "Auto limit: memory reserved per start in GB (0 learns from recent workers)")
	cmd.Flags().IntVar(&retentionDays, "retention-days", 0, "Days a destroyed worker's conversation and branch are kept on the host (1-3650)")
	cmd.Flags().DurationVar(&idleNotice, "idle-notice", 0, "How long a worker with no PR may stay idle before the orchestrator is told, e.g. 2h")
	cmd.Flags().StringVar(&autoUpdate, "auto-update", "", "Keep this server on this computer's release: on, off, or default to follow ao worker-host auto-update")
	return cmd
}

func newWorkerHostAddCommand(ctx *commandContext) *cobra.Command {
	var address string
	var passwordStdin bool
	var workerLimit int
	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Pair this computer with a worker host",
		Long: "Pair with a worker host by its LAN address; no tunnel is needed. On that machine,\n" +
			"`ao remote --show-password` prints the address and the connection password (its\n" +
			"Password line; a pairing code does not work here). Pairing replaces any earlier\n" +
			"pairing of that host, including one made from another computer. Supply the password\n" +
			"in " + workerHostPasswordEnv + " or with --password-stdin; it is exchanged for a scoped\n" +
			"credential and not stored.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(address) == "" {
				return usageError{errors.New("usage: --url is required")}
			}
			password := os.Getenv(workerHostPasswordEnv)
			if passwordStdin {
				line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if err != nil && line == "" {
					return usageError{errors.New("usage: --password-stdin needs the password on standard input")}
				}
				password = strings.TrimRight(line, "\r\n")
			}
			if password == "" {
				return usageError{fmt.Errorf("usage: set %s or pass --password-stdin", workerHostPasswordEnv)}
			}
			var res struct {
				Host workerHostView `json:"host"`
			}
			body := map[string]any{"name": args[0], "url": address, "password": password}
			if cmd.Flags().Changed("worker-limit") {
				body["workerLimit"] = workerLimit
			}
			if err := ctx.postSetupJSON(cmd.Context(), "worker-hosts", body, &res); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Paired worker host %s\n", res.Host.Name); err != nil {
				return err
			}
			return printWorkerHost(cmd.OutOrStdout(), res.Host)
		},
	}
	cmd.Flags().StringVar(&address, "url", "", "LAN address and port of the host's listener, e.g. 192.168.1.20:3011 (required)")
	cmd.Flags().IntVar(&workerLimit, "worker-limit", 3, "Most live workers the host may run (1-64)")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Read the connection password from standard input")
	return cmd
}

func newWorkerHostSpawnCommand(ctx *commandContext) *cobra.Command {
	cmd := newSpawnCommand(ctx)
	cmd.Use = "spawn <server>"
	cmd.Short = "Start a worker on a server (ao spawn --worker-host <server>)"
	cmd.Long = "Start a worker on a paired server through the normal spawn path. It takes every\n" +
		"`ao spawn` flag and is the same as `ao spawn --worker-host <server>`. The worker is an\n" +
		"ordinary session: `ao send`, `ao session ls`, `ao session kill` and `ao session restore`\n" +
		"work on its id."
	cmd.Args = usageArgs(cobra.ExactArgs(1))
	spawn := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Changed("worker-host") {
			return usageError{errors.New("usage: name the server as the argument, not with --worker-host")}
		}
		if err := cmd.Flags().Set("worker-host", args[0]); err != nil {
			return err
		}
		return spawn(cmd, nil)
	}
	return cmd
}
