package cli

import (
	"context"
	"fmt"
	"net/url"

	"github.com/spf13/cobra"
)

type parkSessionRequest struct {
	Note string `json:"note,omitempty"`
}

// parkSessionResponse mirrors controllers.ParkSessionResponse and
// controllers.WakeSessionResponse.
type parkSessionResponse struct {
	OK        bool       `json:"ok"`
	SessionID string     `json:"sessionId"`
	Session   sessionDTO `json:"session"`
}

func newSessionParkCommand(ctx *commandContext) *cobra.Command {
	var opts sessionOptions
	var note string
	cmd := &cobra.Command{
		Use:   "park <id>",
		Short: "Park a worker: stop its agent and keep its exact conversation",
		Long: "Stop an idle worker's agent to free memory, keeping its worktree, terminal and conversation. " +
			"`ao send` or `ao session wake` resumes it exactly where it left off. " +
			"A worker that is starting, taking a turn, waiting for approval or input, running a terminal command, " +
			"or whose conversation cannot be resumed is refused and left running.",
		Args: oneSessionIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := normalizeSessionID(args[0])
			if err != nil {
				return err
			}
			return ctx.parkOrWakeSession(cmd.Context(), cmd, id, "park", parkSessionRequest{Note: note}, opts)
		},
	}
	addSessionProjectFlag(cmd.Flags(), &opts.project, "Project id to scope the lookup")
	cmd.Flags().StringVar(&note, "note", "", "Why the worker is parked; it reads this when it wakes")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Output as JSON")
	return cmd
}

func newSessionWakeCommand(ctx *commandContext) *cobra.Command {
	var opts sessionOptions
	cmd := &cobra.Command{
		Use:   "wake <id>",
		Short: "Wake a parked worker on its exact conversation",
		Args:  oneSessionIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := normalizeSessionID(args[0])
			if err != nil {
				return err
			}
			return ctx.parkOrWakeSession(cmd.Context(), cmd, id, "wake", struct{}{}, opts)
		},
	}
	addSessionProjectFlag(cmd.Flags(), &opts.project, "Project id to scope the lookup")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Output as JSON")
	return cmd
}

func (c *commandContext) parkOrWakeSession(ctx context.Context, cmd *cobra.Command, id, action string, body any, opts sessionOptions) error {
	if opts.project != "" {
		if _, err := c.fetchScopedSession(ctx, id, opts.project); err != nil {
			return err
		}
	}
	var res parkSessionResponse
	if err := c.postJSON(ctx, "sessions/"+url.PathEscape(id)+"/"+action, body, &res); err != nil {
		return err
	}
	if opts.json {
		return writeJSON(cmd.OutOrStdout(), res)
	}
	verb := "parked"
	if action == "wake" {
		verb = "woke"
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s session %s\n", verb, res.SessionID)
	return err
}
