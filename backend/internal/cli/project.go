package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

type projectAddOptions struct {
	path              string
	id                string
	name              string
	workerAgent       string
	orchestratorAgent string
	defaultBranch     string
	asWorkspace       bool
}

type projectListOptions struct {
	json bool
}

type projectGetOptions struct {
	json bool
}

type projectRemoveOptions struct {
	json bool
	yes  bool
}

// addProjectRequest mirrors the daemon's project AddInput body for
// POST /api/v1/projects. projectId and name are optional (pointers omit them).
type addProjectRequest struct {
	Path        string         `json:"path"`
	ProjectID   *string        `json:"projectId,omitempty"`
	Name        *string        `json:"name,omitempty"`
	Config      *projectConfig `json:"config,omitempty"`
	AsWorkspace bool           `json:"asWorkspace,omitempty"`
}

type projectSummary struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	SessionPrefix string `json:"sessionPrefix"`
	ResolveError  string `json:"resolveError,omitempty"`
}

type projectDetails struct {
	ID             string                 `json:"id"`
	Name           string                 `json:"name"`
	Kind           string                 `json:"kind"`
	Path           string                 `json:"path"`
	Repo           string                 `json:"repo"`
	DefaultBranch  string                 `json:"defaultBranch"`
	Agent          string                 `json:"agent,omitempty"`
	Config         *projectConfig         `json:"config,omitempty"`
	ConfigRevision string                 `json:"configRevision,omitempty"`
	WorkspaceRepos []workspaceRepoDetails `json:"workspaceRepos,omitempty"`
	ResolveError   string                 `json:"resolveError,omitempty"`
}

type workspaceRepoDetails struct {
	Name         string `json:"name"`
	RelativePath string `json:"relativePath"`
	Repo         string `json:"repo"`
}

// agentConfig mirrors the daemon's typed domain.AgentConfig for the CLI client.
type agentConfig struct {
	Model              string `json:"model,omitempty"`
	Effort             string `json:"effort,omitempty"`
	Mode               string `json:"mode,omitempty"`
	Permissions        string `json:"permissions,omitempty"`
	TerminateOnPRMerge *bool  `json:"terminateOnPrMerge,omitempty"`
}

// roleOverride mirrors domain.RoleOverride.
type roleOverride struct {
	Agent       string      `json:"agent,omitempty"`
	AgentConfig agentConfig `json:"agentConfig,omitempty"`
}

