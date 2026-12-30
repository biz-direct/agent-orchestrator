package cli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

func newProjectRoutingLogCommand(ctx *commandContext) *cobra.Command {
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "routing-log <project>",
		Short: "Show recent Smart Routing decisions on this computer",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			if id == "" {
				return usageError{fmt.Errorf("project is required")}
			}
			if limit < 1 || limit > 1000 {
				return usageError{fmt.Errorf("--limit must be between 1 and 1000")}
			}
			query := url.Values{"limit": {strconv.Itoa(limit)}}
			if asJSON {
				query.Set("includePrompt", "true")
			}
			var result struct {
				Records []json.RawMessage `json:"records"`
			}
			path := "projects/" + url.PathEscape(id) + "/routing-log?" + query.Encode()
			if err := ctx.getJSON(cmd.Context(), path, &result); err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), result.Records)
			}
			if len(result.Records) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "No routing decisions recorded.")
				return err
			}
			out := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			if _, err := fmt.Fprintln(out, "TIME\tTASK\tMODE\tCATEGORY\tCHOICE\tSOURCE\tSESSION"); err != nil {
				return err
			}
			for _, raw := range result.Records {
				type choice struct{ Harness, Model, Effort string }
				var row struct {
					At                                          time.Time
					TaskName, Mode, Category, Source, SessionID string
					Reason                                      string
					WorkerHost, OrchestratorSessionID           string
					Chosen, Launch                              *choice
				}
				if err := json.Unmarshal(raw, &row); err != nil {
					return err
				}
				selected := row.Chosen
				if selected == nil {
					selected = row.Launch
				}
				label := "—"
				if selected != nil {
					label = strings.TrimSpace(strings.Join([]string{selected.Harness, selected.Model, selected.Effort}, " "))
				}
				mode := row.Mode
				if row.Reason == "server_placement" {
					mode += " (skipped: server placement)"
				}
				source := row.Source
				if row.OrchestratorSessionID != "" {
					source += " (" + row.OrchestratorSessionID + ")"
				}
				if row.WorkerHost != "" {
					source += " @ " + row.WorkerHost
				}
				if _, err := fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					row.At.Local().Format(time.RFC3339), strings.Join(strings.Fields(row.TaskName), " "), mode, row.Category, label, source, row.SessionID); err != nil {
					return err
				}
			}
			return out.Flush()
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 100, "Maximum decisions to show (1–1000)")
	markJSON(cmd).Flags().BoolVar(&asJSON, "json", false, "Emit full decisions as JSON, including task prompts")
	return cmd
}
