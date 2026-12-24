package chat

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// RunBackgroundTask executes a short provider turn without publishing a Chat
// controller or conversation into AO's durable session history.
func (s *Service) RunBackgroundTask(ctx context.Context, harness domain.AgentHarness, cfg ports.ChatStartConfig, prompt string, content ...ports.ChatContent) (_ string, err error) {
	hasPrompt := strings.TrimSpace(prompt) != ""
	if !hasPrompt && len(content) == 0 {
		return "", errors.New("background task prompt is empty")
	}
	conversation, err := s.startBackgroundConversation(ctx, harness, &cfg)
	if err != nil {
		return "", err
	}
	defer func() {
		if cleanupErr := cleanupUnpublishedConversation(conversation, true); err == nil && cleanupErr != nil {
			err = errors.Errorf("stop background %s task: %w", harness, cleanupErr)
		}
	}()

	filtered := filterBackgroundTaskContent(content, conversation.Capabilities())
	if !hasPrompt && len(filtered) == 0 {
		return "", errors.New("background task prompt is empty")
	}
	return runBackgroundTurn(ctx, harness, conversation, backgroundTurnText(cfg.SystemPrompt, prompt, hasPrompt), filtered, nil)
}

// RunConfinedTurn runs one text-only turn as RunBackgroundTask does, and keeps
// its answer only when the provider confirmed it loaded no tool and no tool
// server. A provider that cannot report what it loaded is refused.
func (s *Service) RunConfinedTurn(ctx context.Context, harness domain.AgentHarness, cfg ports.ChatStartConfig, prompt string) (_ ports.ChatConfinedTurn, err error) {
	if strings.TrimSpace(prompt) == "" {
		return ports.ChatConfinedTurn{}, errors.New("confined turn prompt is empty")
	}
	conversation, err := s.startBackgroundConversation(ctx, harness, &cfg)
	if err != nil {
		return ports.ChatConfinedTurn{}, err
	}
	defer func() {
		if cleanupErr := cleanupUnpublishedConversation(conversation, true); err == nil && cleanupErr != nil {
			err = errors.Errorf("stop confined %s turn: %w", harness, cleanupErr)
		}
	}()
	reporter, ok := conversation.(ports.ChatConfinementReporter)
	if !ok {
		return ports.ChatConfinedTurn{}, errors.Errorf("confined turn for %s: %w", harness, ports.ErrChatUnsupported)
	}
	var usage *ports.ChatUsage
	text, turnErr := runBackgroundTurn(ctx, harness, conversation, backgroundTurnText(cfg.SystemPrompt, prompt, true), nil, func(u ports.ChatUsage) {
		usage = &u
	})
	result := ports.ChatConfinedTurn{Usage: usage, Report: reporter.ConfinementReport()}
	if !result.Report.ToolFree() {
		return result, errors.Errorf("confined %s turn: %w", harness, ports.ErrChatConfinementUnconfirmed)
	}
	if turnErr != nil {
		return result, turnErr
	}
	result.Text = text
	return result, nil
}

func (s *Service) startBackgroundConversation(ctx context.Context, harness domain.AgentHarness, cfg *ports.ChatStartConfig) (ports.ChatConversation, error) {
	if s.newID == nil {
		return nil, errors.New("background task id factory is unavailable")
	}
	driver, err := s.drivers.Driver(harness)
	if err != nil {
		return nil, errors.Errorf("background task driver for %s: %w", harness, err)
	}
	if confiner, ok := driver.(ports.ChatTextOnlyConfiner); !ok || !confiner.ConfinesTextOnlyTurns() {
		return nil, errors.Errorf("background task for %s: %w", harness, ports.ErrChatUnsupported)
	}

	cfg.SessionID = domain.SessionID("background-" + s.newID())
	cfg.ProviderScopeID = s.newID()
	cfg.ProviderIDsScoped = true
	cfg.Ephemeral = true
	cfg.Effort = ""
	cfg.ReadOnly = true
	cfg.DisableNetwork = true
	cfg.DisableTools = true
	cfg.IsolatedEnv = true
	cfg.MCPServers = nil
	cfg.PromptSuggestions = false
	conversation, err := driver.Start(ctx, *cfg)
	if err != nil {
		return nil, errors.Errorf("start background %s task: %w", harness, err)
	}
	return conversation, nil
}

// Send the generation request as the turn itself. The input can describe
// arbitrary work, and some providers act on it when it is sent unqualified.
func backgroundTurnText(systemPrompt, prompt string, hasPrompt bool) string {
	instructions := strings.TrimSpace(systemPrompt)
	if instructions == "" {
		return prompt
	}
	if !hasPrompt {
		return instructions
	}
	input, _ := json.Marshal(prompt)
	return instructions + "\n\nInput data (JSON string):\n" + string(input)
}

func filterBackgroundTaskContent(content []ports.ChatContent, caps ports.ChatCapabilities) []ports.ChatContent {
	if len(content) == 0 {
		return nil
	}
	filtered := make([]ports.ChatContent, 0, len(content))
	for _, item := range content {
		switch item.Type {
		case "image":
			if caps.Has(ports.ChatCapabilityImages) && item.Data != "" && item.MIMEType != "" {
				filtered = append(filtered, item)
			}
		case "resource":
			if caps.Has(ports.ChatCapabilityEmbeddedContext) && item.URI != "" {
				filtered = append(filtered, item)
			}
		case "resource_link":
			if caps.Has(ports.ChatCapabilityResourceLinks) && item.URI != "" && item.Name != "" {
				filtered = append(filtered, item)
			}
		}
	}
	return filtered
}

