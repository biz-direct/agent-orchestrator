package masterchief

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// Ask bounds.
const (
	chairTurnTimeout    = 2 * time.Minute
	DefaultRequestPage  = 20
	AskPurpose          = "briefing_answer"
	chiefAuthorID       = "masterchief"
	chiefAuthorLabel    = "MasterChief"
	requestNotFoundCode = "MASTERCHIEF_REQUEST_NOT_FOUND"
)

// Request end reasons.
const (
	ReasonUncertified      = "uncertified"
	ReasonNoConsent        = "no_consent"
	ReasonConfinement      = "confinement_unconfirmed"
	ReasonInvalidAnswer    = "invalid_answer"
	ReasonProviderFailed   = "provider_failed"
	ReasonCancelled        = "cancelled"
	ReasonPaused           = "paused"
	ReasonRestarted        = "restarted"
	ReasonEvidenceFailed   = "evidence_unreadable"
	ReasonQuestionNotFound = "question_not_found"
)

// AskRequest asks MasterChief to answer one operator message in the home thread.
type AskRequest struct {
	ClientKey string
	MessageID string
}

// Ask queues an answer to an operator message once per client key and starts
// it. The answer arrives in the home thread; the request records how it ended.
func (s *Service) Ask(ctx context.Context, caller Caller, req AskRequest) (domain.MasterChiefRequest, bool, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionAsk)
	if err != nil {
		return domain.MasterChiefRequest{}, false, err
	}
	if !clientKeyPattern.MatchString(req.ClientKey) {
		return domain.MasterChiefRequest{}, false, apierr.Invalid("INVALID_CLIENT_KEY", "clientKey must be 8 to 128 letters, digits, '_', ':' or '-'", nil)
	}
	question, found, err := s.d.Store.MasterChiefMessage(ctx, req.MessageID)
	if err != nil {
		return domain.MasterChiefRequest{}, false, err
	}
	if !found || question.ThreadID != chief.HomeThreadID || question.AuthorKind != domain.MasterChiefAuthorOperator {
		return domain.MasterChiefRequest{}, false, apierr.NotFound("MASTERCHIEF_MESSAGE_NOT_FOUND", "No operator message with that id is in the home thread")
	}
	chair, _, err := s.chair(ctx)
	if err != nil {
		return domain.MasterChiefRequest{}, false, err
	}
	now := s.d.Clock()
	stored, created, err := s.d.Store.CreateMasterChiefRequest(ctx, domain.MasterChiefRequest{
		ID: uuid.NewString(), ClientKey: req.ClientKey, QuestionMessageID: question.ID, Harness: chair.Harness, Model: chair.Model, CreatedAt: now,
	})
	if err != nil {
		return domain.MasterChiefRequest{}, false, err
	}
	if !created {
		if stored.QuestionMessageID != question.ID {
			return domain.MasterChiefRequest{}, false, apierr.Conflict("MASTERCHIEF_REQUEST_KEY_REUSED", "That clientKey already asked about another message", nil)
		}
		return stored, false, nil
	}
	s.record(ctx, caller, domain.MasterChiefActionAsk, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.track(stored.ID, cancel)
	go func() {
		defer s.untrack(stored.ID)
		defer cancel()
		s.answer(runCtx, caller, chief, stored, question, chair)
	}()
	return stored, true, nil
}

// CancelRequest stops an open request. Its reservation is settled or released
// and it ends cancelled; a request that already ended is returned unchanged.
func (s *Service) CancelRequest(ctx context.Context, caller Caller, id string) (domain.MasterChiefRequest, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionAskCancel)
	if err != nil {
		return domain.MasterChiefRequest{}, err
	}
	req, found, err := s.d.Store.MasterChiefRequest(ctx, id)
	if err != nil {
		return domain.MasterChiefRequest{}, err
	}
	if !found {
		return domain.MasterChiefRequest{}, apierr.NotFound(requestNotFoundCode, "No MasterChief request with that id")
	}
	if req.State.Terminal() {
		return req, nil
	}
	if !s.cancelTracked(id) {
		if _, err := s.d.Store.FinishMasterChiefRequest(ctx, id, domain.RequestCancelled, ReasonCancelled, "", s.d.Clock()); err != nil {
			return domain.MasterChiefRequest{}, err
		}
	}
	s.record(ctx, caller, domain.MasterChiefActionAskCancel, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return s.waitTerminal(ctx, id)
}