// trackerIntakeConfig mirrors domain.TrackerIntakeConfig.
type trackerIntakeConfig struct {
	MoveHostID    string `json:"moveHostId,omitempty"`
	MoveProjectID string `json:"moveProjectId,omitempty"`
	Enabled       bool   `json:"enabled,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Repo          string `json:"repo,omitempty"`
	Assignee      string `json:"assignee,omitempty"`
	Label         string `json:"label,omitempty"`
}

// reviewerConfig mirrors domain.ReviewerConfig.
type reviewerConfig struct {
	Harness     string       `json:"harness"`
	AgentConfig *agentConfig `json:"agentConfig,omitempty"`
}

type containerReapConfig struct {
	Disabled bool `json:"disabled,omitempty"`
}

type autoParkConfig struct {
	Disabled    bool `json:"disabled,omitempty"`
	IdleMinutes int  `json:"idleMinutes,omitempty"`
}

type attributionConfig struct {
	DisableCommitTrailer bool `json:"disableCommitTrailer,omitempty"`
	DisablePRFooter      bool `json:"disablePRFooter,omitempty"`
}

// projectConfig mirrors the daemon's typed domain.ProjectConfig for the CLI
// client. The CLI sets common fields via flags and the whole object via
// --config-json. Every domain key must be modeled here, or set-config drops it
// (TestProjectConfigMirrorsDomainJSONKeys guards this).
type projectConfig struct {
	ContainerReap         *containerReapConfig `json:"containerReap,omitempty"`
	AutoPark              *autoParkConfig      `json:"autoPark,omitempty"`
	CanonicalRepoURL      string               `json:"canonicalRepoURL,omitempty"`
	DefaultBranch         string               `json:"defaultBranch,omitempty"`
	SessionPrefix         string               `json:"sessionPrefix,omitempty"`
	Env                   map[string]string    `json:"env,omitempty"`
	Symlinks              []string             `json:"symlinks,omitempty"`
	PostCreate            []string             `json:"postCreate,omitempty"`
	PreRemove             []string             `json:"preRemove,omitempty"`
	AgentRules            string               `json:"agentRules,omitempty"`
	AgentRulesFile        string               `json:"agentRulesFile,omitempty"`
	OrchestratorRules     string               `json:"orchestratorRules,omitempty"`
	OrchestratorRulesFile string               `json:"orchestratorRulesFile,omitempty"`
	ReviewerRules         string               `json:"reviewerRules,omitempty"`
	ReviewerRulesFile     string               `json:"reviewerRulesFile,omitempty"`
	AgentConfig           agentConfig          `json:"agentConfig,omitempty"`
	Worker                roleOverride         `json:"worker,omitempty"`
	Orchestrator          roleOverride         `json:"orchestrator,omitempty"`
	SmartRouting          *struct {
		Mode string `json:"mode"`
	} `json:"smartRouting,omitempty"`
	TrackerIntake      trackerIntakeConfig `json:"trackerIntake,omitempty"`
	AutoReview         bool                `json:"autoReview,omitempty"`
	TerminateOnPRMerge *bool               `json:"terminateOnPrMerge,omitempty"`
	// The auto-fix defaults for new sessions round-trip so a CLI edit keeps them.
	AutoInjectCI     *bool `json:"autoInjectCI,omitempty"`
	AutoInjectReview *bool `json:"autoInjectReview,omitempty"`
	// WorkersRequestReview must round-trip through set-config so a CLI edit
	// of another field never silently turns it off.
	WorkersRequestReview bool `json:"workersRequestReview,omitempty"`
	// BrowserTemporary must round-trip through set-config like the other toggles.
	BrowserTemporary bool             `json:"browserTemporary,omitempty"`
	Reviewers        []reviewerConfig `json:"reviewers,omitempty"`
	ReviewerRouting  []struct {
		Harness string `json:"harness"`
		Model   string `json:"model"`
		Effort  string `json:"effort,omitempty"`
	} `json:"reviewerRouting,omitempty"`
	// Attribution must round-trip too, so a CLI edit keeps a project's opt-out.
	Attribution                 *attributionConfig `json:"attribution,omitempty"`
	SkipGlobalOrchestratorRules bool               `json:"skipGlobalOrchestratorRules,omitempty"`
	SkipGlobalWorkerRules       bool               `json:"skipGlobalWorkerRules,omitempty"`
	// DefaultPipeline round-trips the daemon's default-pipeline reference so
	// project get/set-config JSON does not drop it. Use `ao pipeline default`
	// to change it.
	DefaultPipeline *pipelineSelectionDTO `json:"defaultPipeline,omitempty"`
	// TrustPipelineCommands round-trips the user authorization for repository
	// pipeline commands. Use `ao pipeline trust` to change it.
	TrustPipelineCommands bool `json:"trustPipelineCommands,omitempty"`
	// DefaultCrew round-trips the daemon's default-crew reference so project
	// get/set-config JSON does not drop it. Use `ao crew default` to change it.
	DefaultCrew *crewSelectionDTO `json:"defaultCrew,omitempty"`
	// Identity round-trips for completeness; the daemon keeps the stored
	// orchestrator identity on a config write either way.
	Identity      *orchestratorIdentity `json:"identity,omitempty"`
	DoneReports   string                `json:"doneReports,omitempty"`
	SilentWorkers string                `json:"silentWorkers,omitempty"`
	Paused        bool                  `json:"paused,omitempty"`
	Routines      []routineConfig       `json:"routines,omitempty"`
	Digest        *digestConfig         `json:"digest,omitempty"`
	Retention     *retentionConfig      `json:"retention,omitempty"`
}

// digestConfig mirrors domain.DigestConfig.
type digestConfig struct {
	Enabled bool `json:"enabled,omitempty"`
}

// retentionConfig mirrors domain.RetentionConfig.
type retentionConfig struct {
	ReportsDays int `json:"reportsDays,omitempty"`
}

// routineConfig mirrors domain.OrchestratorRoutine.
type routineConfig struct {
	ObjectiveManaged bool       `json:"objectiveManaged,omitempty"`
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Schedule         string     `json:"schedule"`
	Instruction      string     `json:"instruction"`
	OnlyIfChanged    *bool      `json:"onlyIfChanged,omitempty"`
	RunAs            string     `json:"runAs,omitempty"`
	CatchUp          string     `json:"catchUp,omitempty"` // deprecated and ignored; kept so older configs round-trip
	DeliversDigest   bool       `json:"deliversDigest,omitempty"`
	CreatedAt        *time.Time `json:"createdAt,omitempty"`
	Paused           bool       `json:"paused,omitempty"`
	ResumedAt        *time.Time `json:"resumedAt,omitempty"`
}

// orchestratorIdentity mirrors domain.OrchestratorIdentity.
type orchestratorIdentity struct {
	Name              string `json:"name,omitempty"`
	Color             string `json:"color,omitempty"`
	Objective         string `json:"objective,omitempty"`
	ObjectiveTemplate string `json:"objectiveTemplate,omitempty"`
	ObjectiveRules    string `json:"objectiveRules,omitempty"`
	PRWatch           bool   `json:"prWatch,omitempty"`
	PRWatchLimit      int    `json:"prWatchLimit,omitempty"`
	SetUp             bool   `json:"setUp,omitempty"`
	V2Marked          bool   `json:"v2Marked,omitempty"`
}

// setConfigRequest mirrors the daemon's SetConfigInput body for
// PUT /api/v1/projects/{id}/config.
type setConfigRequest struct {
	Config       projectConfig `json:"config"`
	BaseRevision string        `json:"baseRevision,omitempty"`
}

type projectSetConfigOptions struct {
	canonicalRepoURL            string
	defaultBranch               string
	sessionPrefix               string
	model                       string
	permission                  string
	workerAgent                 string
	orchestratorAgent           string
	agentRules                  string
	agentRulesFile              string
	orchestratorRules           string
	orchestratorRulesFile       string
	reviewerRules               string
	reviewerRulesFile           string
	env                         []string
	symlink                     []string
	postCreate                  []string
	preRemove                   []string
	trackerIntake               bool
	trackerRepo                 string
	trackerAssignee             string
	trackerLabel                string
	reviewers                   []string
	doneReports                 string
	silentWorkers               string
	paused                      string
	digest                      string
	configJSON                  string
	clear                       bool
	json                        bool
	skipGlobalOrchestratorRules bool
	skipGlobalWorkerRules       bool
}

type projectListResult struct {
	Projects []projectSummary `json:"projects"`
}

type projectGetResult struct {
	Status  string         `json:"status"`
	Project projectDetails `json:"project"`
}

type projectResult struct {
	Project projectDetails `json:"project"`
}

type projectRemoveResult struct {
	OK                bool   `json:"ok,omitempty"`
	ID                string `json:"id,omitempty"`
	ProjectID         string `json:"projectId,omitempty"`
	RemovedStorageDir *bool  `json:"removedStorageDir,omitempty"`
}

func newProjectCommand(ctx *commandContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: "Manage projects",
	}
	cmd.AddCommand(newProjectListCommand(ctx))
	cmd.AddCommand(newProjectGetCommand(ctx))
	cmd.AddCommand(newProjectRoutePreviewCommand(ctx))
	cmd.AddCommand(newProjectRoutingLogCommand(ctx))
	cmd.AddCommand(newProjectRoutingCommand(ctx))
	cmd.AddCommand(newProjectRoutingEditCommand(ctx))
	cmd.AddCommand(newProjectAddCommand(ctx))
	cmd.AddCommand(newProjectSetConfigCommand(ctx))
	cmd.AddCommand(newProjectRemoveCommand(ctx))
	cmd.AddCommand(newProjectRepoCommand(ctx))
	cmd.AddCommand(newProjectMoveCommand(ctx))
	return cmd
}

type routingChoice struct {
	Harness      string `json:"harness"`
	Model        string `json:"model"`
	Effort       string `json:"effort,omitempty"`
	HigherEffort string `json:"higherEffort,omitempty"`
}

type projectRoutingState struct {
	Path       string `json:"path"`
	Exists     bool   `json:"exists"`
	Revision   string `json:"revision"`
	Categories []struct {
		ID          string          `json:"id"`
		Description string          `json:"description"`
		BuiltIn     bool            `json:"builtIn"`
		Selection   string          `json:"selection,omitempty"`
		Choices     []routingChoice `json:"choices"`
	} `json:"categories"`
}

type projectRoutingEditRequest struct {
	Action           string           `json:"action"`
	Category         string           `json:"category"`
	Description      *string          `json:"description,omitempty"`
	Selection        *string          `json:"selection,omitempty"`
	Choices          *[]routingChoice `json:"choices,omitempty"`
	ExpectedRevision string           `json:"expectedRevision"`
	DryRun           bool             `json:"dryRun,omitempty"`
}

type projectRoutingEditResult struct {
	Path             string   `json:"path"`
	Applied          bool     `json:"applied"`
	PreviousRevision string   `json:"previousRevision"`
	Revision         string   `json:"revision"`
	Changes          []string `json:"changes"`
	Diff             string   `json:"diff"`
	Warning          string   `json:"warning,omitempty"`
}

func routingPath(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", usageError{errors.New("project id is required")}
	}
	return "projects/" + url.PathEscape(id) + "/routing", nil
}

func describeRoutingChoice(c routingChoice) string {
	out := c.Harness + " / " + c.Model
	if c.Effort != "" {
		out += " (effort " + c.Effort
		if c.HigherEffort != "" {
			out += ", higher " + c.HigherEffort
		}
		out += ")"
	}
	return out
}

func newProjectRoutingCommand(ctx *commandContext) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "routing <id>",
		Short: "Show a project's Smart Routing categories and the revision an edit needs",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := routingPath(args[0])
			if err != nil {
				return err
			}
			var state projectRoutingState
			if err := ctx.getJSON(cmd.Context(), path, &state); err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), state)
			}
			var b strings.Builder
			if state.Exists {
				fmt.Fprintf(&b, "Policy: %s (revision %s)\n", state.Path, state.Revision)
			} else {
				fmt.Fprintf(&b, "Policy: %s not created; built-ins only (revision %s)\n", state.Path, state.Revision)
			}
			for _, c := range state.Categories {
				label := c.ID
				if c.BuiltIn {
					label += " (built-in)"
				}
				fmt.Fprintf(&b, "\n%s: %s\n", label, c.Description)
				if c.Selection != "" && len(c.Choices) > 0 {
					fmt.Fprintf(&b, "  %s selection\n", c.Selection)
				}
				if len(c.Choices) == 0 {
					b.WriteString("  no choices; uses the project's worker defaults\n")
				}
				for i, choice := range c.Choices {
					fmt.Fprintf(&b, "  %d. %s\n", i+1, describeRoutingChoice(choice))
				}
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), b.String())
			return err
		},
	}
	markJSON(cmd).Flags().BoolVar(&asJSON, "json", false, "Output the policy as JSON")
	return cmd
}

func parseRoutingChoice(value string) (routingChoice, error) {
	var choice routingChoice
	for _, part := range strings.Split(value, ",") {
		key, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		val = strings.TrimSpace(val)
		if !ok || val == "" {
			return routingChoice{}, usageError{fmt.Errorf("--choice %q: use harness=<id>,model=<id>[,effort=<id>][,higherEffort=<id>]", value)}
		}
		switch strings.TrimSpace(key) {
		case "harness":
			choice.Harness = val
		case "model":
			choice.Model = val
		case "effort":
			choice.Effort = val
		case "higherEffort", "higher-effort":
			choice.HigherEffort = val
		default:
			return routingChoice{}, usageError{fmt.Errorf("--choice %q: unknown key %q", value, key)}
		}
	}
	if choice.Harness == "" || choice.Model == "" {
		return routingChoice{}, usageError{fmt.Errorf("--choice %q: harness and model are required", value)}
	}
	return choice, nil
}

func newProjectRoutingEditCommand(ctx *commandContext) *cobra.Command {
	var (
		description, revision, selection string
		choiceFlags                      []string
		clearChoices, dryRun             bool
		asJSON                           bool
	)
	cmd := &cobra.Command{
		Use:   "routing-edit <id> <add|update|remove> <category>",
		Short: "Add, update, or remove one Smart Routing category in the project's .ao/routing.yaml",
		Long: "Changes one category in the registered project's .ao/routing.yaml at the user's direction. " +
			"Read the revision with `ao project routing <id>` first; a file changed since then is refused. " +
			"The whole result is validated before it is written, and nothing is committed or pushed.",
		Args: usageArgs(cobra.ExactArgs(3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := routingPath(args[0])
			if err != nil {
				return err
			}
			req := projectRoutingEditRequest{Action: args[1], Category: strings.TrimSpace(args[2]), ExpectedRevision: strings.TrimSpace(revision), DryRun: dryRun}
			switch req.Action {
			case "add", "update", "remove":
			default:
				return usageError{errors.New("action must be add, update, or remove")}
			}
			if req.ExpectedRevision == "" {
				return usageError{errors.New("--revision is required; read it with `ao project routing <id>`")}
			}
			if cmd.Flags().Changed("description") {
				req.Description = &description
			}
			if cmd.Flags().Changed("selection") {
				if selection != "balanced" && selection != "ordered" {
					return usageError{errors.New("--selection must be balanced or ordered")}
				}
				req.Selection = &selection
			}
			if clearChoices && len(choiceFlags) > 0 {
				return usageError{errors.New("use --choice or --clear-choices, not both")}
			}
			if clearChoices || len(choiceFlags) > 0 {
				choices := make([]routingChoice, 0, len(choiceFlags))
				for _, value := range choiceFlags {
					choice, err := parseRoutingChoice(value)
					if err != nil {
						return err
					}
					choices = append(choices, choice)
				}
				req.Choices = &choices
			}
			var result projectRoutingEditResult
			if err := ctx.patchJSON(cmd.Context(), path, req, &result); err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), result)
			}
			var b strings.Builder
			switch {
			case len(result.Changes) == 0:
				fmt.Fprintf(&b, "No change; %s left as it was.\n", result.Path)
			case !result.Applied:
				fmt.Fprintf(&b, "Dry run; %s not written.\n", result.Path)
			default:
				fmt.Fprintf(&b, "Updated %s (revision %s). Review and commit it yourself; nothing was committed or pushed.\n", result.Path, result.Revision)
			}
			if result.Warning != "" {
				fmt.Fprintf(&b, "Warning: %s\n", result.Warning)
			}
			for _, change := range result.Changes {
				fmt.Fprintf(&b, "- %s\n", change)
			}
			if result.Diff != "" {
				b.WriteString("\n" + result.Diff)
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), b.String())
			return err
		},
	}
	cmd.Flags().StringVar(&revision, "revision", "", "Policy revision from `ao project routing <id>` (required)")
	cmd.Flags().StringVar(&description, "description", "", "Guidance for when to use the category; empty restores a built-in default")
	cmd.Flags().StringVar(&selection, "selection", "", "How to select approved choices: balanced (default) or ordered")
	cmd.Flags().StringArrayVar(&choiceFlags, "choice", nil, "Approved choice harness=<id>,model=<id>[,effort=<id>][,higherEffort=<id>] (repeatable, in order; replaces all choices)")
	cmd.Flags().BoolVar(&clearChoices, "clear-choices", false, "Remove a built-in category's choices so it uses the defaults")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate and show the change without writing it")
	markJSON(cmd).Flags().BoolVar(&asJSON, "json", false, "Output the result as JSON")
	return cmd
}

type routingPreviewCandidate struct {
	Harness     string `json:"harness"`
	Model       string `json:"model"`
	AccountID   string `json:"accountId,omitempty"`
	AccountName string `json:"accountName,omitempty"`
}

func (c routingPreviewCandidate) label() string {
	label := c.Harness + " / " + c.Model
	if account := cmp.Or(c.AccountName, c.AccountID); account != "" {
		label += " / " + account
	}
	return label
}

type projectRoutePreviewResult struct {
	Category       string                   `json:"category,omitempty"`
	CategoryReason string                   `json:"categoryReason,omitempty"`
	Candidate      *routingPreviewCandidate `json:"candidate,omitempty"`
	Candidates     []struct {
		routingPreviewCandidate
		Window           string     `json:"window,omitempty"`
		ResetsAt         *time.Time `json:"resetsAt,omitempty"`
		RemainingPercent *float64   `json:"remainingPercent,omitempty"`
		LiveWorkers      int        `json:"liveWorkers"`
		Weight           float64    `json:"weight"`
		Reserve          bool       `json:"reserve,omitempty"`
		PlanSize         float64    `json:"planSize,omitempty"`
	} `json:"candidates,omitempty"`
	EffectiveEffort string     `json:"effectiveEffort,omitempty"`
	Applied         bool       `json:"applied,omitempty"`
	Pins            []string   `json:"pins,omitempty"`
	Reason          string     `json:"reason"`
	Detail          string     `json:"detail"`
	EarliestResetAt *time.Time `json:"earliestResetAt,omitempty"`
}

func newProjectRoutePreviewCommand(ctx *commandContext) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "route-preview <id>",
		Short: "Preview Smart Routing for a project without launching a worker",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			if id == "" {
				return usageError{errors.New("project id is required")}
			}
			query := url.Values{}
			for _, flag := range []struct{ name, query string }{
				{"category", "category"}, {"suggested-category", "suggestedCategory"}, {"effort-hint", "effortHint"},
				{"harness", "harness"}, {"model", "model"}, {"effort", "effort"}, {"account", "accountId"}, {"server", "server"},
			} {
				value, _ := cmd.Flags().GetString(flag.name)
				if value != "" {
					query.Set(flag.query, value)
				}
			}
			switch query.Get("effortHint") {
			case "", "normal", "higher":
			default:
				return usageError{errors.New("--effort-hint must be normal or higher")}
			}
			path := "projects/" + url.PathEscape(id) + "/routing/preview"
			if len(query) > 0 {
				path += "?" + query.Encode()
			}
			var result projectRoutePreviewResult
			if err := ctx.getJSON(cmd.Context(), path, &result); err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), result)
			}
			out := cmd.OutOrStdout()
			if result.Category != "" {
				if _, err := fmt.Fprintf(out, "Category: %s (%s)\n", result.Category, result.CategoryReason); err != nil {
					return err
				}
			}
			if result.Candidate != nil {
				effort := result.EffectiveEffort
				if effort == "" {
					effort = "model default"
				}
				if _, err := fmt.Fprintf(out, "Candidate: %s (effort: %s)\n", result.Candidate.label(), effort); err != nil {
					return err
				}
			}
			for _, candidate := range result.Candidates {
				usage := "usage unknown"
				if candidate.RemainingPercent != nil {
					usage = fmt.Sprintf("%.1f%% left in %s", *candidate.RemainingPercent, candidate.Window)
				}
				if candidate.ResetsAt != nil {
					usage += ", resets " + candidate.ResetsAt.Local().Format("Mon 15:04")
				}
				if candidate.PlanSize != 0 {
					usage += fmt.Sprintf(", plan counted as %gx (estimate)", candidate.PlanSize)
				}
				if candidate.Reserve {
					usage += ", held back: nearly empty"
				}
				if _, err := fmt.Fprintf(out, "  %s: %s, %d live workers, weight %.3f\n", candidate.label(), usage, candidate.LiveWorkers, candidate.Weight); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintln(out, result.Detail); err != nil {
				return err
			}
			if result.EarliestResetAt != nil {
				_, err := fmt.Fprintf(out, "The first used-up account has room again at %s.\n", result.EarliestResetAt.Local().Format("Mon Jan 2 15:04"))
				return err
			}
			return nil
		},
	}
	cmd.Flags().String("category", "", "Explicit category ID")
	cmd.Flags().String("suggested-category", "", "Suggested category ID")
	cmd.Flags().String("effort-hint", "", "Effort recommendation: normal or higher")
	cmd.Flags().String("harness", "", "Manual harness pin (bypasses routing)")
	cmd.Flags().String("model", "", "Manual model pin (bypasses routing)")
	cmd.Flags().String("effort", "", "Manual effort pin (bypasses routing)")
	cmd.Flags().String("account", "", "Manual account ID pin (bypasses routing)")
	cmd.Flags().String("server", "", "Preview the route on this paired server, with its accounts, usage and models")
	markJSON(cmd).Flags().BoolVar(&asJSON, "json", false, "Output the route preview as JSON")
	return cmd
}

func newProjectListCommand(ctx *commandContext) *cobra.Command {
	var opts projectListOptions
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List registered projects",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var res projectListResult
			if err := ctx.getJSON(cmd.Context(), "projects", &res); err != nil {
				return err
			}
			sort.Slice(res.Projects, func(i, j int) bool {
				return res.Projects[i].ID < res.Projects[j].ID
			})
			if opts.json {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			return writeProjectList(cmd, res.Projects)
		},
	}
	ctx.bindJSON(cmd, &opts.json)
	return cmd
}

func newProjectGetCommand(ctx *commandContext) *cobra.Command {
	return newConfigGetCommand(ctx, "project", "Fetch one registered project")
}

// newConfigGetCommand builds `get <id>` for `ao project` and its Orchestrator
// V2 alias `ao orchestrator`; noun only changes the wording.
func newConfigGetCommand(ctx *commandContext, noun, short string) *cobra.Command {
	var opts projectGetOptions
	cmd := &cobra.Command{
		Use:   "get <id>",
		Short: short,
		Args:  configIDArg(noun),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			var res projectGetResult
			if err := ctx.getJSON(cmd.Context(), "projects/"+url.PathEscape(id), &res); err != nil {
				return err
			}
			if opts.json {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			return writeProjectDetails(cmd, res)
		},
	}
	ctx.bindJSON(cmd, &opts.json)
	return cmd
}

func newProjectAddCommand(ctx *commandContext) *cobra.Command {
	var opts projectAddOptions
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Register a local git repo as a project",
		Long: "Register a local git repo as a project so sessions can be spawned in it.\n\n" +
			"The path must be an existing git repository on disk. With --as-workspace, " +
			"the path may be a parent folder containing direct child git repositories; " +
			"Orchestrator initializes/adopts the parent as the root repo and gitignores children.\n\n" +
			"A repository with no remote needs --default-branch: Orchestrator does not " +
			"take a default from the checked-out branch.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.path == "" {
				return usageError{fmt.Errorf("--path is required")}
			}
			path := opts.path
			if ctx.host == "" && !strings.HasPrefix(path, "~") {
				abs, err := filepath.Abs(path)
				if err != nil {
					return usageError{fmt.Errorf("--path: %w", err)}
				}
				path = abs
			}
			req := addProjectRequest{Path: path, AsWorkspace: opts.asWorkspace}
			if opts.id != "" {
				req.ProjectID = &opts.id
			}
			if opts.name != "" {
				req.Name = &opts.name
			}
			if opts.workerAgent != "" || opts.orchestratorAgent != "" || opts.defaultBranch != "" {
				req.Config = &projectConfig{
					DefaultBranch: opts.defaultBranch,
					Worker:        roleOverride{Agent: opts.workerAgent},
					Orchestrator:  roleOverride{Agent: opts.orchestratorAgent},
				}
			}
			var res projectResult
			if err := ctx.postJSON(cmd.Context(), "projects", req, &res); err != nil {
				return err
			}
			if err := ctx.printResult(cmd.OutOrStdout(), res, fmt.Sprintf("registered project %s at %s", res.Project.ID, res.Project.Path)); err != nil {
				return err
			}
			// "auto" in the reply means local Git metadata names no default
			// branch. With an origin remote the daemon still resolves one from
			// the live remote at spawn; without one, nothing can.
			if res.Project.DefaultBranch == "auto" && res.Project.Repo == "" {
				_, err := fmt.Fprintf(cmd.ErrOrStderr(), "warning: this repository has no origin remote and no default branch could be resolved, so sessions may fail to start; set one with `ao project set-config %s --default-branch <branch>`\n", res.Project.ID)
				return err
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&opts.path, "path", "", "Path to the local git repo, relative to the current directory (required; with --host, a path on that machine)")
	f.StringVar(&opts.id, "id", "", "Project id (default: derived by the daemon from the path)")
	f.StringVar(&opts.name, "name", "", "Display name")
	f.StringVar(&opts.workerAgent, "worker-agent", "", "Default worker session agent (default: the most preferred installed agent)")
	f.StringVar(&opts.orchestratorAgent, "orchestrator-agent", "", "Default orchestrator session agent (default: the most preferred installed agent)")
	f.StringVar(&opts.defaultBranch, "default-branch", "", "Base branch for new worktrees; needed when the repository has no remote")
	f.BoolVar(&opts.asWorkspace, "as-workspace", false, "Register a parent folder as a workspace project (root-as-repo plus direct child repos)")
	return markJSON(cmd)
}

func newProjectSetConfigCommand(ctx *commandContext) *cobra.Command {
	return newConfigSetCommand(ctx, "project", "Set the per-project config",
		"Update a project's per-project config (branch, session prefix, env, "+
			"symlinks, post-create, pre-remove, rules, agent model/permissions, role overrides, tracker intake, reviewers). The config "+
			"is resolved when a session spawns.\n\n"+setConfigFlagsHelp("project"))
}

func setConfigFlagsHelp(noun string) string {
	return "Field flags change only the fields they name and keep the rest of the saved config; " +
		"a repeatable flag replaces that whole list or map. Field flags refuse a degraded " +
		noun + ", whose config cannot be read; use --config-json to replace its config. " +
		"--config-json replaces the whole config with the given object, and --clear removes all config."
}

// configIDArg requires exactly one non-blank id argument.
func configIDArg(noun string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(1)(cmd, args); err != nil {
			return usageError{err}
		}
		if strings.TrimSpace(args[0]) == "" {
			return usageError{errors.New("usage: " + noun + " id is required")}
		}
		return nil
	}
}

// newConfigSetCommand builds `set-config <id>` for `ao project` and its
// Orchestrator V2 alias `ao orchestrator`: same flags, same daemon route.
func newConfigSetCommand(ctx *commandContext, noun, short, long string) *cobra.Command {
	var opts projectSetConfigOptions
	cmd := &cobra.Command{
		Use:   "set-config <id>",
		Short: short,
		Long:  long,
		Args:  configIDArg(noun),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			current := func() (projectConfig, error) {
				return ctx.currentProjectConfig(cmd.Context(), id)
			}
			config, err := buildProjectConfig(opts, cmd.Flags().Changed, current)
			if err != nil {
				return err
			}
			req := setConfigRequest{Config: config}
			var res projectResult
			if err := ctx.putJSON(cmd.Context(), "projects/"+url.PathEscape(id)+"/config", req, &res); err != nil {
				return err
			}
			if opts.json {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "updated config for %s %s\n", noun, res.Project.ID)
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&opts.defaultBranch, "default-branch", "", "Base branch for new worktrees; auto infers each repository's Git default")
	f.StringVar(&opts.canonicalRepoURL, "canonical-repo-url", "", "Explicit upstream HTTPS repository URL for PR claims (same provider, host, and port as origin)")
	f.StringVar(&opts.sessionPrefix, "session-prefix", "", "Displayed session-id prefix")
	f.StringVar(&opts.model, "model", "", "Agent model override (e.g. claude-opus-4-5)")
	f.StringVar(&opts.permission, "permission", "", "Permission mode: default, accept-edits, auto, bypass-permissions")
	f.StringVar(&opts.workerAgent, "worker-agent", "", "Harness override for worker sessions")
	f.StringVar(&opts.orchestratorAgent, "orchestrator-agent", "", "Harness override for orchestrator sessions")
	f.StringVar(&opts.agentRules, "agent-rules", "", "Project-specific standing instructions for worker sessions")
	f.StringVar(&opts.agentRulesFile, "agent-rules-file", "", "Repo-relative file containing worker standing instructions")
	f.StringVar(&opts.orchestratorRules, "orchestrator-rules", "", "Project-specific standing instructions for orchestrator sessions")
	f.StringVar(&opts.orchestratorRulesFile, "orchestrator-rules-file", "", "Repo-relative file containing orchestrator standing instructions")
	f.BoolVar(&opts.skipGlobalWorkerRules, "skip-global-worker-rules", false, "Leave the daemon's global worker rules out of this project's worker prompts")
	f.BoolVar(&opts.skipGlobalOrchestratorRules, "skip-global-orchestrator-rules", false, "Leave the daemon's global orchestrator rules out of this project's orchestrator prompt")
	f.StringVar(&opts.reviewerRules, "reviewer-rules", "", "Project-specific standing instructions for native reviewers")
	f.StringVar(&opts.reviewerRulesFile, "reviewer-rules-file", "", "Repo-relative file containing reviewer standing instructions, read from the default branch")
	f.StringArrayVar(&opts.env, "env", nil, "Env var KEY=VALUE forwarded into sessions (repeatable)")
	f.StringArrayVar(&opts.symlink, "symlink", nil, "Repo-relative path to symlink into workspaces (repeatable)")
	f.StringArrayVar(&opts.postCreate, "post-create", nil, "Command to run after workspace creation (repeatable)")
	f.StringArrayVar(&opts.preRemove, "pre-remove", nil, "Command to run before workspace removal (repeatable)")
	f.BoolVar(&opts.trackerIntake, "tracker-intake", false, "Opt this project into issue intake (GitHub or GitLab; provider inferred from git origin). Inert unless the daemon also has AO_TRACKER_INTAKE=on")
	f.StringVar(&opts.trackerRepo, "tracker-repo", "", "Provider-native repo for issue intake (owner/repo or group/subgroup/repo; default: derive from git origin)")
	f.StringVar(&opts.trackerAssignee, "tracker-assignee", "", "Issue assignee required for intake eligibility")
	f.StringVar(&opts.trackerLabel, "tracker-label", "", "Issue label also required for intake eligibility (default: any label)")
	f.StringArrayVar(&opts.reviewers, "reviewer", nil, "Reviewer harness that reviews worker PRs (e.g. claude-code); only the first one given runs")
	f.StringVar(&opts.silentWorkers, "silent-workers", "", "Orchestrator V2: when a worker stops mid-task without reporting: log (default), wake or off")
	f.StringVar(&opts.doneReports, "done-reports", "", "Orchestrator V2: whether a worker's done report wakes the orchestrator: wake (default) or log")
	f.StringVar(&opts.paused, "paused", "", "Orchestrator V2: true holds every wake except your own messages until set to false")
	f.StringVar(&opts.digest, "digest", "", "Orchestrator V2: on shows the user a \"While you were away\" summary in the chat; off (default) keeps nothing for it")
	f.StringVar(&opts.configJSON, "config-json", "", "Full config as a JSON object (overrides field flags)")
	f.BoolVar(&opts.clear, "clear", false, "Clear all config")
	ctx.bindJSON(cmd, &opts.json)
	return cmd
}

// projectConfigFlags are the set-config flags that edit one config field.
var projectConfigFlags = []string{
	"canonical-repo-url", "default-branch", "session-prefix", "model", "permission",
	"worker-agent", "orchestrator-agent", "agent-rules", "agent-rules-file",
	"orchestrator-rules", "orchestrator-rules-file", "reviewer-rules", "reviewer-rules-file", "env", "symlink", "post-create",
	"pre-remove", "tracker-intake", "tracker-repo", "tracker-assignee", "tracker-label", "reviewer",
	"skip-global-orchestrator-rules", "skip-global-worker-rules",
	"done-reports", "silent-workers", "paused", "digest",
}

// buildProjectConfig turns the set-config flags into the typed config sent to
// the daemon. --clear empties the config; --config-json supplies the whole
// object; otherwise each changed field flag overwrites its field in the current
// config, so fields the CLI has no flag for (effort, ...) survive.
// The daemon validates the values.
func buildProjectConfig(opts projectSetConfigOptions, changed func(name string) bool, current func() (projectConfig, error)) (projectConfig, error) {
	if opts.clear {
		return projectConfig{}, nil
	}
	if opts.configJSON != "" {
		var cfg projectConfig
		if err := json.Unmarshal([]byte(opts.configJSON), &cfg); err != nil {
			return projectConfig{}, usageError{fmt.Errorf("--config-json is not a valid JSON object: %w", err)}
		}
		return cfg, nil
	}

	if !slices.ContainsFunc(projectConfigFlags, changed) {
		return projectConfig{}, usageError{errors.New("usage: provide at least one config flag, --config-json, or --clear")}
	}
	env, err := parseEnvPairs(opts.env)
	if err != nil {
		return projectConfig{}, err
	}
	cfg, err := current()
	if err != nil {
		return projectConfig{}, err
	}
	setIfChanged := func(name string, field *string, value string) {
		if changed(name) {
			*field = value
		}
	}
	setIfChanged("canonical-repo-url", &cfg.CanonicalRepoURL, opts.canonicalRepoURL)
	setIfChanged("default-branch", &cfg.DefaultBranch, opts.defaultBranch)
	setIfChanged("session-prefix", &cfg.SessionPrefix, opts.sessionPrefix)
	setIfChanged("model", &cfg.AgentConfig.Model, opts.model)
	setIfChanged("permission", &cfg.AgentConfig.Permissions, opts.permission)
	setIfChanged("worker-agent", &cfg.Worker.Agent, opts.workerAgent)
	setIfChanged("orchestrator-agent", &cfg.Orchestrator.Agent, opts.orchestratorAgent)
	setIfChanged("agent-rules", &cfg.AgentRules, opts.agentRules)
	setIfChanged("agent-rules-file", &cfg.AgentRulesFile, opts.agentRulesFile)
	setIfChanged("orchestrator-rules", &cfg.OrchestratorRules, opts.orchestratorRules)
	setIfChanged("orchestrator-rules-file", &cfg.OrchestratorRulesFile, opts.orchestratorRulesFile)
	setIfChanged("reviewer-rules", &cfg.ReviewerRules, opts.reviewerRules)
	setIfChanged("reviewer-rules-file", &cfg.ReviewerRulesFile, opts.reviewerRulesFile)
	setIfChanged("tracker-repo", &cfg.TrackerIntake.Repo, opts.trackerRepo)
	setIfChanged("tracker-assignee", &cfg.TrackerIntake.Assignee, opts.trackerAssignee)
	setIfChanged("tracker-label", &cfg.TrackerIntake.Label, opts.trackerLabel)
	setIfChanged("done-reports", &cfg.DoneReports, opts.doneReports)
	setIfChanged("silent-workers", &cfg.SilentWorkers, opts.silentWorkers)
	if changed("paused") {
		paused, err := strconv.ParseBool(strings.TrimSpace(opts.paused))
		if err != nil {
			return projectConfig{}, usageError{fmt.Errorf("--paused must be true or false, not %q", opts.paused)}
		}
		cfg.Paused = paused
	}
	if changed("digest") {
		var on bool
		switch strings.ToLower(strings.TrimSpace(opts.digest)) {
		case "on", "true":
			on = true
		case "off", "false":
		default:
			return projectConfig{}, usageError{fmt.Errorf("--digest must be on or off, not %q", opts.digest)}
		}
		if cfg.Digest == nil {
			cfg.Digest = &digestConfig{}
		}
		cfg.Digest.Enabled = on
	}
	if changed("tracker-intake") {
		cfg.TrackerIntake.Enabled = opts.trackerIntake
	}
	if changed("env") {
		cfg.Env = env
	}
	if changed("symlink") {
		cfg.Symlinks = opts.symlink
	}
	if changed("post-create") {
		cfg.PostCreate = opts.postCreate
	}
	if changed("pre-remove") {
		cfg.PreRemove = opts.preRemove
	}
	if changed("skip-global-orchestrator-rules") {
		cfg.SkipGlobalOrchestratorRules = opts.skipGlobalOrchestratorRules
	}
	if changed("skip-global-worker-rules") {
		cfg.SkipGlobalWorkerRules = opts.skipGlobalWorkerRules
	}
	if changed("reviewer") {
		cfg.Reviewers = reviewersForFlags(opts.reviewers)
	}
	return cfg, nil
}

// configEditAttempts bounds how often an edit is reapplied to a fresh read after another edit won.
const configEditAttempts = 5

// editProjectConfig reads a project's current config, applies edit, and saves
// the whole config back only if nothing changed it in between, retrying on a fresh read.
func (c *commandContext) editProjectConfig(ctx context.Context, id string, edit func(*projectConfig) error) (projectResult, error) {
	for attempt := 1; ; attempt++ {
		var res projectResult
		cfg, revision, err := c.currentProjectConfigAt(ctx, id)
		if err != nil {
			return res, err
		}
		if err := edit(&cfg); err != nil {
			return res, err
		}
		err = c.putJSON(ctx, "projects/"+url.PathEscape(id)+"/config", setConfigRequest{Config: cfg, BaseRevision: revision}, &res)
		var apiErr apiResponseError
		if attempt < configEditAttempts && errors.As(err, &apiErr) && apiErr.ErrorBody.Code == "PROJECT_CONFIG_CHANGED" {
			continue
		}
		return res, err
	}
}

// currentProjectConfig reads the project's saved config so set-config flags can
// edit it in place. A degraded project reports no config, and merging into
// nothing would wipe it, so it is refused.
func (c *commandContext) currentProjectConfig(ctx context.Context, id string) (projectConfig, error) {
	cfg, _, err := c.currentProjectConfigAt(ctx, id)
	return cfg, err
}

func (c *commandContext) currentProjectConfigAt(ctx context.Context, id string) (projectConfig, string, error) {
	var res projectGetResult
	if err := c.getJSON(ctx, "projects/"+url.PathEscape(id), &res); err != nil {
		return projectConfig{}, "", err
	}
	if res.Status == "degraded" {
		return projectConfig{}, "", fmt.Errorf("project %s is degraded (%s); its config cannot be read, so use --config-json to replace it", id, res.Project.ResolveError)
	}
	if res.Project.Config == nil {
		return projectConfig{}, res.Project.ConfigRevision, nil
	}
	return *res.Project.Config, res.Project.ConfigRevision, nil
}

// reviewersForFlags turns repeated --reviewer harness values into the config
// shape. The daemon validates the harness vocabulary.
func reviewersForFlags(harnesses []string) []reviewerConfig {
	if len(harnesses) == 0 {
		return nil
	}
	reviewers := make([]reviewerConfig, 0, len(harnesses))
	for _, harness := range harnesses {
		harness = strings.TrimSpace(harness)
		if harness == "" {
			continue
		}
		reviewers = append(reviewers, reviewerConfig{Harness: harness})
	}
	if len(reviewers) == 0 {
		return nil
	}
	return reviewers
}

// parseEnvPairs turns repeated KEY=VALUE flags into a map.
func parseEnvPairs(pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	env := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		key, value, ok := strings.Cut(pair, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, usageError{fmt.Errorf("invalid --env %q: expected KEY=VALUE", pair)}
		}
		env[key] = value
	}
	return env, nil
}

func newProjectRemoveCommand(ctx *commandContext) *cobra.Command {
	var opts projectRemoveOptions
	cmd := &cobra.Command{
		Use:     "rm <id>",
		Aliases: []string{"remove", "delete"},
		Short:   "Remove a registered project",
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.ExactArgs(1)(cmd, args); err != nil {
				return usageError{err}
			}
			if strings.TrimSpace(args[0]) == "" {
				return usageError{errors.New("usage: project id is required")}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			if opts.json && !opts.yes {
				return usageError{errors.New("usage: --json needs --yes")}
			}
			if !opts.yes {
				confirmed, err := confirmProjectRemoval(cmd, id)
				if err != nil {
					return err
				}
				if !confirmed {
					_, err := fmt.Fprintln(cmd.OutOrStdout(), "aborted")
					return err
				}
			}
			var res projectRemoveResult
			if err := ctx.deleteJSON(cmd.Context(), "projects/"+url.PathEscape(id), &res); err != nil {
				return err
			}
			if opts.json {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			removedID := res.ProjectID
			if removedID == "" {
				removedID = res.ID
			}
			if removedID == "" {
				removedID = id
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "removed project %s\n", removedID)
			return err
		},
	}
	cmd.Flags().BoolVarP(&opts.yes, "yes", "y", false, "Skip confirmation prompt")
	ctx.bindJSON(cmd, &opts.json)
	return cmd
}

func writeProjectList(cmd *cobra.Command, projects []projectSummary) error {
	out := cmd.OutOrStdout()
	if len(projects) == 0 {
		if _, err := fmt.Fprintln(out, "No projects registered."); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "Run `ao project add --path <path>` to register one.")
		return err
	}

	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "ID\tNAME\tKIND\tSESSION PREFIX\tSTATUS"); err != nil {
		return err
	}
	for _, p := range projects {
		status := "ok"
		if p.ResolveError != "" {
			status = "degraded: " + p.ResolveError
		}
		kind := p.Kind
		if kind == "" {
			kind = "single_repo"
		}
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.ID, p.Name, kind, p.SessionPrefix, status); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func writeProjectDetails(cmd *cobra.Command, res projectGetResult) error {
	out := cmd.OutOrStdout()
	p := res.Project
	if _, err := fmt.Fprintf(out, "Project %s (%s)\n", p.ID, res.Status); err != nil {
		return err
	}
	fields := []struct {
		label string
		value string
	}{
		{label: "name", value: p.Name},
		{label: "kind", value: p.Kind},
		{label: "path", value: p.Path},
		{label: "repo", value: p.Repo},
		{label: "default branch", value: p.DefaultBranch},
		{label: "agent", value: p.Agent},
		{label: "config", value: formatProjectConfig(p.Config)},
		{label: "resolve error", value: p.ResolveError},
	}
	for _, f := range fields {
		if f.value == "" {
			continue
		}
		if _, err := fmt.Fprintf(out, "  %s: %s\n", f.label, f.value); err != nil {
			return err
		}
	}
	if len(p.WorkspaceRepos) > 0 {
		if _, err := fmt.Fprintln(out, "  workspace repos:"); err != nil {
			return err
		}
		for _, repo := range p.WorkspaceRepos {
			desc := repo.RelativePath
			if repo.Repo != "" {
				desc += " (" + repo.Repo + ")"
			}
			if _, err := fmt.Fprintf(out, "    %s: %s\n", repo.Name, desc); err != nil {
				return err
			}
		}
	}
	return nil
}

// formatProjectConfig renders the per-project config as compact JSON for the
// `project get` text view. A nil config returns "" so the row is skipped.
func formatProjectConfig(config *projectConfig) string {
	if config == nil {
		return ""
	}
	data, err := json.Marshal(config)
	if err != nil {
		return ""
	}
	return string(data)
}

func confirmProjectRemoval(cmd *cobra.Command, id string) (bool, error) {
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Remove project %q? Type the project id to confirm: ", id); err != nil {
		return false, err
	}
	reader := bufio.NewReader(cmd.InOrStdin())
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return false, err
	}
	return strings.TrimSpace(line) == id, nil
}