func runBackgroundTurn(ctx context.Context, harness domain.AgentHarness, conversation ports.ChatConversation, prompt string, content []ports.ChatContent, onUsage func(ports.ChatUsage)) (string, error) {
	settings, err := backgroundTaskSettings(ctx, conversation)
	if err != nil {
		return "", errors.Errorf("configure background %s task: %w", harness, err)
	}
	turn, err := conversation.SendTurn(ctx, ports.ChatUserMessage{
		Text:     prompt,
		Content:  content,
		Origin:   domain.MessageOriginAutomation,
		Settings: settings,
	})
	if err != nil {
		return "", errors.Errorf("send background %s task: %w", harness, err)
	}
	if deferred, ok := conversation.(ports.ChatDeferredTurnStarter); ok {
		if err := deferred.StartDeferredTurn(turn.ProviderTurnID); err != nil {
			return "", errors.Errorf("start deferred background %s task: %w", harness, err)
		}
	}

	// The answer is the message the agent started last, with its latest text: an
	// earlier message that reopens can complete after it.
	order := map[string]int{}
	texts := map[string]string{}
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case event, ok := <-conversation.Events():
			if !ok {
				return "", errors.New("background task provider stopped before completing")
			}
			if event.ProviderTurnID != "" && event.ProviderTurnID != turn.ProviderTurnID {
				continue
			}
			switch event.Kind {
			case ports.ChatEventMessageDelta:
				if _, seen := order[event.ProviderItemID]; !seen {
					order[event.ProviderItemID] = len(order)
				}
			case ports.ChatEventMessageCompleted:
				if _, seen := order[event.ProviderItemID]; !seen {
					order[event.ProviderItemID] = len(order)
				}
				if text := strings.TrimSpace(event.Text); text != "" {
					texts[event.ProviderItemID] = text
				}
			case ports.ChatEventUsage:
				if onUsage != nil && event.Usage != nil {
					onUsage(*event.Usage)
				}
			case ports.ChatEventApprovalRequested, ports.ChatEventInputRequested:
				return "", errors.New("background task requested user interaction")
			case ports.ChatEventCommandInput, ports.ChatEventCommandOutputDelta, ports.ChatEventTurnDiff:
				return "", errors.New("background task attempted a tool call")
			case ports.ChatEventActivityStarted, ports.ChatEventActivityCompleted:
				if backgroundToolActivity(event.ActivityKind) {
					return "", errors.New("background task attempted a tool call")
				}
			case ports.ChatEventError:
				if event.Err != nil {
					return "", event.Err
				}
				return "", errors.New("background task provider reported an error")
			case ports.ChatEventTurnCompleted:
				if event.TurnState != domain.TurnStateCompleted {
					return "", errors.Errorf("background task ended with %s", event.TurnState)
				}
				answer, last := "", -1
				for item, text := range texts {
					if order[item] > last {
						answer, last = text, order[item]
					}
				}
				if answer == "" {
					return "", errors.New("background task returned no text")
				}
				return answer, nil
			}
		}
	}
}

func backgroundToolActivity(kind domain.ActivityKind) bool {
	switch kind {
	case domain.ActivityKindCommand, domain.ActivityKindFileChange, domain.ActivityKindMCPTool,
		domain.ActivityKindAOAction, domain.ActivityKindUserInput, domain.ActivityKindApproval:
		return true
	default:
		return false
	}
}

// The provider's live catalog keeps this text-only call from inheriting an
// expensive reasoning setting or choosing a level its model cannot use.
func backgroundTaskSettings(ctx context.Context, conversation ports.ChatConversation) (ports.ChatTurnSettings, error) {
	switch provider := conversation.(type) {
	case ports.ChatConfigOptionController:
		catalog, err := provider.ListConfigOptions(ctx)
		if err != nil {
			return ports.ChatTurnSettings{}, err
		}
		for _, option := range catalog {
			if option.Category != "thought_level" || option.Type != ports.ChatConfigOptionSelect {
				continue
			}
			values := make([]string, 0, len(option.Choices))
			for _, choice := range option.Choices {
				values = append(values, choice.Value)
			}
			if effort := lowestBackgroundEffort(values); effort != "" && effort != option.Current.Select {
				if _, err := provider.SetConfigOption(ctx, option.ID, ports.ChatConfigOptionValue{Select: effort}); err != nil {
					return ports.ChatTurnSettings{}, err
				}
			}
		}
	case ports.ChatModelLister:
		catalog, err := provider.ListModels(ctx)
		if err != nil {
			return ports.ChatTurnSettings{}, err
		}
		for _, model := range catalog {
			if model.Default {
				return ports.ChatTurnSettings{Effort: lowestBackgroundEffort(model.Efforts)}, nil
			}
		}
	}
	return ports.ChatTurnSettings{}, nil
}

func lowestBackgroundEffort(values []string) string {
	var best string
	bestRank := 8
	for _, value := range values {
		var rank int
		switch strings.ToLower(value) {
		case "none", "off":
			rank = 0
		case "minimal":
			rank = 1
		case "low":
			rank = 2
		case "medium":
			rank = 3
		case "high":
			rank = 4
		case "xhigh":
			rank = 5
		case "max":
			rank = 6
		case "ultra":
			rank = 7
		default:
			continue
		}
		if rank < bestRank {
			best, bestRank = value, rank
		}
	}
	return best
}
