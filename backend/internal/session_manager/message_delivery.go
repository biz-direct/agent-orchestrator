package sessionmanager

import (
	"context"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type terminalPromptReader interface {
	LatestTerminalTurnRequest(context.Context, domain.SessionID, domain.AgentHarness) (int64, string, error)
}

type terminalPromptBaseline struct {
	id   int64
	text string
	err  error
}

func (m *Manager) confirmPiPrompt(ctx context.Context, target domain.SessionRecord, deliveryID, message string, baseline terminalPromptBaseline) error {
	launchID := target.Metadata.RuntimeLaunchID
	if launchID == "" {
		return ErrDeliveryUnconfirmed
	}
	receipts, hasReceipts := m.store.(semanticDeliveryStore)
	history, hasHistory := m.store.(terminalPromptReader)
	if deliveryID != "" && !hasReceipts || deliveryID == "" && !hasHistory {
		return ErrDeliveryUnconfirmed
	}
	if baseline.err != nil {
		return errors.Join(ErrDeliveryUnconfirmed, baseline.err)
	}
	var want string
	if deliveryID == "" {
		want = strings.TrimSpace(domain.CapMultiline(message, domain.MaxTerminalTurnTextBytes))
	}
	ctx, cancel := context.WithTimeout(ctx, m.sendConfirm.attemptDeadline*time.Duration(m.sendConfirm.maxAttempts))
	defer cancel()
	ticker := time.NewTicker(m.sendConfirm.pollInterval)
	defer ticker.Stop()
	for {
		if deliveryID != "" {
			accepted, err := receipts.SemanticDeliveryAccepted(ctx, target.ID, launchID, deliveryID)
			if err != nil {
				return errors.Join(ErrDeliveryUnconfirmed, err)
			}
			if accepted {
				return nil
			}
		}
		current, found, err := m.store.GetSession(ctx, target.ID)
		if err != nil {
			return errors.Join(ErrDeliveryUnconfirmed, err)
		}
		if !found || current.IsTerminated || current.Activity.State == domain.ActivityExited ||
			current.Metadata.RuntimeLaunchID != launchID {
			return ErrDeliveryUnconfirmed
		}
		if deliveryID == "" {
			id, text, err := history.LatestTerminalTurnRequest(ctx, target.ID, target.Harness)
			if err != nil {
				return errors.Join(ErrDeliveryUnconfirmed, err)
			}
			if id > baseline.id && text == want {
				return nil
			}
			if id != 0 && id == baseline.id {
				if appended, ok := strings.CutPrefix(text, baseline.text+"\n\n"); ok && appended == want {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ErrDeliveryUnconfirmed
		case <-ticker.C:
		}
	}
}

const (
	messageDeliveryReadyPoll     = 150 * time.Millisecond
	messageDeliveryReadySettle   = 750 * time.Millisecond
	messageDeliveryReadyFallback = 5 * time.Second
	messageDeliveryReadyLines    = 80
)

// WaitForMessageDeliveryReady blocks until a session can safely accept an
// injected message. Runtime startup only proves that the process exists; a TUI
// can still be initializing and silently discard an otherwise-successful paste.
func (m *Manager) WaitForMessageDeliveryReady(ctx context.Context, id domain.SessionID) error {
	rec, ok, err := m.store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	if rec.IsTerminated {
		return ErrTerminated
	}
	if rec.Activity.State == domain.ActivityExited {
		return ErrAgentExited
	}

	mode := domain.NormalizeSessionMode(rec.Mode)
	var detector ports.TerminalActivityDetector
	var emptyComposerDetector ports.EmptyComposerDetector
	emptyComposerReadyWhileWaiting := false
	var handle ports.RuntimeHandle
	requireFirstSignal := false
	requireViewport := false
	if mode == domain.SessionModeTUI {
		if rec.Metadata.RuntimeHandleID == "" {
			return ErrIncompleteHandle
		}
		agent, found := m.agents.Agent(rec.Harness)
		if !found {
			return errors.Errorf("%w: %s", ErrUnknownHarness, rec.Harness)
		}
		detector, _ = agent.(ports.TerminalActivityDetector)
		_, requireViewport = agent.(ports.TerminalMessageInputGuard)
		emptyComposerDetector, _ = agent.(ports.EmptyComposerDetector)
		if readiness, ok := agent.(ports.WaitingInputComposerReadiness); ok {
			emptyComposerReadyWhileWaiting = readiness.EmptyComposerProvesWaitingInputReady()
		}
		signaler, signalsReadiness := agent.(ports.StartupInputReadinessSignaler)
		requireFirstSignal = signalsReadiness && signaler.FirstSignalProvesInputReady()
		handle = runtimeHandle(rec.Metadata)
	}

	startedAt := time.Now()
	idleSince := time.Time{}
	ticker := time.NewTicker(messageDeliveryReadyPoll)
	defer ticker.Stop()

	for {
		rec, ok, err = m.store.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		if rec.IsTerminated {
			return ErrTerminated
		}
		if rec.Activity.State == domain.ActivityExited {
			return ErrAgentExited
		}

		ready := rec.Activity.State == domain.ActivityIdle
		if mode == domain.SessionModeTUI {
			if detector != nil {
				ready = false
				var output string
				var outputErr error
				if requireViewport {
					if reader, available := m.runtime.(ports.StyledTerminalOutputReader); available {
						output, outputErr = reader.GetStyledOutput(ctx, handle, messageDeliveryReadyLines)
					} else {
						outputErr = ports.ErrStyledTerminalOutputUnavailable
					}
				} else {
					output, outputErr = m.terminalActivityOutput(ctx, detector, handle, messageDeliveryReadyLines)
				}
				if outputErr == nil {
					state, authoritative := detector.DetectTerminalActivity(output)
					ready = authoritative && state == domain.ActivityIdle
					if !authoritative &&
						(rec.Activity.State == domain.ActivityIdle ||
							rec.Activity.State == domain.ActivityWaitingInput && emptyComposerReadyWhileWaiting) &&
						emptyComposerDetector != nil {
						ready = emptyComposerDetector.ComposerIsEmpty(output)
					}
				}
			} else {
				// MarkSpawned records idle before the TUI is necessarily ready.
				// Capability-declaring adapters require their first startup-ready
				// hook. Hookless adapters retain the bounded degraded fallback that
				// existed before the startup input gate.
				if requireFirstSignal {
					ready = ready && !rec.FirstSignalAt.IsZero()
				} else {
					ready = false
				}
				if !requireFirstSignal && rec.Activity.State == domain.ActivityIdle && time.Since(startedAt) >= messageDeliveryReadyFallback {
					m.logger.Warn("message delivery readiness timed out; falling back while session is idle",
						"sessionID", id,
						"timeout", messageDeliveryReadyFallback.String(),
					)
					return nil
				}
			}
		}

		if ready {
			if idleSince.IsZero() {
				idleSince = time.Now()
			} else if time.Since(idleSince) >= messageDeliveryReadySettle {
				return nil
			}
		} else {
			idleSince = time.Time{}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
