package cli

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type parkSessionRequest struct {
	Note   string     `json:"note,omitempty"`
	WakeAt *time.Time `json:"wakeAt,omitempty"`
}

// wakeAtClockLayouts are the local clock times --wake-at accepts.
var wakeAtClockLayouts = []string{"15:04", "15:04:05", "3:04pm", "3pm"}

// parseWakeAt reads --wake-at as a duration from now, an RFC 3339 time or a
// local clock time today. A time that is not after now is refused.
func parseWakeAt(value string, now time.Time) (time.Time, error) {
	value = strings.TrimSpace(value)
	at, ok := time.Time{}, false
	if d, err := time.ParseDuration(value); err == nil {
		at, ok = now.Add(d), true
	} else if t, err := time.Parse(time.RFC3339, value); err == nil {
		at, ok = t, true
	} else {
		for _, layout := range wakeAtClockLayouts {
			if t, err := time.ParseInLocation(layout, strings.ToLower(value), now.Location()); err == nil {
				at = time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), t.Second(), 0, now.Location())
				ok = true
				break
			}
		}
	}
	if !ok {
		return time.Time{}, fmt.Errorf("invalid --wake-at %q: use a duration such as 30m or 2h, a local clock time such as 15:30, or an RFC 3339 time", value)
	}
	if !at.After(now) {
		return time.Time{}, fmt.Errorf("--wake-at %q is not in the future; for a time on another day use an RFC 3339 time such as %s", value, now.Add(24*time.Hour).Format(time.RFC3339))
	}
	return at, nil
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
	var note, wakeAt string
	cmd := &cobra.Command{
		Use:   "park <id>",
		Short: "Park a worker: stop its agent and keep its exact conversation",
		Long: "Stop an idle worker's agent to free memory, keeping its worktree, terminal and conversation. " +
			"`ao send` or `ao session wake` resumes it exactly where it left off. " +
			"With --wake-at, AO wakes it at that time and delivers the note as its first message; " +
			"running park again on a parked worker sets a new wake time. " +
			"A worker that is starting, taking a turn, waiting for approval or input, running a terminal command, " +
			"or whose conversation cannot be resumed is refused and left running.",
		Args: oneSessionIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := normalizeSessionID(args[0])
			if err != nil {
				return err
			}
			req := parkSessionRequest{Note: note}
			if cmd.Flags().Changed("wake-at") {
				at, err := parseWakeAt(wakeAt, time.Now())
				if err != nil {
					return err
				}
				req.WakeAt = &at
			}
			return ctx.parkOrWakeSession(cmd.Context(), cmd, id, "park", req, opts)
		},
	}
	addSessionProjectFlag(cmd.Flags(), &opts.project, "Project id to scope the lookup")
	cmd.Flags().StringVar(&note, "note", "", "Why the worker is parked; it reads this when it wakes")
	cmd.Flags().StringVar(&wakeAt, "wake-at", "", "Wake it then and deliver the note: a duration (30m, 2h), a local clock time (15:30) or an RFC 3339 time")
	markJSON(cmd).Flags().BoolVar(&opts.json, "json", false, "Output as JSON")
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
	markJSON(cmd).Flags().BoolVar(&opts.json, "json", false, "Output as JSON")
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
	line := fmt.Sprintf("%s session %s", verb, res.SessionID)
	if p := res.Session.Parked; p != nil && p.WakeAt != nil {
		line += "; it wakes at " + p.WakeAt.Local().Format(time.RFC3339)
	}
	_, err := fmt.Fprintln(cmd.OutOrStdout(), line)
	return err
}

// pinSessionResponse mirrors controllers.SessionResponse.
type pinSessionResponse struct {
	Session sessionDTO `json:"session"`
}

func newSessionPinCommand(ctx *commandContext) *cobra.Command {
	return newSessionPinToggleCommand(ctx, true)
}

func newSessionUnpinCommand(ctx *commandContext) *cobra.Command {
	return newSessionPinToggleCommand(ctx, false)
}

func newSessionPinToggleCommand(ctx *commandContext, pin bool) *cobra.Command {
	var opts sessionOptions
	cmd := &cobra.Command{
		Use:   "pin <id>",
		Short: "Pin a session: keep it at the top and never park it automatically",
		Long: "Pin a session to the top of the list. A pinned worker is never parked automatically, " +
			"however long it stays idle; `ao session park` still parks it by hand.",
		Args: oneSessionIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := normalizeSessionID(args[0])
			if err != nil {
				return err
			}
			return ctx.pinSession(cmd.Context(), cmd, id, pin, opts)
		},
	}
	if !pin {
		cmd.Use = "unpin <id>"
		cmd.Short = "Unpin a session so an idle worker can be parked automatically again"
		cmd.Long = ""
	}
	addSessionProjectFlag(cmd.Flags(), &opts.project, "Project id to scope the lookup")
	markJSON(cmd).Flags().BoolVar(&opts.json, "json", false, "Output as JSON")
	return cmd
}

func (c *commandContext) pinSession(ctx context.Context, cmd *cobra.Command, id string, pin bool, opts sessionOptions) error {
	if opts.project != "" {
		if _, err := c.fetchScopedSession(ctx, id, opts.project); err != nil {
			return err
		}
	}
	path := "sessions/" + url.PathEscape(id) + "/pin"
	var res pinSessionResponse
	var err error
	if pin {
		err = c.postJSON(ctx, path, struct{}{}, &res)
	} else {
		err = c.deleteJSON(ctx, path, &res)
	}
	if err != nil {
		return err
	}
	if opts.json {
		return writeJSON(cmd.OutOrStdout(), res)
	}
	verb := "unpinned"
	if pin {
		verb = "pinned"
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s session %s\n", verb, res.Session.ID)
	return err
}