func (s *Service) waitTerminal(ctx context.Context, id string) (domain.MasterChiefRequest, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		req, _, err := s.d.Store.MasterChiefRequest(ctx, id)
		if err != nil || req.State.Terminal() || time.Now().After(deadline) {
			return req, err
		}
		select {
		case <-ctx.Done():
			return req, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Requests lists the newest requests.
func (s *Service) Requests(ctx context.Context, caller Caller, limit int) ([]domain.MasterChiefRequest, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionThreadRead); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultRequestPage
	}
	if limit > MaxPageLimit {
		return nil, apierr.Invalid("INVALID_LIMIT", "limit is too large", nil)
	}
	return s.d.Store.MasterChiefRequests(ctx, limit)
}

func (s *Service) answer(ctx context.Context, caller Caller, chief domain.MasterChief, req domain.MasterChiefRequest, question domain.MasterChiefMessage, chair domain.MasterChiefChair) {
	finish := func(state domain.MasterChiefRequestState, reason, answerID string) {
		if ctx.Err() != nil && state != domain.RequestAnswered {
			state, reason, answerID = domain.RequestCancelled, ReasonCancelled, ""
		}
		if _, err := s.d.Store.FinishMasterChiefRequest(context.WithoutCancel(ctx), req.ID, state, reason, answerID, s.d.Clock()); err != nil {
			s.d.Logger.Warn("masterchief: finish request", "request", req.ID, "error", err)
		}
	}
	cert, err := s.certify(ctx, chair.Harness, chair.Model, false)
	if err != nil || !cert.Passed {
		_ = s.AuthorizeEgress(ctx, caller, EgressRequest{ProviderAccount: string(chair.Harness), Harness: chair.Harness})
		finish(domain.RequestRefused, ReasonUncertified, "")
		return
	}
	packet, err := s.evidencePacket(ctx)
	if err != nil {
		s.d.Logger.Warn("masterchief: build evidence", "request", req.ID, "error", err)
		finish(domain.RequestFailed, ReasonEvidenceFailed, "")
		return
	}
	if err := s.AuthorizeEgress(ctx, caller, EgressRequest{
		ProviderAccount: string(chair.Harness), Harness: chair.Harness, HarnessVersion: cert.HarnessVersion, EvidenceCount: len(packet.Items),
	}); err != nil {
		reason := ReasonUncertified
		var denied *DeniedError
		if errors.As(err, &denied) {
			reason = string(denied.Reason)
		}
		finish(domain.RequestRefused, reason, "")
		return
	}
	reservation, _, err := s.Admit(ctx, caller, AdmitRequest{RequestKey: "ask:" + req.ID, Purpose: AskPurpose, Units: 1})
	if err != nil {
		finish(domain.RequestRefused, heldReason(err), "")
		return
	}
	if _, err := s.d.Store.StartMasterChiefRequest(ctx, req.ID, reservation.ID, cert.HarnessVersion, len(packet.Items), s.d.Clock()); err != nil {
		_ = s.ReleaseWork(context.WithoutCancel(ctx), reservation.ID, ReasonCancelled)
		finish(domain.RequestFailed, ReasonProviderFailed, "")
		return
	}
	if err := s.BeginWork(ctx, reservation.ID); err != nil {
		_ = s.ReleaseWork(context.WithoutCancel(ctx), reservation.ID, ReasonPaused)
		finish(domain.RequestRefused, heldReason(err), "")
		return
	}
	setup, _, _ := s.d.Store.MasterChiefSetup(ctx)
	turnCtx, cancel := context.WithTimeout(ctx, chairTurnTimeout)
	result, turnErr := s.d.Chair.RunConfinedTurn(turnCtx, ports.ConfinedTurnRequest{
		Harness: chair.Harness, Model: chair.Model, SystemPrompt: chairInstructions, Prompt: chairPrompt(question.Text, setup.Goals, packet),
	})
	cancel()
	if err := s.SettleWork(context.WithoutCancel(ctx), reservation.ID, usageOf(result.Usage), settleReason(turnErr)); err != nil {
		s.d.Logger.Warn("masterchief: settle work", "request", req.ID, "error", err)
	}
	switch {
	case errors.Is(turnErr, ports.ErrChatConfinementUnconfirmed):
		s.d.Logger.Warn("masterchief: provider did not confirm a tool-free turn; answer discarded", "request", req.ID,
			"observed", result.Report.Observed, "tools", len(result.Report.Tools), "servers", len(result.Report.MCPServers))
		finish(domain.RequestFailed, ReasonConfinement, "")
		return
	case turnErr != nil:
		s.d.Logger.Warn("masterchief: chair turn failed", "request", req.ID, "error", turnErr)
		finish(domain.RequestFailed, ReasonProviderFailed, "")
		return
	}
	claims, err := parseAnswer(result.Text, packet)
	if err != nil {
		s.d.Logger.Warn("masterchief: answer refused", "request", req.ID, "error", err)
		finish(domain.RequestFailed, ReasonInvalidAnswer, "")
		return
	}
	current, found, err := s.d.Store.MasterChief(ctx)
	if err != nil || !found || !current.Active || current.Epoch != chief.Epoch {
		finish(domain.RequestCancelled, ReasonPaused, "")
		return
	}
	encoded, _ := json.Marshal(claims)
	msg, _, err := s.d.Store.AppendMasterChiefMessage(context.WithoutCancel(ctx), domain.MasterChiefMessage{
		ID: uuid.NewString(), ThreadID: chief.HomeThreadID, AuthorKind: domain.MasterChiefAuthorChief, AuthorID: chiefAuthorID,
		AuthorLabel: chiefAuthorLabel, ClientKey: "answer:" + req.ID, ReplyToID: question.ID, Channel: "masterchief",
		Text: renderClaims(claims), ClaimsJSON: string(encoded), CreatedAt: s.d.Clock(),
	})
	if err != nil {
		s.d.Logger.Warn("masterchief: save answer", "request", req.ID, "error", err)
		finish(domain.RequestFailed, ReasonProviderFailed, "")
		return
	}
	finish(domain.RequestAnswered, "", msg.ID)
}

