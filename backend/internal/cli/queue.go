package cli

import (
	"fmt"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// queuedStartView mirrors the daemon's QueuedStart: a worker start that waits
// for an account with room (ao spawn --queue-until-reset).
type queuedStartView struct {
	ID              string     `json:"id"`
	ProjectID       string     `json:"projectId"`
	ParentSessionID string     `json:"parentSessionId,omitempty"`
	IssueID         string     `json:"issueId,omitempty"`
	DisplayName     string     `json:"displayName,omitempty"`
	Category        string     `json:"category,omitempty"`
	State           string     `json:"state"`
	Reason          string     `json:"reason,omitempty"`
	ResetsAt        *time.Time `json:"resetsAt,omitempty"`
	NextCheckAt     time.Time  `json:"nextCheckAt"`
	ExpiresAt       time.Time  `json:"expiresAt"`
	SessionID       string     `json:"sessionId,omitempty"`
	Server          string     `json:"server,omitempty"`
	ParentEnded     bool       `json:"parentEnded,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
}

// queuedStartLine says what a queued start waits for, in the words the
// desktop uses.
func queuedStartLine(q queuedStartView) string {
	name := strings.TrimSpace(q.DisplayName)
	if name == "" {
		name = q.ID
	}
	switch q.State {
	case "queued", "starting":
		return fmt.Sprintf("queued start %s %q %s (cancel with: ao queue cancel %s)", q.ID, name, queuedStartWhen(q), q.ID)
	case "started":
		return fmt.Sprintf("queued start %s %q started as session %s", q.ID, name, q.SessionID)
	}
	line := fmt.Sprintf("queued start %s %q %s", q.ID, name, q.State)
	if q.Reason != "" {
		line += ": " + q.Reason
	}
	return line
}

func newQueueCommand(ctx *commandContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "queue",
		Short: "List or cancel worker starts waiting for an account with room",
	}
	cmd.AddCommand(newQueueListCommand(ctx), newQueueCancelCommand(ctx))
	return cmd
}

func newQueueListCommand(ctx *commandContext) *cobra.Command {
	var project string
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List queued starts and ended ones not yet dismissed",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path := "queued-starts"
			if p := strings.TrimSpace(project); p != "" {
				path += "?projectId=" + url.QueryEscape(p)
			}
			var res struct {
				QueuedStarts []queuedStartView `json:"queuedStarts"`
			}
			if err := ctx.getJSON(cmd.Context(), path, &res); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeJSON(out, res)
			}
			if len(res.QueuedStarts) == 0 {
				_, err := fmt.Fprintln(out, "no queued starts")
				return err
			}
			tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			if _, err := fmt.Fprintln(tw, "ID\tPROJECT\tSTATE\tNAME\tWHEN / RESULT"); err != nil {
				return err
			}
			for _, q := range res.QueuedStarts {
				if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", q.ID, q.ProjectID, q.State, q.DisplayName, queuedStartWhen(q)); err != nil {
					return err
				}
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "Only this project's queued starts")
	markJSON(cmd).Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	return cmd
}

func queuedStartWhen(q queuedStartView) string {
	switch q.State {
	case "queued", "starting":
		when := "starts when an account has room"
		if q.ResetsAt != nil && !q.ResetsAt.IsZero() {
			when = "starts at " + q.ResetsAt.Local().Format("Mon Jan 2 15:04")
		}
		switch q.Server {
		case "":
			return when
		case "pool":
			return "on a server, " + when
		}
		return "on " + q.Server + ", " + when
	case "started":
		return "session " + q.SessionID
	}
	return q.Reason
}

func newQueueCancelCommand(ctx *commandContext) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <queued-start-id>",
		Short: "Cancel a queued start that has not begun",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var res struct {
				QueuedStart queuedStartView `json:"queuedStart"`
			}
			if err := ctx.postJSON(cmd.Context(), "queued-starts/"+url.PathEscape(strings.TrimSpace(args[0]))+"/cancel", struct{}{}, &res); err != nil {
				return err
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), queuedStartLine(res.QueuedStart))
			return err
		},
	}
}
