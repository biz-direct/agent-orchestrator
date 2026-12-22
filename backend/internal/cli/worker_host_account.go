package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type workerHostCodexAccount struct {
	ID       string                     `json:"id"`
	Name     string                     `json:"name"`
	Email    string                     `json:"email"`
	Kind     domain.AgentAccountKind    `json:"kind"`
	Device   bool                       `json:"device"`
	LoggedIn bool                       `json:"loggedIn"`
	SignedIn bool                       `json:"signedIn"`
	Default  bool                       `json:"default"`
	Limits   *domain.AgentAccountLimits `json:"limits"`
}

type workerHostAccountAdd struct {
	ID         string                  `json:"id"`
	Status     string                  `json:"status"`
	LoginURL   string                  `json:"loginUrl"`
	DeviceCode string                  `json:"deviceCode"`
	Account    *workerHostCodexAccount `json:"account"`
}

func newWorkerHostAccountCommand(ctx *commandContext) *cobra.Command {
	root := &cobra.Command{Use: "account", Short: "Manage saved Codex accounts on a paired server"}
	root.AddCommand(&cobra.Command{
		Use:   "ls <server>",
		Short: "List the server's Codex accounts and remaining usage",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var result struct {
				Accounts []workerHostCodexAccount `json:"accounts"`
			}
			if err := ctx.getJSON(cmd.Context(), workerHostAccountsPath(args[0]), &result); err != nil {
				return err
			}
			return printWorkerHostAccounts(cmd.OutOrStdout(), result.Accounts)
		},
	})
	var account string
	add := &cobra.Command{
		Use:   "add <server> --account <mac-account>",
		Short: "Sign a paired server in to one of this computer's saved Codex accounts",
		Long:  "Start the server's own Codex device sign-in and approve it in your browser. This computer's login is never sent. Ctrl-C cancels a pending sign-in.",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(account) == "" {
				return usageError{fmt.Errorf("--account is required: choose a saved Codex account by ID, name or email")}
			}
			return runWorkerHostAccountAdd(cmd, ctx, args[0], account)
		},
	}
	add.Flags().StringVar(&account, "account", "", "Saved local Codex account ID, name or email")
	root.AddCommand(
		add,
		newWorkerHostAccountChange(ctx, "default", "Set the default Codex account for new workers on the server", http.MethodPost, "/default"),
		newWorkerHostAccountChange(ctx, "rm", "Remove a saved Codex account and stop its running agents on the server", http.MethodDelete, ""),
	)
	return root
}

var workerHostAccountStdinIsTerminal = func(in io.Reader) bool {
	file, ok := in.(*os.File)
	return ok && term.IsTerminal(file.Fd())
}

func newWorkerHostAccountChange(ctx *commandContext, name, description, method, suffix string) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   name + " <server> <account>",
		Short: description,
		Long:  description + ". Use the server account ID. A unique name or email also works for saved sign-ins.",
		Args:  usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(args[1]) == "" {
				return usageError{fmt.Errorf("choose a server Codex account by ID, name or email")}
			}
			if method == http.MethodDelete && !yes {
				if !workerHostAccountStdinIsTerminal(cmd.InOrStdin()) {
					return usageError{fmt.Errorf("removing a server Codex account without a terminal requires --yes")}
				}
				confirmed, err := confirmTyped(cmd, fmt.Sprintf("Remove Codex account %q from server %q? Workers using it will stop. Type yes to confirm: ", args[1], args[0]))
				if err != nil {
					return err
				}
				if !confirmed {
					_, err := fmt.Fprintln(cmd.OutOrStdout(), "aborted")
					return err
				}
			}
			path := workerHostAccountsPath(args[0]) + "/" + url.PathEscape(args[1]) + suffix
			if err := ctx.doJSON(cmd.Context(), method, path, nil, nil); err != nil {
				return err
			}
			if method == http.MethodDelete {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "Removed Codex account %s from server %s. Stopped workers can reopen on the server's default account.\n", args[1], args[0])
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "Set %s as the default Codex account on server %s.\n", args[1], args[0])
			return err
		},
	}
	if method == http.MethodDelete {
		cmd.Long += " Workers using it will stop. Type yes at the prompt or pass --yes to remove without prompting."
		cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Remove without asking (required without a terminal)")
	}
	return cmd
}

