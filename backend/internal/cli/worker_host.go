package cli

import (
	"bufio"
	"errors"
	"fmt"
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
	Name    string    `json:"name"`
	URL     string    `json:"url"`
	HostID  string    `json:"hostId"`
	AddedAt time.Time `json:"addedAt"`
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
		Short: "Run worker sessions on another machine's AO daemon",
		Long: "Pair this computer with a worker host (another machine running the AO daemon with\n" +
			"`ao remote-host enable`), then start, message, terminate and restore workers there.\n" +
			"A remote worker branches from the project's origin repository: commits that exist\n" +
			"only on this computer are not visible to it. Its reports are delivered to the\n" +
			"project's orchestrator on this computer.",
	}
	root.AddCommand(newWorkerHostAddCommand(ctx))
	root.AddCommand(&cobra.Command{
		Use: "ls", Short: "List paired worker hosts", Args: noArgs,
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
			_, _ = fmt.Fprintln(tw, "NAME\tADDRESS\tHOST ID")
			for _, host := range res.Hosts {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", host.Name, host.URL, host.HostID)
			}
			return tw.Flush()
		},
	})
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

func newWorkerHostAddCommand(ctx *commandContext) *cobra.Command {
	var address string
	var passwordStdin bool
	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Pair this computer with a worker host",
		Long: "Pair with a worker host. On that machine, `ao remote-host status` prints the address\n" +
			"and connection password. Supply the password in " + workerHostPasswordEnv + " or with\n" +
			"--password-stdin; it is exchanged for a scoped credential and not stored.",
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
			body := map[string]string{"name": args[0], "url": address, "password": password}
			if err := ctx.postSetupJSON(cmd.Context(), "worker-hosts", body, &res); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "Paired worker host %s (%s) at %s\n", res.Host.Name, res.Host.HostID, res.Host.URL)
			return err
		},
	}
	cmd.Flags().StringVar(&address, "url", "", "Address of the host's authenticated listener, e.g. http://192.168.1.20:3011 (required)")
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
