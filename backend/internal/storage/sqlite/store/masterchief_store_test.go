package store_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestLatestFinishedProviderTurnIgnoresUnfinishedAndOtherSessions(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	if _, _, found, err := s.LatestFinishedProviderTurn(ctx, conversation.ID, session.ID); err != nil || found {
		t.Fatalf("empty conversation: found=%v err=%v", found, err)
	}
	appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "first")
	if err := s.BindTurnToProvider(ctx, "turn-a", "provider-turn-a", testNow); err != nil {
		t.Fatalf("bind a: %v", err)
	}
	if err := s.SettleTurn(ctx, conversation.ID, "provider-turn-a", domain.TurnStateCompleted, "", testNow); err != nil {
		t.Fatalf("settle a: %v", err)
	}
	appendBranchPrompt(t, s, session, conversation, "generation-root", "b", "second")
	if err := s.BindTurnToProvider(ctx, "turn-b", "provider-turn-b", testNow); err != nil {
		t.Fatalf("bind b: %v", err)
	}

	turnID, at, found, err := s.LatestFinishedProviderTurn(ctx, conversation.ID, session.ID)
	if err != nil || !found || turnID != "provider-turn-a" || at == nil {
		t.Fatalf("latest finished = %q at %v found=%v err=%v, want provider-turn-a (turn b still runs)", turnID, at, found, err)
	}
	if _, _, found, err := s.LatestFinishedProviderTurn(ctx, conversation.ID, "replacement-session"); err != nil || found {
		t.Fatalf("a replacement must not inherit its predecessor's turn: found=%v err=%v", found, err)
	}
}