func workerHostAccountsPath(host string) string {
	return "worker-hosts/" + url.PathEscape(host) + "/accounts"
}

func runWorkerHostAccountAdd(cmd *cobra.Command, ctx *commandContext, host, account string) (err error) {
	runCtx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if runCtx.Err() != nil {
		return runCtx.Err()
	}
	path := workerHostAccountsPath(host) + "/add"
	var op workerHostAccountAdd
	if err := ctx.postJSON(context.WithoutCancel(runCtx), path, map[string]string{"account": account}, &op); err != nil {
		return err
	}
	path += "/" + url.PathEscape(op.ID)
	finished := false
	defer func() {
		if finished {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(runCtx), 35*time.Second)
		defer cancel()
		if cancelErr := ctx.deleteJSON(cleanupCtx, path, nil); cancelErr != nil && runCtx.Err() != nil {
			err = fmt.Errorf("sign-in interrupted; could not confirm cancellation: %w", cancelErr)
		}
	}()
	out := cmd.OutOrStdout()
	if _, err := fmt.Fprintf(out, "Starting the Codex account sign-in on server %s (Ctrl-C to stop)...\n", host); err != nil {
		return err
	}
	shown := false
	for op.Status == "running" {
		if runCtx.Err() != nil {
			return runCtx.Err()
		}
		if !shown && op.LoginURL != "" && op.DeviceCode != "" {
			shown = true
			if _, err := fmt.Fprintf(out, "Open %s in a browser here and enter the code %s\nWaiting for the sign-in to finish...\n", op.LoginURL, op.DeviceCode); err != nil {
				return err
			}
		}
		select {
		case <-runCtx.Done():
			return runCtx.Err()
		case <-time.After(workerHostSignInPoll):
		}
		op = workerHostAccountAdd{}
		if err := ctx.getJSON(runCtx, path, &op); err != nil {
			return err
		}
	}
	finished = true
	if op.Status != "succeeded" || op.Account == nil {
		return fmt.Errorf("the Codex account sign-in on server %s did not finish: %s", host, op.Status)
	}
	return printWorkerHostAccounts(out, []workerHostCodexAccount{*op.Account})
}

func printWorkerHostAccounts(out io.Writer, accounts []workerHostCodexAccount) error {
	if len(accounts) == 0 {
		_, err := fmt.Fprintln(out, "No Codex accounts on this server.")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ACCOUNT\tID\tEMAIL\tTYPE\tREADY\tDEFAULT\tUSAGE REMAINING")
	for _, account := range accounts {
		name := account.Name
		if name == "" {
			name = account.ID
		}
		kind, ready := "Saved sign-in", account.SignedIn
		switch {
		case account.Device:
			kind = "CLI login"
			ready = account.LoggedIn || account.SignedIn
		case account.Kind == domain.AgentAccountKindAPIKey:
			kind, ready = "API key", account.LoggedIn
		case account.Kind == domain.AgentAccountKindMetered:
			kind, ready = "Metered", account.LoggedIn
		}
		remaining := "—"
		if account.SignedIn && account.Limits != nil && len(account.Limits.Windows) > 0 {
			windows := make([]string, 0, len(account.Limits.Windows))
			for _, window := range account.Limits.Windows {
				windows = append(windows, fmt.Sprintf("%s: %g%%", domain.SanitizeControlChars(window.Label), max(0, min(100, 100-window.UsedPercent))))
			}
			remaining = strings.Join(windows, ", ")
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%t\t%t\t%s\n", domain.SanitizeControlChars(name), domain.SanitizeControlChars(account.ID), domain.SanitizeControlChars(account.Email), kind, ready, account.Default, remaining)
	}
	return tw.Flush()
}
