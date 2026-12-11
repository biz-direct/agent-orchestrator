package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// workerHostPasswordEnv supplies the pairing password without putting it in argv.
const workerHostPasswordEnv = "AO_WORKER_HOST_PASSWORD" //nolint:gosec // the name of an environment variable, not a credential.

// workerHostView mirrors a paired worker host from the daemon API.
type workerHostView struct {
	Name              string     `json:"name"`
	URL               string     `json:"url"`
	HostID            string     `json:"hostId"`
	AddedAt           time.Time  `json:"addedAt"`
	State             string     `json:"state"`
	StateReason       string     `json:"stateReason,omitempty"`
	LiveWorkers       int        `json:"liveWorkers"`
	CheckedAt         *time.Time `json:"checkedAt,omitempty"`
	WorkerLimit       int        `json:"workerLimit"`
	RetentionDays     int        `json:"retentionDays"`
	IdleNoticeMinutes int        `json:"idleNoticeMinutes"`
	UpdateCommand     string     `json:"updateCommand,omitempty"`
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
	if host.UpdateCommand != "" {
		_, _ = fmt.Fprintf(tw, "Update:\trun on the server: %s\n", host.UpdateCommand)
	}
	if host.CheckedAt != nil {
		_, _ = fmt.Fprintf(tw, "Checked:\t%s\n", host.CheckedAt.Local().Format(time.RFC3339))
	}
	_, _ = fmt.Fprintf(tw, "Live workers:\t%d of %d\n", host.LiveWorkers, host.WorkerLimit)
	_, _ = fmt.Fprintf(tw, "Worker limit:\t%d\n", host.WorkerLimit)
	_, _ = fmt.Fprintf(tw, "Retention:\t%d days\n", host.RetentionDays)
	_, _ = fmt.Fprintf(tw, "Idle notice:\t%s\n", (time.Duration(host.IdleNoticeMinutes) * time.Minute).String())
	return tw.Flush()
}

