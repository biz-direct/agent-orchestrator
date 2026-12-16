package session

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// SetRoutePreview wires the project's read-only selector before serving requests.
func (s *Service) SetRoutePreview(preview func(context.Context, domain.ProjectRecord, smartrouting.PreviewInput) (domain.RoutePreviewResult, error)) {
	s.routePreview = preview
}

func (s *Service) routeNewWorker(ctx context.Context, project domain.ProjectRecord, cfg *ports.SpawnConfig) error {
	request, setting := cfg.WorkerRouting, project.Config.SmartRouting
	if request == nil || setting == nil || s.routePreview == nil ||
		(setting.Mode != domain.SmartRoutingPreview && setting.Mode != domain.SmartRoutingOn) ||
		cfg.Kind != domain.KindWorker || cfg.ProjectID == "" || cfg.ControllerPlaced ||
		cfg.AutomationRunID != nil || cfg.AutomationID != "" || cfg.BotID != "" || cfg.CreatedBy.Valid() ||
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
		Category:          strings.TrimSpace(request.Category),
		SuggestedCategory: strings.TrimSpace(request.SuggestedCategory),
		EffortHint:        request.EffortHint,
		Harness:           string(cfg.Harness),
		Model:             strings.TrimSpace(cfg.AgentConfig.Model),
		Effort:            strings.TrimSpace(cfg.AgentConfig.Effort),
		EffortPinned:      cfg.EffortOverride,
		AccountID:         cfg.AgentAccountID,
	}
	decision, err := s.routePreview(ctx, project, input)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		decision = domain.RoutePreviewResult{Reason: "no_eligible_choice", Detail: "The registered project routing policy could not be evaluated. Use route preview to inspect the policy error."}
	}
	cfg.RoutingDecision = &decision
	if setting.Mode != domain.SmartRoutingOn || decision.Reason == "manual_override" {
		return nil
	}
	explicitSpecialty := input.Category != "" && input.Category != smartrouting.General
	if (explicitSpecialty && (decision.Candidate == nil || decision.CategoryReason == smartrouting.UnconfiguredFast)) ||
		decision.Reason == "no_eligible_choice" {
		return routingManualChoice(decision)
	}
	if choice := decision.Candidate; choice != nil {
		if choice.Harness == domain.HarnessUnreal && cfg.AgentConfig.Permissions != domain.PermissionModeBypassPermissions {
			return routingManualChoice(decision)
		}
		cfg.Harness = choice.Harness
		cfg.AgentConfig.Model = choice.Model
		cfg.AgentConfig.Effort = decision.EffectiveEffort
		cfg.EffortOverride = true
	}
	return nil
}

func routingManualChoice(decision domain.RoutePreviewResult) error {
	return apierr.Conflict("ROUTING_MANUAL_CHOICE_REQUIRED", "Smart Routing cannot start this task automatically. Choose a harness, model, effort, or account to continue.", map[string]any{"routingDecision": decision})
}
