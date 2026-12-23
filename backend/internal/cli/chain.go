package cli

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/spf13/cobra"
)

type issueChainStartDTO struct {
	Next        []int `json:"next,omitempty"`
	FreshWorker bool  `json:"freshWorker,omitempty"`
}

type issueChainStatusDTO struct {
	ID           string `json:"id"`
	WorkerID     string `json:"workerId"`
	Issue        int    `json:"issue"`
	PendingIssue int    `json:"pendingIssue,omitempty"`
	Remaining    []int  `json:"remaining,omitempty"`
	Paused       bool   `json:"paused"`
	Finished     bool   `json:"finished"`
	Reason       string `json:"reason"`
}

func newIssueChainCommand(ctx *commandContext) *cobra.Command {
	root := &cobra.Command{
		Use:   "chain",
		Short: "Opt a GitHub issue worker into serial handoffs after PR merges",
		Long:  "Use the starting worker's session ID for the lifetime of the chain, even with --fresh-worker.",
	}
	var in issueChainStartDTO
	start := newIssueChainAction(ctx, "start", "Enable auto-advance for an existing issue worker", http.MethodPost, func() any { return in })
	start.Flags().IntSliceVar(&in.Next, "next", nil, "Ordered next issue numbers (defaults to GitHub blocked-by links)")
	start.Flags().BoolVar(&in.FreshWorker, "fresh-worker", false, "Start a new worker on this machine for each next issue")
	root.AddCommand(start,
		newIssueChainAction(ctx, "status", "Show the chain's current issue and handoff status", http.MethodGet, nil),
		newIssueChainAction(ctx, "pause", "Pause future handoffs", http.MethodPut, func() any { return map[string]bool{"paused": true} }),
		newIssueChainAction(ctx, "resume", "Resume future handoffs", http.MethodPut, func() any { return map[string]bool{"paused": false} }),
	)
	return root
}

func newIssueChainAction(ctx *commandContext, name, short, method string, input func() any) *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   name + " <starting-session>",
		Short: short,
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "sessions/" + url.PathEscape(args[0]) + "/issue-chain"
			var out issueChainStatusDTO
			var body any
			if input != nil {
				body = input()
			}
			if err := ctx.doJSON(cmd.Context(), method, path, body, &out); err != nil {
				return err
			}
			if jsonOut {
				return writeJSON(cmd.OutOrStdout(), out)
			}
			state := "active"
			switch {
			case out.Finished:
				state = "ended"
			case out.Paused:
				state = "paused"
			}
			text := fmt.Sprintf("%s: %s · issue #%d · worker %s\n%s\n", out.ID, state, out.Issue, out.WorkerID, out.Reason)
			if out.PendingIssue != 0 {
				text += fmt.Sprintf("Pending issue: #%d\n", out.PendingIssue)
			}
			_, err := fmt.Fprint(cmd.OutOrStdout(), text)
			return err
		},
	}
	markJSON(cmd).Flags().BoolVar(&jsonOut, "json", false, "Output JSON")
	return cmd
}
