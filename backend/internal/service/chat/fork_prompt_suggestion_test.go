package chat

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestSuggestNextMessageOffBlocksBothSuggestionPaths(t *testing.T) {
	ran := false
	s := &Service{runPromptSuggestion: func(context.Context, domain.SessionID, string, string, string) (string, error) {
		ran = true
		return "next", nil
	}}
	worker := StartConfig{SessionID: "s", Harness: domain.HarnessClaudeCode, Kind: domain.KindWorker, CreatedBy: domain.SessionCreatedByUser}
	for name, setting := range map[string]func(context.Context) bool{
		"unset": nil,
		"off":   func(context.Context) bool { return false },
	} {
		s.suggestNextMessage = setting
		if s.providerWritesSuggestions(context.Background(), worker) {
			t.Fatalf("%s: Claude Code was asked to write suggestions", name)
		}
		prompt, err := s.PromptSuggestion(context.Background(), "s", "turn")
		if err != nil || prompt != "" || ran {
			t.Fatalf("%s: prompt=%q err=%v ran=%v, want no suggestion and no model call", name, prompt, err, ran)
		}
	}
}
