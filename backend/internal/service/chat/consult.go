package chat

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionenv"
)

// ConsultFork answers one question from a text-only copy of a live session's
// conversation. The session is never sent to, woken or changed: the copy is
// taken while the source is quiet under the non-waking admission, runs with
// no tools in the confined environment, and its answer is kept only when the
// provider confirmed it loaded none. The copy is stopped afterwards.
func (s *Service) ConsultFork(ctx context.Context, req ports.ConsultRequest) (_ ports.ChatConsultation, err error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return ports.ChatConsultation{}, errors.New("consultation prompt is empty")
	}
	if s.newID == nil {
		return ports.ChatConsultation{}, errors.New("consultation id factory is unavailable")
	}
	source, release, err := s.admitController(ctx, req.SessionID, liveOnly)
	if errors.Is(err, errAsleep) || errors.Is(err, ErrNoController) {
		return ports.ChatConsultation{}, ports.ErrChatNotLive
	}
	if err != nil {
		return ports.ChatConsultation{}, err
	}
	defer release()
	if source.harness != req.Harness {
		return ports.ChatConsultation{}, ports.ErrChatConsultSourceChanged
	}
	cfg, driver, err := s.branchLaunchConfig(ctx, source)
	if err != nil {
		return ports.ChatConsultation{}, err
	}
	forker, isolated := driver.(ports.ChatIsolatedForker)
	confiner, confines := driver.(ports.ChatTextOnlyConfiner)
	if !isolated || !confines || !confiner.ConfinesTextOnlyTurns() || !source.Capabilities().Has(ports.ChatCapabilityForkCurrent) {
		return ports.ChatConsultation{}, errors.Errorf("consult %s: %w", req.Harness, ports.ErrChatUnsupported)
	}
	sourceID := source.conv.ProviderConversationID()
	if sourceID == "" || sourceID != req.ProviderConversationID {
		return ports.ChatConsultation{}, ports.ErrChatConsultSourceChanged
	}
	conv, err := forker.ForkIntoHost(ctx, sourceID, "", ports.ChatStartConfig{
		SessionID: domain.SessionID("consult-" + s.newID()), DataDir: cfg.DataDir, WorkspacePath: cfg.WorkspacePath,
		Env: sessionenv.Confine(cfg.Env), IsolatedEnv: true, Model: cfg.Model, Permissions: ports.PermissionModeAcceptEdits,
		ProviderScopeID: s.newID(), ProviderIDsScoped: true, Ephemeral: true, ReadOnly: true, DisableNetwork: true, DisableTools: true,
		AcquireForkSource: func(ctx context.Context) (context.Context, func(), error) {
			return s.holdConsultSource(ctx, req, source)
		},
	})
	if err != nil {
		return ports.ChatConsultation{}, err
	}
	defer func() {
		if cleanupErr := cleanupUnpublishedConversation(conv, true); err == nil && cleanupErr != nil {
			err = errors.Errorf("stop consultation copy: %w", cleanupErr)
		}
	}()
	reporter, ok := conv.(ports.ChatConfinementReporter)
	if !ok {
		return ports.ChatConsultation{}, errors.Errorf("consult %s: %w", req.Harness, ports.ErrChatUnsupported)
	}
	var result ports.ChatConsultation
	text, turnErr := runBackgroundTurn(ctx, req.Harness, conv, backgroundTurnText(req.SystemPrompt, req.Prompt, true), nil, func(u ports.ChatUsage) {
		result.Usage = &u
	})
	result.Report = reporter.ConfinementReport()
	if !result.Report.ToolFree() {
		return result, errors.Errorf("consult %s: %w", req.Harness, ports.ErrChatConfinementUnconfirmed)
	}
	if turnErr != nil {
		return result, turnErr
	}
	result.Text = text
	return result, nil
}

// holdConsultSource keeps the source quiet while its context is copied: the
// same controller and provider conversation, no turn running, no send
// admitted, and the caller's pins still true.
func (s *Service) holdConsultSource(ctx context.Context, req ports.ConsultRequest, source *Controller) (context.Context, func(), error) {
	gate := s.controllerGate(domain.SessionConversationOwner(req.SessionID))
	if err := gate.lock(ctx); err != nil {
		return nil, nil, err
	}
	current, err := s.Controller(req.SessionID)
	if err != nil || current != source || source.conv.ProviderConversationID() != req.ProviderConversationID {
		gate.unlock()
		return nil, nil, ports.ErrChatConsultSourceChanged
	}
	if source.busy() {
		gate.unlock()
		return nil, nil, ports.ErrChatConsultSourceBusy
	}
	source.sendMu.Lock()
	unlock := func() { source.sendMu.Unlock(); gate.unlock() }
	if req.Pin != nil {
		if err := req.Pin(ctx); err != nil {
			unlock()
			return nil, nil, err
		}
	}
	return ctx, unlock, nil
}
