package session

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// SetRoutePreview wires the project's read-only selector before serving requests.
func (s *Service) SetRoutePreview(preview func(context.Context, domain.ProjectRecord, smartrouting.PreviewInput) (domain.RoutePreviewResult, error)) {
	s.routePreview = preview
	s.routeAdmission = make(chan struct{}, 1)
}

// SetServerRoutePreview wires the selector that reads a server's accounts, usage and models.
func (s *Service) SetServerRoutePreview(preview func(context.Context, domain.ProjectRecord, smartrouting.PreviewInput, *smartrouting.PreviewSources) (domain.RoutePreviewResult, error)) {
	s.serverRoutePreview = preview
}

// SetRoutingLog wires the best-effort sink before the service starts.
func (s *Service) SetRoutingLog(sink domain.RoutingLogSink) {
	s.routingLog = sink
}

func (s *Service) prepareWorkerRouting(ctx context.Context, project domain.ProjectRecord, cfg *ports.SpawnConfig) (func(), error) {
	release := func() {}
	setting := project.Config.SmartRouting
	if s.routeAdmission != nil && cfg.WorkerRouting != nil && setting != nil && setting.Mode == domain.SmartRoutingOn {
		select {
		case s.routeAdmission <- struct{}{}:
			release = sync.OnceFunc(func() { <-s.routeAdmission })
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := s.routeNewWorker(ctx, project, cfg); err != nil {
		release()
		return nil, err
	}
	if cfg.RoutingDecision != nil && cfg.RoutingDecision.Applied {
		cfg.OnRouteRecorded = release
	} else {
		release()
	}
	return release, nil
}

func (s *Service) routeNewWorker(ctx context.Context, project domain.ProjectRecord, cfg *ports.SpawnConfig) error {
	return s.routeWorker(ctx, project, cfg, s.routePreview, "")
}

func (s *Service) routeWorker(ctx context.Context, project domain.ProjectRecord, cfg *ports.SpawnConfig, routePreview routePreviewFunc, server string) error {
	request, setting := cfg.WorkerRouting, project.Config.SmartRouting
	if request == nil || setting == nil || routePreview == nil ||
		(setting.Mode != domain.SmartRoutingPreview && setting.Mode != domain.SmartRoutingOn) ||
		cfg.Kind != domain.KindWorker || cfg.ProjectID == "" || !project.ArchivedAt.IsZero() || cfg.ControllerPlaced ||
		cfg.AutomationRunID != nil || cfg.AutomationID != "" || cfg.CreatedBy.Valid() ||
		cfg.Fork != nil || cfg.Transfer != nil {
		return nil
	}
	pipeline := request.Pipeline
	if pipeline == nil {
		pipeline = project.Config.DefaultPipeline
	}
	if pipeline != nil && pipeline.Mode == domain.PipelineModeWorkflow {
		return nil
	}
	parent := cfg.ParentSessionID
	if who := access.CallerFrom(ctx); who.Kind == access.CallerSession {
		parent = domain.SessionID(who.ID)
	}
	if parent != "" {
		session, found, err := s.store.GetSession(ctx, parent)
		if err != nil {
			return err
		}
		if !found || session.IsTerminated || session.ProjectID != cfg.ProjectID || session.Kind != domain.KindOrchestrator {
			return nil
		}
	}
	if request.EffortHint != "" && request.EffortHint != "normal" && request.EffortHint != "higher" {
		return apierr.Invalid("INVALID_ROUTING_EFFORT_HINT", "effortHint must be normal or higher", nil)
	}
	input := smartrouting.PreviewInput{
		CaptureLog:          s.routingLog != nil,
		Category:            strings.TrimSpace(request.Category),
		SuggestedCategory:   strings.TrimSpace(request.SuggestedCategory),
		EffortHint:          request.EffortHint,
		Harness:             string(cfg.Harness),
		Model:               strings.TrimSpace(cfg.AgentConfig.Model),
		Effort:              strings.TrimSpace(cfg.AgentConfig.Effort),
		EffortPinned:        cfg.EffortOverride,
		StartSettingsPinned: cfg.FastMode || cfg.AutoCompactWindow != "",
		AccountID:           cfg.AgentAccountID,
		VerifyLaunchAccount: setting.Mode == domain.SmartRoutingOn,
	}
	var fallback domain.AgentHarness
	if project.Config.Worker.Harness == "" && s.preferredAgent != nil {
		input.WorkerDefaultHarness = func(ctx context.Context) domain.AgentHarness {
			fallback = s.pickLaunchableProjectAgent(ctx)
			return fallback
		}
	}
	pins := smartrouting.LogPins(cfg.Harness != "" && cfg.Harness != request.DefaultHarness,
		input.Model != "", input.Effort != "" || input.EffortPinned, input.AccountID != "", cfg.FastMode, cfg.AutoCompactWindow != "")
	if len(pins) != 0 {
		decision := domain.RoutePreviewResult{Reason: "manual_override", Detail: "Routing skipped (manual pin).", Pins: pins}
		cfg.RoutingDecision = &decision
		if s.routingLog != nil {
			snapshot := decision
			preview, err := routePreview(ctx, project, smartrouting.PreviewInput{
				CaptureLog: true, Category: input.Category, SuggestedCategory: input.SuggestedCategory,
				EffortHint: input.EffortHint, WorkerDefaultHarness: input.WorkerDefaultHarness,
			})
			if err == nil {
				snapshot = preview
				snapshot.Reason = decision.Reason
				snapshot.Detail = decision.Detail + " Without pins: " + preview.Detail
				snapshot.Pins = pins
			} else {
				snapshot.Detail += " Could not evaluate the unpinned preview."
			}
			s.setRoutingPromptHook(cfg, setting.Mode, parent, input, snapshot, server)
		}
		return nil
	}
	decision, err := routePreview(ctx, project, input)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.logger != nil {
			s.logger.WarnContext(ctx, "failed to evaluate project routing policy", "project", project.ID, "error", err)
		}
		detail := "The registered project routing policy could not be evaluated."
		var policyErr *apierr.Error
		if errors.As(err, &policyErr) && policyErr.Code == "ROUTING_POLICY_UNREADABLE" {
			detail += " " + policyErr.Message
		}
		decision = domain.RoutePreviewResult{Reason: "no_eligible_choice", Detail: detail}
	}
	cfg.RoutingDecision = &decision
	if s.routingLog != nil {
		s.setRoutingPromptHook(cfg, setting.Mode, parent, input, decision, server)
		cfg.RoutingDecision.LogCandidates = nil
	}
	if setting.Mode != domain.SmartRoutingOn || decision.Reason == "manual_override" {
		return nil
	}
	if err != nil {
		return routingManualChoice(decision, decision.Detail)
	}
	explicitSpecialty := input.Category != "" && input.Category != smartrouting.General
	// An explicit category is never switched by itself: Fast with no choices
	// is refused even though the preview falls back to General.
	if (explicitSpecialty && (decision.Candidate == nil || decision.CategoryReason == smartrouting.UnconfiguredFast)) ||
		decision.Reason == "no_eligible_choice" {
		return routingManualChoice(decision, routingRefusalCause(input.Category, decision))
	}
	if choice := decision.Candidate; choice != nil {
		if choice.Harness == domain.HarnessUnreal && cfg.AgentConfig.Permissions != domain.PermissionModeBypassPermissions {
			return routingManualChoice(decision, "The routed agent needs bypassed approvals, which routing never grants.")
		}
		cfg.Harness = choice.Harness
		cfg.AgentConfig.Model = choice.Model
		cfg.AgentConfig.Effort = decision.EffectiveEffort
		cfg.EffortOverride = true
		cfg.AgentAccountID = choice.AccountID
		decision.Applied = true
	} else if decision.Reason == "project_defaults" && fallback != "" {
		cfg.Harness = fallback
	}
	return nil
}

func routingManualChoice(decision domain.RoutePreviewResult, cause string) *apierr.Error {
	message := "Smart Routing cannot start this task automatically."
	if cause = strings.TrimSpace(cause); cause != "" {
		message += " " + cause
	}
	message += " Choose a harness, model, effort, or account to continue."
	details := map[string]any{"routingDecision": decision}
	if decision.AllUsedUp() {
		// The start can wait instead: asked again with queueUntilReset, it
		// begins by itself once an account has room.
		message += " Or queue it to start by itself when an account has room."
		details["queueable"] = true
		if decision.EarliestResetAt != nil {
			details["resetsAt"] = decision.EarliestResetAt.UTC().Format(time.RFC3339)
		}
	}
	return apierr.Conflict("ROUTING_MANUAL_CHOICE_REQUIRED", message, details)
}

// routingRefusalCause says in plain words why routing refused a start: the
// requested category has no choices, or which accounts are used up and when
// the first has room again, and which categories have room instead.
func routingRefusalCause(requested string, d domain.RoutePreviewResult) string {
	if d.CategoryReason == smartrouting.UnconfiguredFast {
		cause := "The fast category has no approved choices in this project, and routing never switches a category you named."
		if d.Candidate != nil && d.Category != "" {
			cause += fmt.Sprintf(" The %s category has room: start with --category %s.", d.Category, d.Category)
		}
		return cause
	}
	var parts []string
	category := cmp.Or(d.Category, requested)
	if d.Candidate == nil && category != "" {
		parts = append(parts, fmt.Sprintf("No approved choice in the %s category can be used now.", category))
	}
	var usedUp []string
	for _, c := range d.Candidates {
		if c.Weight > 0 || c.RemainingPercent == nil {
			continue
		}
		label := cmp.Or(c.AccountName, c.AccountID, string(c.Harness)+" / "+c.Model)
		if c.Window != "" {
			label += " (" + c.Window + ")"
		}
		usedUp = append(usedUp, label)
	}
	if len(usedUp) > 0 {
		parts = append(parts, "Used up: "+strings.Join(usedUp, ", ")+".")
	}
	if d.EarliestResetAt != nil {
		parts = append(parts, "The first one has room again at "+d.EarliestResetAt.Local().Format("Mon Jan 2 15:04 MST")+".")
	}
	if len(d.RoomInCategories) > 0 {
		parts = append(parts, fmt.Sprintf("These categories have room: %s; start with --category %s.", strings.Join(d.RoomInCategories, ", "), d.RoomInCategories[0]))
	}
	return strings.Join(parts, " ")
}

func (s *Service) setRoutingPromptHook(cfg *ports.SpawnConfig, mode domain.SmartRoutingMode, parent domain.SessionID, input smartrouting.PreviewInput, decision domain.RoutePreviewResult, server string) {
	record := domain.RoutingLogRecord{
		At: s.now().UTC(), ProjectID: cfg.ProjectID, Source: cfg.WorkerRouting.Source, WorkerHost: server,
		OrchestratorSessionID: parent, TaskName: cfg.DisplayName, IssueID: cfg.IssueID,
		Mode: mode, Category: decision.Category, Selection: decision.LogSelection,
		Candidates: decision.LogCandidates, Reason: decision.Reason, Detail: decision.Detail,
	}
	if parent != "" {
		record.Source = "orchestrator"
	} else if record.Source == "" {
		record.Source = "cli"
	}
	record.CategorySource = smartrouting.CategorySource(input.Category, input.SuggestedCategory)
	if record.Category == "" {
		record.Category = input.Category
	}
	if choice := decision.Candidate; choice != nil {
		record.Chosen = &domain.RoutingLogChoice{RoutePreviewCandidate: *choice, Effort: decision.EffectiveEffort}
		if record.Chosen.AccountID == "" {
			record.Chosen.AccountID = decision.LogAccountID
		}
	}
	record.Pins = decision.Pins
	cfg.OnRoutingPrompt = func(rec domain.SessionRecord, launch domain.RoutingLogChoice, prompt string) {
		row := record
		row.SessionID = rec.ID
		if row.TaskName == "" {
			row.TaskName = rec.DisplayName
		}
		row.Launch, row.Prompt = &launch, &prompt
		s.routingLog(row)
	}
}

type routePreviewFunc = func(context.Context, domain.ProjectRecord, smartrouting.PreviewInput) (domain.RoutePreviewResult, error)

// ServerRoute is the routing of a new worker that will start on a server.
type ServerRoute struct {
	// Route routes the worker against one server's sources; nil when routing
	// does not apply to it. Each call replaces the decision Record logs.
	Route func(ctx context.Context, server string, sources smartrouting.PreviewSources) (*domain.RoutePreviewResult, error)
	// Record logs the last decision for the worker the server started.
	Record func(rec domain.SessionRecord, launch domain.RoutingLogChoice, prompt string)
}

// RouteOnServer applies the project's routing policy to a worker cfg asks
// for, against the server it starts on, with the exceptions a local worker has.
func (s *Service) RouteOnServer(ctx context.Context, cfg ports.SpawnConfig) (ServerRoute, error) {
	project, found, err := s.store.GetProject(ctx, string(cfg.ProjectID))
	if err != nil || !found {
		return ServerRoute{}, err
	}
	setting := project.Config.SmartRouting
	if s.serverRoutePreview == nil || cfg.WorkerRouting == nil || setting == nil ||
		(setting.Mode != domain.SmartRoutingPreview && setting.Mode != domain.SmartRoutingOn) {
		return ServerRoute{}, nil
	}
	var mu sync.Mutex
	var last func(domain.SessionRecord, domain.RoutingLogChoice, string)
	route := func(ctx context.Context, server string, sources smartrouting.PreviewSources) (*domain.RoutePreviewResult, error) {
		attempt := cfg
		attempt.RoutingDecision, attempt.OnRoutingPrompt = nil, nil
		preview := func(ctx context.Context, row domain.ProjectRecord, input smartrouting.PreviewInput) (domain.RoutePreviewResult, error) {
			return s.serverRoutePreview(ctx, row, input, &sources)
		}
		if err := s.routeWorker(ctx, project, &attempt, preview, server); err != nil {
			return nil, err
		}
		mu.Lock()
		last = attempt.OnRoutingPrompt
		mu.Unlock()
		return attempt.RoutingDecision, nil
	}
	record := func(rec domain.SessionRecord, launch domain.RoutingLogChoice, prompt string) {
		mu.Lock()
		hook := last
		mu.Unlock()
		if hook != nil {
			hook(rec, launch, prompt)
		}
	}
	return ServerRoute{Route: route, Record: record}, nil
}
