package chat

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// DeliverLive hands a message to a session's running Chat controller. Unlike a
// relay it never queues for a sleeping session or wakes one: a cold target is
// refused with ports.ErrChatNotLive. A message already delivered under the same client
// message id returns its turn without sending again.
func (s *Service) DeliverLive(ctx context.Context, id domain.SessionID, text, clientMessageID string, options ports.MessageDeliveryOptions) (domain.ConversationTurn, error) {
	if clientMessageID == "" {
		return domain.ConversationTurn{}, errors.New("live delivery needs a client message id")
	}
	msg := ports.ChatUserMessage{
		Text: text, ClientMessageID: clientMessageID, SenderDisplayName: options.SenderName,
		Origin: domain.MessageOriginAutomation, AuthoredByUser: options.AuthoredByUser,
	}
	if turn, found, err := s.sentMessageRetry(ctx, id, msg); err != nil || found {
		return turn, err
	}
	record, err := s.requireChatSession(ctx, id)
	if err != nil {
		return domain.ConversationTurn{}, err
	}
	if record.IsTerminated || record.HibernatedAt != nil {
		return domain.ConversationTurn{}, ports.ErrChatNotLive
	}
	restarting, err := s.checkOtherWriter(ctx, record)
	if err != nil {
		return domain.ConversationTurn{}, err
	}
	if restarting {
		return domain.ConversationTurn{}, ports.ErrChatNotLive
	}
	controller, release, err := s.admitController(ctx, id, liveOnly)
	if errors.Is(err, errAsleep) || errors.Is(err, ErrNoController) {
		return domain.ConversationTurn{}, ports.ErrChatNotLive
	}
	if err != nil {
		return domain.ConversationTurn{}, err
	}
	turn, err := controller.Send(ctx, msg)
	release()
	if err != nil {
		return domain.ConversationTurn{}, err
	}
	if turn.ID == "" {
		turn, _, err = s.sentMessageRetry(ctx, id, msg)
	}
	return turn, err
}

// DeliveredTurn reads, without contacting a provider, the turn a client
// message id landed in; false when no such message was recorded.
func (s *Service) DeliveredTurn(ctx context.Context, id domain.SessionID, clientMessageID string) (domain.ConversationTurn, bool, error) {
	conversation, err := s.store.ConversationForSession(ctx, id)
	if err != nil {
		return domain.ConversationTurn{}, false, errors.Errorf("read delivered conversation: %w", err)
	}
	return sentMessageReceipt(ctx, s.store, conversation.ID, ports.ChatUserMessage{ClientMessageID: clientMessageID}, true)
}
