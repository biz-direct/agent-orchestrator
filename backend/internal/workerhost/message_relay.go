package workerhost

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/mobilebridge"
)

const messageRelayPath = "/api/v1/reports/relay-messages"
const messageRelayTimeout = 45 * time.Second
const messageRelayCapacity = 32

// RelayMessage is a delegated worker's send to a session on its controller.
type RelayMessage struct {
	ClientMessageID string           `json:"clientMessageId,omitempty"`
	ID              string           `json:"id"`
	WorkerID        domain.SessionID `json:"workerId"`
	TargetID        domain.SessionID `json:"targetId"`
	// Scoped messages leave TargetID empty so older controllers cannot deliver them without the kind check.
	OrchestratorID domain.SessionID `json:"orchestratorId,omitempty"`
	Text           string           `json:"text"`
}

// RelayMessageResult carries the controller's acceptance or error.
type RelayMessageResult struct {
	ID        string           `json:"id"`
	ProjectID domain.ProjectID `json:"projectId,omitempty"`
	HostID    string           `json:"hostId,omitempty"`
	Kind      apierr.Kind      `json:"kind,omitempty"`
	Code      string           `json:"code,omitempty"`
	Message   string           `json:"message,omitempty"`
}

// RelayMessagesRequest claims messages for owned workers or acknowledges one delivery.
type RelayMessagesRequest struct {
	WorkerIDs []domain.SessionID  `json:"workerIds,omitempty"`
	Result    *RelayMessageResult `json:"result,omitempty"`
}

// RelayMessagesResponse carries the messages claimed by a controller.
type RelayMessagesResponse struct {
	Messages []RelayMessage `json:"messages"`
}

type delegationReader interface {
	DelegatingController(context.Context, domain.SessionID) (string, bool, error)
}

// MessageRelay holds pending sends on the worker host until the originating calls finish.
type MessageRelay struct {
	delegations delegationReader
	pairingPath string
	mu          sync.Mutex
	pending     map[string]*pendingMessage
}

type pendingMessage struct {
	message RelayMessage
	owner   string
	claimed bool
	result  chan RelayMessageResult
}

// NewMessageRelay builds the host side of the controller's message relay.
func NewMessageRelay(delegations delegationReader, pairingPath string) *MessageRelay {
	return &MessageRelay{delegations: delegations, pairingPath: pairingPath, pending: make(map[string]*pendingMessage)}
}

// ControllerAccount resolves the paired controller and checks the credential when supplied.
func (m *MessageRelay) ControllerAccount(bearer string) (string, error) {
	pairing, err := mobilebridge.Load(m.pairingPath)
	if err != nil {
		return "", err
	}
	if !pairing.Enabled || pairing.AccountTokenHash == "" || !strings.HasPrefix(pairing.AccountTokenOwner, "controller:") ||
		bearer != "" && !mobilebridge.PasswordMatches(pairing.AccountTokenHash, bearer) {
		return "", nil
	}
	return pairing.AccountTokenOwner, nil
}

// Send waits for the controller's result when the sender is delegated.
func (m *MessageRelay) Send(ctx context.Context, message RelayMessage) (result RelayMessageResult, handled bool, err error) {
	owner, delegated, err := m.delegations.DelegatingController(ctx, message.WorkerID)
	if err != nil || !delegated {
		return result, false, err
	}
	current, err := m.ControllerAccount("")
	if err != nil {
		return result, true, err
	}
	if current == "" || owner != "" && owner != current {
		return result, true, apierr.Unavailable("WORKER_CONTROLLER_UNAVAILABLE", "The controller that placed this worker is not paired")
	}

	message.ID = uuid.NewString()
	entry := &pendingMessage{message: message, owner: current, result: make(chan RelayMessageResult, 1)}
	m.mu.Lock()
	if len(m.pending) >= messageRelayCapacity {
		m.mu.Unlock()
		return result, true, apierr.TooManyRequests("WORKER_MESSAGE_RELAY_BUSY", "The controller message relay is full")
	}
	m.pending[message.ID] = entry
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, messageRelayTimeout)
	defer cancel()
	select {
	case result = <-entry.result:
	case <-ctx.Done():
		m.mu.Lock()
		select {
		case result = <-entry.result:
			m.mu.Unlock()
		default:
			delete(m.pending, message.ID)
			claimed := entry.claimed
			m.mu.Unlock()
			if claimed {
				return result, true, apierr.Unavailable("WORKER_MESSAGE_RELAY_TIMEOUT", "The controller picked up the message but did not confirm delivery")
			}
			return result, true, apierr.Unavailable("WORKER_MESSAGE_RELAY_TIMEOUT", "The controller did not pick up the message")
		}
	}
	if result.Code != "" {
		return result, true, apierr.New(result.Kind, result.Code, result.Message, nil)
	}
	return result, true, nil
}

// Poll claims messages once for the controller and the workers it placed.
func (m *MessageRelay) Poll(owner string, workerIDs []domain.SessionID) RelayMessagesResponse {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := RelayMessagesResponse{Messages: []RelayMessage{}}
	for _, entry := range m.pending {
		if entry.owner == owner && !entry.claimed && slices.Contains(workerIDs, entry.message.WorkerID) {
			entry.claimed = true
			out.Messages = append(out.Messages, entry.message)
		}
	}
	return out
}

// Complete returns the controller's result to the waiting send.
func (m *MessageRelay) Complete(owner string, result RelayMessageResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry := m.pending[result.ID]; entry != nil && entry.owner == owner && entry.claimed {
		delete(m.pending, result.ID)
		entry.result <- result
	}
}

type workerMessageDeliverer interface {
	DeliverWorkerMessage(context.Context, domain.ProjectID, RelayMessage) error
}

func (s *Service) relayMessages(ctx context.Context, c *client, workers map[string]domain.RemoteWorker) {
	deliverer, ok := s.orchestrators.(workerMessageDeliverer)
	if !ok || len(workers) == 0 {
		return
	}
	ids := make([]domain.SessionID, 0, len(workers))
	for id := range workers {
		ids = append(ids, domain.SessionID(id))
	}
	connection := *c
	connection.timeout = 3 * time.Second
	var pulled RelayMessagesResponse
	if err := connection.do(ctx, http.MethodPost, messageRelayPath, nil, RelayMessagesRequest{WorkerIDs: ids}, &pulled); err != nil {
		s.log.Debug("worker hosts: pull worker messages", "error", err)
		return
	}
	var deliveries sync.WaitGroup
	for _, message := range pulled.Messages[:min(len(pulled.Messages), messageRelayCapacity)] {
		worker, owned := workers[string(message.WorkerID)]
		if !owned || message.ID == "" {
			continue
		}
		deliveries.Go(func() {
			deliveryCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			projectID := domain.ProjectID(worker.LocalProjectID)
			err := deliverer.DeliverWorkerMessage(deliveryCtx, projectID, message)
			result := RelayMessageResult{ID: message.ID, HostID: s.localHostID}
			if err != nil {
				result.Kind, result.Code, result.Message = apierr.KindInternal, "WORKER_MESSAGE_DELIVERY_FAILED", "The controller could not deliver the message"
				var apiErr *apierr.Error
				if errors.As(err, &apiErr) {
					result.Kind, result.Code, result.Message = apiErr.Kind, apiErr.Code, apiErr.Message
				}
			} else {
				result.ProjectID = projectID
			}
			if err := connection.do(ctx, http.MethodPost, messageRelayPath, nil, RelayMessagesRequest{Result: &result}, nil); err != nil {
				s.log.Debug("worker hosts: acknowledge worker message", "error", err)
			}
		})
	}
	deliveries.Wait()
}
