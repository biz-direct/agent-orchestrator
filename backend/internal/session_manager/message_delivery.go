package sessionmanager

import (
	"context"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionguard"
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

type terminalDeliveryKey struct {
	session domain.SessionID
	launch  string
	id      string
}

func (m *Manager) terminalDeliveryInspector(harness domain.AgentHarness) ports.TerminalDeliveryInspector {
	if m.agents == nil || harness != domain.HarnessCodex && harness != domain.HarnessClaudeCode {
		return nil
	}
	agent, _ := m.agents.Agent(harness)
	inspector, _ := agent.(ports.TerminalDeliveryInspector)
	return inspector
}

func terminalCommand(message string) bool {
	text := strings.TrimSpace(message)
	return strings.HasPrefix(text, "/") || strings.HasPrefix(text, "!")
}

func sameTerminalLaunch(current, target domain.SessionRecord) bool {
	return !current.IsTerminated && current.Activity.State != domain.ActivityExited &&
		domain.NormalizeSessionMode(current.Mode) == domain.SessionModeTUI &&
		current.Harness == target.Harness && current.Metadata.RuntimeHandleID == target.Metadata.RuntimeHandleID &&
		current.Metadata.RuntimeLaunchID == target.Metadata.RuntimeLaunchID
}

func (m *Manager) deliverConfirmedTerminal(ctx context.Context, target domain.SessionRecord, message, deliveryID, clientID string, options ports.MessageDeliveryOptions, requireHook bool) error {
	id := target.ID
	launch := target.Metadata.RuntimeLaunchID
	receipts, hasReceipts := m.store.(semanticDeliveryStore)
	history, hasHistory := m.store.(terminalPromptReader)
	if launch == "" || (deliveryID != "" && !hasReceipts) || (deliveryID == "" && !hasHistory) {
		return errors.Errorf("send %s: terminal submission confirmation is unavailable", id)
	}
	var baseline terminalPromptBaseline
	want := strings.TrimSpace(domain.CapMultiline(message, domain.MaxTerminalTurnTextBytes))
	accepted := func(ctx context.Context) (bool, error) {
		if deliveryID != "" {
			return receipts.SemanticDeliveryAccepted(ctx, id, launch, deliveryID)
		}
		turnID, text, err := history.LatestTerminalTurnRequest(ctx, id, target.Harness)
		appended, merged := strings.CutPrefix(text, baseline.text+"\n\n")
		return turnID > baseline.id && text == want || turnID != 0 && turnID == baseline.id && merged && appended == want, err
	}
	var key terminalDeliveryKey
	if clientID != "" {
		key = terminalDeliveryKey{session: id, launch: launch, id: clientID}
	} else if _, report := domain.ReportDeliveryID(message); report {
		key = terminalDeliveryKey{session: id, launch: launch, id: deliveryID}
	}
	inputBaseline := time.Now()
	check := m.composerBusyCheck()
	var refused error
	var alreadyAccepted, previouslyQueued, reserved bool
	ctx = ports.WithTerminalFollowUp(ctx)
	outcome, err := m.messenger.DeliverWithComposerCheck(ctx, id, message, func(ctx context.Context, current domain.SessionRecord) (bool, func()) {
		if !sameTerminalLaunch(current, target) {
			refused = ErrOperationInProgress
			return true, nil
		}
		if deliveryID != "" {
			alreadyAccepted, refused = accepted(ctx)
			if alreadyAccepted || refused != nil {
				return true, nil
			}
		}
		if key.id != "" && m.terminalDeliveryAttempted(key, false) {
			surface := m.terminalDeliverySurface(ctx, current, message)
			if deliveryID != "" && terminalQueueConfirmed(target.Harness, surface) && !requireHook {
				alreadyAccepted = true
				if options.Queued != nil {
					*options.Queued = true
				}
			} else {
				refused = ErrDeliveryUnconfirmed
			}
			return true, nil
		}
		busy, release := check(ctx, current)
		if busy {
			return true, release
		}
		surface := m.terminalDeliverySurface(ctx, current, message)
		if terminalDeliveryDecision(surface) {
			refused = ErrAwaitingDecision
			return true, release
		}
		previouslyQueued = surface.Queued
		if deliveryID != "" && surface.Queued {
			if requireHook || !terminalQueueConfirmed(target.Harness, surface) {
				refused = ErrDeliveryUnconfirmed
			} else {
				alreadyAccepted = true
				if options.Queued != nil {
					*options.Queued = true
				}
			}
			return true, release
		}
		if deliveryID == "" {
			baseline.id, baseline.text, refused = history.LatestTerminalTurnRequest(ctx, id, current.Harness)
			if refused != nil {
				return true, release
			}
		}
		if ctx.Err() == nil && key.id != "" {
			if m.terminalDeliveryAttempted(key, true) {
				refused = ErrDeliveryUnconfirmed
				return true, release
			}
			reserved = true
		}
		return false, release
	}, nil)
	if reserved && (outcome != sessionguard.Sent || errors.Is(err, ErrAwaitingDecision)) {
		m.terminalDeliveryMu.Lock()
		delete(m.terminalDeliveries, key)
		m.terminalDeliveryMu.Unlock()
	}
	if alreadyAccepted {
		return nil
	}
	if refused != nil {
		return errors.Errorf("send %s: %w", id, refused)
	}
	if err != nil && (outcome != sessionguard.Sent || errors.Is(err, ErrAwaitingDecision)) {
		return errors.Errorf("send %s: %w", id, err)
	}
	if err := terminalSendOutcome(outcome); err != nil {
		return errors.Errorf("send %s: %w", id, err)
	}
	if options.SenderSessionID != "" && (clientID == "" || options.ClientMessageID != "") {
		if recorder, ok := m.store.(ports.SessionInteractionRecorder); ok {
			if recordErr := recorder.RecordSessionInteraction(context.WithoutCancel(ctx), id, options.SenderSessionID, options.InteractionAt); recordErr != nil {
				m.logger.Warn("send: record terminal interaction", "sessionID", id, "error", recordErr)
			}
		}
	}
	if confirmErr := m.confirmTerminalPrompt(ctx, target, message, inputBaseline, requireHook || previouslyQueued, accepted, options.Queued); confirmErr != nil {
		return errors.Errorf("send %s: %w", id, errors.Join(confirmErr, err))
	}
	return nil
}

func (m *Manager) terminalDeliveryAttempted(key terminalDeliveryKey, reserve bool) bool {
	m.terminalDeliveryMu.Lock()
	defer m.terminalDeliveryMu.Unlock()
	now := time.Now()
	for k, at := range m.terminalDeliveries {
		if now.Sub(at) >= time.Hour || k.session == key.session && k.launch != key.launch {
			delete(m.terminalDeliveries, k)
		}
	}
	if _, found := m.terminalDeliveries[key]; found {
		return true
	}
	if reserve {
		if m.terminalDeliveries == nil {
			m.terminalDeliveries = make(map[terminalDeliveryKey]time.Time)
		}
		m.terminalDeliveries[key] = now
	}
	return false
}

func (m *Manager) terminalDeliverySurface(ctx context.Context, rec domain.SessionRecord, message string) ports.TerminalDeliveryObservation {
	inspector := m.terminalDeliveryInspector(rec.Harness)
	if inspector == nil {
		return ports.TerminalDeliveryObservation{}
	}
	var screen string
	var err error
	switch reader := m.runtime.(type) {
	case ports.StyledTerminalViewportReader:
		screen, err = reader.GetStyledViewport(ctx, runtimeHandle(rec.Metadata), sendComposerProbeLines)
	case ports.StyledTerminalOutputReader:
		screen, err = reader.GetStyledOutput(ctx, runtimeHandle(rec.Metadata), sendComposerProbeLines)
	default:
		return ports.TerminalDeliveryObservation{}
	}
	if err != nil {
		return ports.TerminalDeliveryObservation{}
	}
	return inspector.InspectTerminalDelivery(screen, message)
}

func terminalDeliveryDecision(surface ports.TerminalDeliveryObservation) bool {
	return surface.Work == ports.TerminalSurfaceWorkBlocked || surface.Work == ports.TerminalSurfaceWorkWaitingInput
}

func terminalQueueConfirmed(harness domain.AgentHarness, surface ports.TerminalDeliveryObservation) bool {
	return surface.Queued && !terminalDeliveryDecision(surface) &&
		(harness != domain.HarnessCodex || surface.Work == ports.TerminalSurfaceWorkActive)
}

func (m *Manager) confirmTerminalPrompt(ctx context.Context, target domain.SessionRecord, message string, inputBaseline time.Time, requireHook bool, accepted func(context.Context) (bool, error), queued *bool) error {
	ctx, cancel := context.WithTimeout(ctx, m.sendConfirm.attemptDeadline*time.Duration(m.sendConfirm.maxAttempts))
	defer cancel()
	ticker := time.NewTicker(m.sendConfirm.pollInterval)
	defer ticker.Stop()
	retryAt := time.Now().Add(m.sendConfirm.attemptDeadline)
	attempts := 1
	for {
		ok, err := accepted(ctx)
		if err != nil || ok {
			if err != nil {
				return errors.Join(ErrDeliveryUnconfirmed, err)
			}
			return nil
		}
		current, found, err := m.store.GetSession(ctx, target.ID)
		if err != nil || !found || !sameTerminalLaunch(current, target) {
			return errors.Join(ErrDeliveryUnconfirmed, err)
		}
		surface := m.terminalDeliverySurface(ctx, current, message)
		if !requireHook && terminalQueueConfirmed(target.Harness, surface) {
			if queued != nil {
				*queued = true
			}
			return nil
		}
		if surface.Draft && !terminalDeliveryDecision(surface) && attempts < m.sendConfirm.maxAttempts && !time.Now().Before(retryAt) {
			attempts++
			retryAt = time.Now().Add(m.sendConfirm.attemptDeadline)
			_, err := m.messenger.DeliverWithComposerCheck(ctx, target.ID, "", func(ctx context.Context, current domain.SessionRecord) (bool, func()) {
				if !sameTerminalLaunch(current, target) {
					return true, nil
				}
				inputAt, release := m.fenceTerminalInput(current)
				if release == nil {
					inputAt = m.lastTerminalInputAt(current)
				}
				proof := m.terminalDeliverySurface(ctx, current, message)
				latest, found, err := m.store.GetSession(ctx, target.ID)
				confirmed, receiptErr := accepted(ctx)
				return inputAt.After(inputBaseline) || !proof.Draft || proof.Queued || terminalDeliveryDecision(proof) ||
					err != nil || !found || !sameTerminalLaunch(latest, target) || latest.Activity.State == domain.ActivityBlocked ||
					receiptErr != nil || confirmed, release
			}, nil)
			if err != nil {
				return errors.Join(ErrDeliveryUnconfirmed, err)
			}
		}
		select {
		case <-ctx.Done():
			return ErrDeliveryUnconfirmed
		case <-ticker.C:
		}
	}
}

func terminalSendOutcome(outcome sessionguard.Outcome) error {
	switch outcome {
	case sessionguard.Sent:
		return nil
	case sessionguard.SuppressedComposerBusy:
		return ErrComposerBusy
	case sessionguard.SuppressedNotFound:
		return ErrNotFound
	case sessionguard.SuppressedTerminated:
		return ErrTerminated
	case sessionguard.SuppressedExited:
		return ErrAgentExited
	case sessionguard.SuppressedAwaitingUser:
		return ErrAwaitingDecision
	case sessionguard.SuppressedStartupPending:
		return ErrStartupPending
	default:
		return ErrOperationInProgress
	}
}