// workerHostSessionView mirrors a worker-host session from the daemon API.
type workerHostSessionView struct {
	Host        string `json:"host"`
	ID          string `json:"id"`
	ProjectID   string `json:"projectId"`
	DisplayName string `json:"displayName,omitempty"`
	Status      string `json:"status,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Harness     string `json:"harness,omitempty"`
}

func newWorkerHostCommand(ctx *commandContext) *cobra.Command {
	root := &cobra.Command{
		Use:   "worker-host",
		Short: "Pair servers (worker hosts) and run worker sessions on them",
		Long: "Pair this computer with a worker host (another machine running the AO daemon with\n" +
			"its listener on the LAN), then start, message, terminate and restore workers there.\n" +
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
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "NAME\tADDRESS\tSTATE\tWORKERS\tREASON")
			for _, host := range res.Hosts {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d/%d\t%s\n", host.Name, host.URL, workerHostStateLabel(host.State), host.LiveWorkers, host.WorkerLimit, host.StateReason)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			for _, host := range res.Hosts {
				if host.UpdateCommand != "" {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "\nUpdate %s by running on it:\n  %s\n", host.Name, host.UpdateCommand); err != nil {
						return err
					}
				}
			}
			return nil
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
	root.AddCommand(&cobra.Command{
		Use: "check <name>", Short: "Check a worker host's state now", Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var res struct {
				Host workerHostView `json:"host"`
			}
			if err := ctx.postJSON(cmd.Context(), "worker-hosts/"+url.PathEscape(args[0])+"/check", struct{}{}, &res); err != nil {
				return err
			}
			return printWorkerHost(cmd.OutOrStdout(), res.Host)
		},
	})
	root.AddCommand(newWorkerHostSetCommand(ctx))
	root.AddCommand(&cobra.Command{
		Use: "rm <name>", Short: "Forget a worker host (its sessions keep running there)", Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := ctx.deleteJSON(cmd.Context(), "worker-hosts/"+url.PathEscape(args[0]), nil); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "Removed worker host %s\n", args[0])
			return err
		},
	})
	root.AddCommand(newWorkerHostSpawnCommand(ctx))
	root.AddCommand(&cobra.Command{
		Use: "sessions <name>", Short: "List the sessions this computer started on a worker host", Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var res struct {
				Sessions []workerHostSessionView `json:"sessions"`
			}
			if err := ctx.getJSON(cmd.Context(), "worker-hosts/"+url.PathEscape(args[0])+"/sessions", &res); err != nil {
				return err
			}
			if len(res.Sessions) == 0 {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "No sessions started on %s from this computer.\n", args[0])
				return err
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "SESSION\tNAME\tSTATUS\tBRANCH")
			for _, session := range res.Sessions {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", session.ID, session.DisplayName, session.Status, session.Branch)
			}
			return tw.Flush()
		},
	})
	root.AddCommand(newWorkerHostSendCommand(ctx))
	for _, action := range []struct{ name, short, done string }{
		{"kill", "Terminate a worker on a worker host (its branch is kept)", "Terminated"},
		{"restore", "Restore a terminated worker on a worker host", "Restored"},
	} {
		root.AddCommand(&cobra.Command{
			Use: action.name + " <name> <session>", Short: action.short, Args: usageArgs(cobra.ExactArgs(2)),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := ctx.postSetupJSON(cmd.Context(), workerHostSessionPath(args[0], args[1], action.name), struct{}{}, nil); err != nil {
					return err
				}
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s on %s\n", action.done, args[1], args[0])
				return err
			},
		})
	}
	return root
}

func workerHostSessionPath(host, session, action string) string {
	return "worker-hosts/" + url.PathEscape(host) + "/sessions/" + url.PathEscape(session) + "/" + action
}

func newWorkerHostSetCommand(ctx *commandContext) *cobra.Command {
	var workerLimit, retentionDays int
	var idleNotice time.Duration
	cmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Change a worker host's worker limit, retention period or idle-notice period",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]int{}
			if cmd.Flags().Changed("worker-limit") {
				body["workerLimit"] = workerLimit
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
			if len(body) == 0 {
				return usageError{errors.New("usage: pass --worker-limit, --retention-days or --idle-notice")}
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
	cmd.Flags().IntVar(&workerLimit, "worker-limit", 0, "Most live workers the host may run (1-64)")
	cmd.Flags().IntVar(&retentionDays, "retention-days", 0, "Days a destroyed worker's conversation and branch are kept on the host (1-3650)")
	cmd.Flags().DurationVar(&idleNotice, "idle-notice", 0, "How long a worker with no PR may stay idle before the orchestrator is told, e.g. 2h")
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
			"`ao remote-host status` prints the address and connection password. Pairing replaces\n" +
			"any earlier pairing of that host, including one made from another computer. Supply\n" +
			"the password in " + workerHostPasswordEnv + " or with --password-stdin; it is exchanged\n" +
			"for a scoped credential and not stored.",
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
	var project, name, prompt, harness, model, mode, branch string
	cmd := &cobra.Command{
		Use:   "spawn <name>",
		Short: "Start a worker on a worker host for a project on this computer",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return usageError{errors.New("usage: --name is required")}
			}
			details, err := ctx.resolveSpawnProject(cmd.Context(), project)
			if err != nil {
				return err
			}
			body := map[string]string{"projectId": details.ID, "displayName": name}
			for key, value := range map[string]string{"prompt": prompt, "harness": harness, "model": model, "mode": mode, "branch": branch} {
				if strings.TrimSpace(value) != "" {
					body[key] = value
				}
			}
			var res struct {
				Session workerHostSessionView `json:"session"`
			}
			if err := ctx.postSetupJSON(cmd.Context(), "worker-hosts/"+url.PathEscape(args[0])+"/sessions", body, &res); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Spawned %s on %s\nMessage it with: ao worker-host send %s %s --message \"...\"\n", res.Session.ID, res.Session.Host, res.Session.Host, res.Session.ID)
			return err
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "Project id on this computer (defaults to AO_PROJECT_ID or the current repo's project)")
	cmd.Flags().StringVar(&name, "name", "", "Display name for the worker (required)")
	cmd.Flags().StringVar(&prompt, "prompt", "", "Initial prompt for the worker")
	cmd.Flags().StringVar(&harness, "harness", "", "Agent harness on the host (defaults to the host project's worker agent)")
	cmd.Flags().StringVar(&model, "model", "", "Agent model override")
	cmd.Flags().StringVar(&mode, "mode", "", "Initial session interface: chat or tui")
	cmd.Flags().StringVar(&branch, "branch", "", "Branch for the worker's worktree on the host")
	return cmd
}

func newWorkerHostSendCommand(ctx *commandContext) *cobra.Command {
	var message string
	cmd := &cobra.Command{
		Use: "send <name> <session>", Short: "Send a message to a worker on a worker host", Args: usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(message) == "" {
				return usageError{errors.New("usage: --message is required")}
			}
			body := message
			if sender := strings.TrimSpace(os.Getenv("AO_SESSION_ID")); sender != "" {
				body = "[from " + sender + "] " + body
			}
			if err := ctx.postJSON(cmd.Context(), workerHostSessionPath(args[0], args[1], "send"), map[string]string{"message": body}, nil); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "Sent to %s on %s\n", args[1], args[0])
			return err
		},
	}
	cmd.Flags().StringVar(&message, "message", "", "Message body (required)")
	return cmd
}