func heldReason(err error) string {
	var held *HeldError
	if errors.As(err, &held) {
		return string(held.Reason)
	}
	var denied *DeniedError
	if errors.As(err, &denied) {
		return string(denied.Reason)
	}
	return ReasonProviderFailed
}

func settleReason(err error) string {
	switch {
	case err == nil:
		return "answered"
	case errors.Is(err, context.Canceled):
		return ReasonCancelled
	case errors.Is(err, ports.ErrChatConfinementUnconfirmed):
		return ReasonConfinement
	}
	return ReasonProviderFailed
}

// usageOf keeps provider counts only when they are real: a cancelled Claude
// turn reports zero, which is unknown, not free.
func usageOf(u *ports.ChatUsage) Usage {
	if u == nil || (u.InputTokens == 0 && u.OutputTokens == 0) {
		return Usage{}
	}
	input, output := u.InputTokens, u.OutputTokens
	return Usage{InputTokens: &input, OutputTokens: &output}
}

func (s *Service) track(id string, cancel context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running[id] = cancel
}

func (s *Service) untrack(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, id)
}

func (s *Service) cancelTracked(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cancel, ok := s.running[id]
	if ok {
		cancel()
	}
	return ok
}

func (s *Service) cancelAllRequests() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cancel := range s.running {
		cancel()
	}
}
