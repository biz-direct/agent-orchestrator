package masterchief

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// Consultation bounds: a round of two minutes and 45 seconds for each answer.
const (
	DefaultRoundTimeout  = 2 * time.Minute
	DefaultAnswerTimeout = 45 * time.Second
	DefaultRetryAfter    = 2 * time.Second
	MaxConsultTargets    = 5
	MaxConsultAttempts   = 2
	ConsultPurpose       = "consultation"
	consultTick          = 200 * time.Millisecond
	consultNotFoundCode  = "MASTERCHIEF_CONSULTATION_NOT_FOUND"
	consultChannel       = "consultation"
	consultVia           = "confined_copy"
)

// Consultation target reasons.
const (
	ReasonBusy           = "busy"
	ReasonUnsupported    = "unsupported_consultation"
	ReasonNoAnswer       = "no_answer"
	ReasonAskedCancelled = "cancelled_after_asking"
	ReasonRoundEnded     = "round_ended"
	ReasonAnswerTimedOut = "answer_timed_out"
	ReasonCapacityHeld   = "capacity_held"
	ReasonAnswerUnsaved  = "answer_unsaved"
	ReasonRecordedOnly   = "recorded_only"
	ReasonAttemptsSpent  = "attempts_spent"
)

const consultInstructions = "The operator is asking your project a question through MasterChief. Answer from what this conversation already holds. " +
	"You cannot use any tool and nothing you write is carried out: answer in plain text only. If you do not know, say so."

// Consulter answers a question from a confined copy of a live orchestrator's
// conversation; the orchestrator itself is never sent to or woken.
type Consulter interface {
	ConsultFork(ctx context.Context, req ports.ConsultRequest) (ports.ChatConsultation, error)
}

// PrepareConsultation names the projects one operator message would be asked.
type PrepareConsultation struct {
	ClientKey  string
	MessageID  string
	ProjectIDs []domain.ProjectID
	Recorded   bool
}

// ConfirmConsultation opens a prepared consultation exactly as it was shown.
type ConfirmConsultation struct {
	ExpectedVersion int64
	PayloadHash     string
	RecordedOnly    bool
}

// ConsultationStaleError refuses a confirm for a consultation that changed
// or ended since it was shown.
type ConsultationStaleError struct {
	Consultation domain.MasterChiefConsultation
}

func (e *ConsultationStaleError) Error() string {
	return fmt.Sprintf("masterchief consultation %s is %s", e.Consultation.ID, e.Consultation.State)
}

// PrepareConsultation records the recipients and the exact question for
// review. Nothing is sent until ConfirmConsultation.
func (s *Service) PrepareConsultation(ctx context.Context, caller Caller, req PrepareConsultation) (domain.MasterChiefConsultation, bool, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionConsult)
	if err != nil {
		return domain.MasterChiefConsultation{}, false, err
	}
	if !clientKeyPattern.MatchString(req.ClientKey) {
		return domain.MasterChiefConsultation{}, false, apierr.Invalid("INVALID_CLIENT_KEY", "clientKey must be 8 to 128 letters, digits, '_', ':' or '-'", nil)
	}
	question, found, err := s.d.Store.MasterChiefMessage(ctx, req.MessageID)
	if err != nil {
		return domain.MasterChiefConsultation{}, false, err
	}
	if !found || question.ThreadID != chief.HomeThreadID || question.AuthorKind != domain.MasterChiefAuthorOperator {
		return domain.MasterChiefConsultation{}, false, apierr.NotFound("MASTERCHIEF_MESSAGE_NOT_FOUND", "No operator message with that id is in the home thread")
	}
	if existing, found, err := s.d.Store.MasterChiefConsultationByClientKey(ctx, req.ClientKey); err != nil {
		return domain.MasterChiefConsultation{}, false, err
	} else if found {
		if existing.QuestionMessageID != question.ID {
			return domain.MasterChiefConsultation{}, false, apierr.Conflict("MASTERCHIEF_CONSULTATION_KEY_REUSED", "That clientKey already asked about another message", nil)
		}
		return existing, false, nil
	}
	ids, err := s.consultTargets(ctx, question.Text, req.ProjectIDs)
	if err != nil {
		return domain.MasterChiefConsultation{}, false, err
	}
	now := s.d.Clock()
	c := domain.MasterChiefConsultation{
		ID: uuid.NewString(), ClientKey: req.ClientKey, QuestionMessageID: question.ID, Recorded: req.Recorded,
		State: domain.ConsultationPrepared, Epoch: chief.Epoch, ExpiresAt: now.Add(IntentLifetime), CreatedAt: now,
	}
	for _, id := range ids {
		item, err := s.projectAvailability(ctx, id)
		if err != nil {
			return domain.MasterChiefConsultation{}, false, err
		}
		c.Targets = append(c.Targets, newTarget(item, req.Recorded))
	}
	c.PayloadHash = consultationHash(c, question)
	return s.d.Store.CreateMasterChiefConsultation(ctx, c)
}

// consultTargets is the operator's explicit selection, or every project the
// question names with an @mention. There is no implicit recipient.
func (s *Service) consultTargets(ctx context.Context, text string, selected []domain.ProjectID) ([]domain.ProjectID, error) {
	projects, err := s.d.Store.ListProjects(ctx)
	if err != nil {
		return nil, errors.Errorf("list projects: %w", err)
	}
	known := map[domain.ProjectID]bool{}
	for _, p := range projects {
		known[domain.ProjectID(p.ID)] = true
	}
	seen := map[domain.ProjectID]bool{}
	var ids []domain.ProjectID
	for _, id := range selected {
		if !known[id] {
			return nil, apierr.NotFound("PROJECT_NOT_FOUND", "No project with that id")
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(selected) == 0 {
		mentioned := map[string]bool{}
		for _, m := range mentionPattern.FindAllStringSubmatch(text, -1) {
			mentioned[strings.ToLower(strings.TrimRight(m[1], "._-"))] = true
		}
		var candidates []Candidate
		for _, p := range projects {
			name := projectName(p)
			candidates = append(candidates, Candidate{ProjectID: domain.ProjectID(p.ID), ProjectName: name})
			if mentioned[strings.ToLower(p.ID)] || mentioned[strings.ToLower(name)] {
				ids = append(ids, domain.ProjectID(p.ID))
			}
		}
		if len(ids) == 0 {
			sort.Slice(candidates, func(i, j int) bool { return candidates[i].ProjectID < candidates[j].ProjectID })
			return nil, &AmbiguousError{Candidates: candidates}
		}
	}
	if len(ids) > MaxConsultTargets {
		return nil, apierr.Invalid("TOO_MANY_PROJECTS", fmt.Sprintf("Ask at most %d projects at once", MaxConsultTargets), nil)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

func newTarget(item domain.ProjectAvailability, recorded bool) domain.MasterChiefConsultTarget {
	t := domain.MasterChiefConsultTarget{
		ID: uuid.NewString(), ProjectID: item.ProjectID, ProjectName: item.ProjectName,
		Availability: item.Availability, AvailabilityReason: item.Reason, ObservedAt: item.ObservedAt,
	}
	if o := item.Orchestrator; o != nil {
		t.SessionID, t.Generation, t.Harness = o.SessionID, o.Generation, o.Harness
		t.ProviderConversationID, t.AnchorTurnID = o.ProviderConversationID, o.LatestFinishedProviderTurnID
	}
	switch {
	case recorded:
		t.State, t.Reason = domain.TargetRecorded, ReasonRecordedOnly
	case item.Orchestrator == nil || item.Availability == domain.OrchestratorAbsent ||
		item.Availability == domain.OrchestratorStopped || item.Availability == domain.OrchestratorUncertain:
		t.State, t.Reason = domain.TargetUnavailable, string(item.Availability)
	case item.Availability == domain.OrchestratorUnsupported || t.Harness != CertifiedHarness || t.ProviderConversationID == "":
		t.State, t.Reason = domain.TargetUnsupported, ReasonUnsupported
	case item.Availability == domain.OrchestratorCold:
		t.State, t.Reason = domain.TargetHeld, ReasonWakeRequired
	case item.Availability == domain.OrchestratorBusy:
		t.State, t.Reason = domain.TargetHeld, ReasonBusy
	default:
		t.State = domain.TargetPrepared
	}
	return t
}

func consultationHash(c domain.MasterChiefConsultation, question domain.MasterChiefMessage) string {
	parts := make([]string, 0, 4+4*len(c.Targets))
	parts = append(parts, question.ID, question.Text, strconv.FormatBool(c.Recorded), c.ExpiresAt.UTC().Format(time.RFC3339Nano))
	for _, t := range c.Targets {
		parts = append(parts, string(t.ProjectID), string(t.SessionID), t.Generation, string(t.State))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// ConfirmConsultation opens a consultation at the shown version and payload
// and starts asking its eligible targets. A replayed confirm returns the
// consultation as it now is.
func (s *Service) ConfirmConsultation(ctx context.Context, caller Caller, id string, req ConfirmConsultation) (domain.MasterChiefConsultation, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionConsult)
	if err != nil {
		return domain.MasterChiefConsultation{}, err
	}
	c, err := s.consultation(ctx, id)
	if err != nil {
		return domain.MasterChiefConsultation{}, err
	}
	if c.PayloadHash != req.PayloadHash {
		return domain.MasterChiefConsultation{}, &ConsultationStaleError{Consultation: c}
	}
	if c.State != domain.ConsultationPrepared {
		if c.ConfirmedAt == nil {
			return domain.MasterChiefConsultation{}, &ConsultationStaleError{Consultation: c}
		}
		return c, nil
	}
	now := s.d.Clock()
	switch {
	case !now.Before(c.ExpiresAt):
		_, _ = s.d.Store.ClosePreparedMasterChiefConsultation(ctx, id, domain.ConsultationExpired, ReasonExpired, now)
	case c.Epoch != chief.Epoch:
		_, _ = s.d.Store.ClosePreparedMasterChiefConsultation(ctx, id, domain.ConsultationExpired, string(domain.MasterChiefReasonPaused), now)
	default:
		won, err := s.d.Store.ConfirmMasterChiefConsultation(ctx, id, req.ExpectedVersion, req.PayloadHash, req.RecordedOnly, now.Add(s.roundTimeout()), now)
		if err != nil {
			return domain.MasterChiefConsultation{}, err
		}
		if won {
			s.record(ctx, caller, domain.MasterChiefActionConsult, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
			s.startConsultation(id, caller)
		}
	}
	c, err = s.consultation(ctx, id)
	if err != nil {
		return domain.MasterChiefConsultation{}, err
	}
	if c.ConfirmedAt == nil {
		return domain.MasterChiefConsultation{}, &ConsultationStaleError{Consultation: c}
	}
	return c, nil
}

func (s *Service) roundTimeout() time.Duration {
	if s.d.RoundTimeout > 0 {
		return s.d.RoundTimeout
	}
	return DefaultRoundTimeout
}

func (s *Service) retryTicks() int {
	wait := DefaultRetryAfter
	if s.d.RetryAfter > 0 {
		wait = s.d.RetryAfter
	}
	return max(int(wait/consultTick), 1)
}

func (s *Service) answerTimeout() time.Duration {
	if s.d.AnswerTimeout > 0 {
		return s.d.AnswerTimeout
	}
	return DefaultAnswerTimeout
}

func consultKey(id string) string { return "consult:" + id }

// startConsultation runs one dispatcher per open consultation in this daemon.
func (s *Service) startConsultation(id string, caller Caller) {
	runCtx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if _, running := s.running[consultKey(id)]; running {
		s.mu.Unlock()
		cancel()
		return
	}
	s.running[consultKey(id)] = cancel
	s.mu.Unlock()
	go func() {
		defer s.untrack(consultKey(id))
		defer cancel()
		s.dispatch(runCtx, id, caller)
	}()
}

// dispatch moves every target of one consultation until all have settled or
// the round's deadline passed, then saves the summary once. A target still
// being asked when the round ends may answer later, marked late.
func (s *Service) dispatch(ctx context.Context, id string, caller Caller) {
	store := context.WithoutCancel(ctx)
	ticker := time.NewTicker(consultTick)
	defer ticker.Stop()
	running := map[string]bool{}
	resting := map[string]int{}
	done := make(chan askOutcome, MaxConsultTargets)
	for {
		c, found, err := s.d.Store.MasterChiefConsultation(store, id)
		if err != nil || !found {
			return
		}
		if c.State != domain.ConsultationOpen {
			for len(running) > 0 {
				delete(running, (<-done).targetID)
			}
			s.summarize(store, id)
			return
		}
		now := s.d.Clock()
		chief, _, chiefErr := s.d.Store.MasterChief(store)
		if ctx.Err() != nil || chiefErr != nil || !chief.Active || chief.Epoch != c.Epoch {
			_, _ = s.d.Store.CancelMasterChiefConsultation(store, id, string(domain.MasterChiefReasonPaused), now)
			continue
		}
		roundOver := c.DeadlineAt != nil && !now.Before(*c.DeadlineAt)
		for _, t := range c.Targets {
			switch {
			case running[t.ID]:
				if roundOver && t.State == domain.TargetSubmitted {
					_, _ = s.d.Store.TimeOutMasterChiefConsultTarget(store, t.ID, ReasonRoundEnded, now)
				}
			case t.State != domain.TargetPrepared && t.State != domain.TargetHeld:
			case roundOver:
				reason := t.Reason
				if reason == "" {
					reason = ReasonRoundEnded
				}
				s.endTarget(store, t, domain.TargetUnanswered, reason)
			case resting[t.ID] > 0:
			case s.claim(ctx, t):
				running[t.ID] = true
				go func(t domain.MasterChiefConsultTarget) {
					outcome := askOutcome{targetID: t.ID}
					defer func() { done <- outcome }()
					outcome.rest = s.ask(ctx, caller, c, t)
				}(t)
			}
		}
		if allSettled(c) && (len(running) == 0 || roundOver) {
			s.summarize(store, id)
		}
		select {
		case <-ctx.Done():
		case finished := <-done:
			delete(running, finished.targetID)
			if finished.rest {
				resting[finished.targetID] = s.retryTicks()
			}
		case <-ticker.C:
			for targetID := range resting {
				resting[targetID]--
				if resting[targetID] <= 0 {
					delete(resting, targetID)
				}
			}
		}
	}
}

type askOutcome struct {
	targetID string
	rest     bool
}

func allSettled(c domain.MasterChiefConsultation) bool {
	for _, t := range c.Targets {
		if !t.State.Settled() {
			return false
		}
	}
	return true
}

// claim rechecks a waiting target at the last point before asking it. A
// replaced or vanished orchestrator fails the target; a cold or busy one keeps
// waiting with its reason and is never woken or interrupted.
func (s *Service) claim(ctx context.Context, t domain.MasterChiefConsultTarget) bool {
	item, err := s.projectAvailability(ctx, t.ProjectID)
	if err != nil {
		return false
	}
	o := item.Orchestrator
	if o == nil || o.SessionID != t.SessionID || o.Generation != t.Generation || o.ProviderConversationID != t.ProviderConversationID {
		s.endTarget(ctx, t, domain.TargetFailed, ReasonTargetChanged)
		return false
	}
	switch item.Availability {
	case domain.OrchestratorAvailable:
	case domain.OrchestratorBusy:
		s.hold(ctx, t, ReasonBusy)
		return false
	case domain.OrchestratorCold:
		s.hold(ctx, t, ReasonWakeRequired)
		return false
	default:
		s.endTarget(ctx, t, domain.TargetFailed, ReasonNoTarget)
		return false
	}
	if t.Attempt >= MaxConsultAttempts {
		s.endTarget(ctx, t, domain.TargetUnanswered, ReasonAttemptsSpent)
		return false
	}
	claimed, err := s.d.Store.ClaimMasterChiefConsultTarget(ctx, t.ID, o.LatestFinishedProviderTurnID, MaxConsultAttempts, s.d.Clock())
	return err == nil && claimed
}

func (s *Service) hold(ctx context.Context, t domain.MasterChiefConsultTarget, reason string) {
	if t.State != domain.TargetHeld || t.Reason != reason {
		_, _ = s.d.Store.HoldMasterChiefConsultTarget(ctx, t.ID, reason, s.d.Clock())
	}
}

// ask runs one claimed target: egress policy, capacity, the handoff record,
// then the confined consultation. A refusal before the handoff returns the
// target to waiting; what happens after it is recorded as it happened. It
// reports whether the target should rest before its next try: capacity held
// it, or the adapter refused before copying anything.
func (s *Service) ask(ctx context.Context, caller Caller, c domain.MasterChiefConsultation, t domain.MasterChiefConsultTarget) bool {
	store := context.WithoutCancel(ctx)
	if current, found, err := s.d.Store.MasterChiefConsultTarget(store, t.ID); err == nil && found {
		t = current
	}
	release := func(reason string) {
		_, _ = s.d.Store.ReleaseMasterChiefConsultTarget(store, t.ID, reason, s.d.Clock())
	}
	if s.d.Consulter == nil {
		s.endTarget(store, t, domain.TargetUnsupported, ReasonUnsupported)
		return false
	}
	question, found, err := s.d.Store.MasterChiefMessage(store, c.QuestionMessageID)
	if err != nil || !found {
		s.endTarget(store, t, domain.TargetFailed, ReasonQuestionNotFound)
		return false
	}
	chair, _, err := s.chair(store)
	if err != nil {
		release(ReasonProviderFailed)
		return false
	}
	cert, err := s.certify(ctx, CertifiedHarness, chair.Model, false)
	if err != nil || !cert.Passed {
		s.endTarget(store, t, domain.TargetFailed, ReasonUncertified)
		return false
	}
	if err := s.AuthorizeEgress(ctx, caller, EgressRequest{
		ProviderAccount: string(t.Harness), Harness: t.Harness, HarnessVersion: cert.HarnessVersion,
	}); err != nil {
		s.endTarget(store, t, domain.TargetFailed, heldReason(err))
		return false
	}
	reservation, _, err := s.Admit(ctx, caller, AdmitRequest{RequestKey: "consult:" + t.ID + ":" + uuid.NewString(), Purpose: ConsultPurpose, Units: 1})
	if err != nil {
		release(ReasonCapacityHeld)
		return true
	}
	if err := s.BeginWork(ctx, reservation.ID); err != nil {
		_ = s.ReleaseWork(store, reservation.ID, ReasonPaused)
		release(ReasonCapacityHeld)
		return true
	}
	submitted, err := s.d.Store.SubmitMasterChiefConsultTarget(store, t.ID, reservation.ID, s.d.Clock())
	if err != nil || !submitted {
		_ = s.ReturnWork(store, reservation.ID, ReasonCancelled)
		return false
	}
	answerTimer := time.AfterFunc(s.answerTimeout(), func() {
		_, _ = s.d.Store.TimeOutMasterChiefConsultTarget(store, t.ID, ReasonAnswerTimedOut, s.d.Clock())
	})
	turnCtx, cancel := context.WithTimeout(ctx, chairTurnTimeout)
	result, consultErr := s.d.Consulter.ConsultFork(turnCtx, ports.ConsultRequest{
		SessionID: t.SessionID, Harness: t.Harness, ProviderConversationID: t.ProviderConversationID,
		SystemPrompt: consultInstructions, Prompt: question.Text,
		Pin: func(ctx context.Context) error { return s.pin(ctx, t) },
	})
	cancel()
	answerTimer.Stop()
	if reason, unsent := unsentReason(consultErr); unsent {
		if err := s.ReturnWork(store, reservation.ID, reason); err != nil {
			s.d.Logger.Warn("masterchief: return consultation work", "target", t.ID, "error", err)
		}
		s.reopen(store, t, reason)
		return true
	}
	if err := s.SettleWork(store, reservation.ID, usageOf(result.Usage), settleReason(consultErr)); err != nil {
		s.d.Logger.Warn("masterchief: settle consultation", "target", t.ID, "error", err)
	}
	switch {
	case consultErr == nil:
		s.saveAnswer(store, c, t, question, result.Text)
	case errors.Is(consultErr, ports.ErrChatConsultSourceChanged):
		s.endTarget(store, t, domain.TargetFailed, ReasonTargetChanged)
	case errors.Is(consultErr, ports.ErrChatConfinementUnconfirmed):
		s.d.Logger.Warn("masterchief: consultation copy did not confirm a tool-free turn; answer discarded", "target", t.ID,
			"observed", result.Report.Observed, "tools", len(result.Report.Tools), "servers", len(result.Report.MCPServers))
		s.endTarget(store, t, domain.TargetFailed, ReasonConfinement)
	case ctx.Err() != nil:
		s.endTarget(store, t, domain.TargetCancelled, ReasonAskedCancelled)
	default:
		s.d.Logger.Warn("masterchief: consultation failed", "target", t.ID, "error", consultErr)
		s.endTarget(store, t, domain.TargetFailed, ReasonProviderFailed)
	}
	return false
}

// unsentReason names a refusal the adapter makes before copying anything.
func unsentReason(err error) (string, bool) {
	switch {
	case errors.Is(err, ports.ErrChatNotLive):
		return ReasonWakeRequired, true
	case errors.Is(err, ports.ErrChatConsultSourceBusy):
		return ReasonBusy, true
	default:
		return "", false
	}
}

// reopen returns a target the adapter refused before copying anything; it
// was never asked, so its attempt is given back.
func (s *Service) reopen(ctx context.Context, t domain.MasterChiefConsultTarget, reason string) {
	_, _ = s.d.Store.ReopenMasterChiefConsultTarget(ctx, t.ID, reason, s.d.Clock())
}

// pin runs while the source conversation is held quiet: the same session,
// generation and latest finished turn as the claim.
func (s *Service) pin(ctx context.Context, t domain.MasterChiefConsultTarget) error {
	item, err := s.projectAvailability(ctx, t.ProjectID)
	if err != nil {
		return err
	}
	current, found, err := s.d.Store.MasterChiefConsultTarget(ctx, t.ID)
	if err != nil || !found || current.State != domain.TargetSubmitted {
		return ports.ErrChatConsultSourceChanged
	}
	o := item.Orchestrator
	if o == nil || o.SessionID != t.SessionID || o.Generation != t.Generation || o.LatestFinishedProviderTurnID != current.AnchorTurnID {
		return ports.ErrChatConsultSourceChanged
	}
	return nil
}

func answerClientKey(targetID string) string { return "consult:" + targetID }

// saveAnswer posts the answer as the project's own reply to the question,
// once per target, and binds it to the target; an answer after the deadline
// is kept and marked late.
func (s *Service) saveAnswer(ctx context.Context, c domain.MasterChiefConsultation, t domain.MasterChiefConsultTarget, question domain.MasterChiefMessage, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		s.endTarget(ctx, t, domain.TargetFailed, ReasonNoAnswer)
		return
	}
	current, found, err := s.d.Store.MasterChiefConsultTarget(ctx, t.ID)
	if err != nil || !found || (current.State != domain.TargetSubmitted && current.State != domain.TargetTimedOut) {
		return
	}
	provenance, _ := json.Marshal(domain.MasterChiefProvenance{
		ConsultationID: c.ID, TargetID: t.ID, ProjectID: t.ProjectID, SessionID: t.SessionID, Generation: t.Generation,
		AnchorTurnID: current.AnchorTurnID, Via: consultVia, Late: current.State == domain.TargetTimedOut,
	})
	msg, _, err := s.d.Store.AppendMasterChiefMessage(ctx, domain.MasterChiefMessage{
		ID: uuid.NewString(), ThreadID: question.ThreadID, AuthorKind: domain.MasterChiefAuthorProject, AuthorID: string(t.ProjectID),
		AuthorLabel: t.ProjectName, ClientKey: answerClientKey(t.ID), ReplyToID: question.ID, Channel: consultChannel,
		Text: text, ProvenanceJSON: string(provenance), CreatedAt: s.d.Clock(),
	})
	if err != nil {
		s.d.Logger.Warn("masterchief: save consultation answer", "target", t.ID, "error", err)
		s.endTarget(ctx, t, domain.TargetFailed, ReasonAnswerUnsaved)
		return
	}
	if _, err := s.d.Store.AnswerMasterChiefConsultTarget(ctx, t.ID, msg.ID, s.d.Clock()); err != nil {
		s.d.Logger.Warn("masterchief: record consultation answer", "target", t.ID, "error", err)
	}
}

func (s *Service) endTarget(ctx context.Context, t domain.MasterChiefConsultTarget, state domain.MasterChiefTargetState, reason string) {
	if _, err := s.d.Store.EndMasterChiefConsultTarget(context.WithoutCancel(ctx), t.ID, state, reason, s.d.Clock()); err != nil {
		s.d.Logger.Warn("masterchief: end consultation target", "target", t.ID, "error", err)
	}
}

// summarize saves, once, what actually came back: who answered and who did
// not, each missing recipient named with why. A later answer adds its own
// reply and never rewrites this.
func (s *Service) summarize(ctx context.Context, id string) {
	c, found, err := s.d.Store.MasterChiefConsultation(ctx, id)
	if err != nil || !found || c.SummaryMessageID != "" || c.ConfirmedAt == nil {
		return
	}
	question, found, err := s.d.Store.MasterChiefMessage(ctx, c.QuestionMessageID)
	if err != nil || !found {
		return
	}
	msg, _, err := s.d.Store.AppendMasterChiefMessage(ctx, domain.MasterChiefMessage{
		ID: uuid.NewString(), ThreadID: question.ThreadID, AuthorKind: domain.MasterChiefAuthorChief, AuthorID: chiefAuthorID,
		AuthorLabel: chiefAuthorLabel, ClientKey: "summary:" + c.ID, ReplyToID: question.ID, Channel: consultChannel,
		Text: summaryText(c), CreatedAt: s.d.Clock(),
	})
	if err != nil {
		s.d.Logger.Warn("masterchief: save consultation summary", "consultation", c.ID, "error", err)
		return
	}
	if _, err := s.d.Store.SummarizeMasterChiefConsultation(ctx, c.ID, msg.ID, s.d.Clock()); err != nil {
		s.d.Logger.Warn("masterchief: close consultation", "consultation", c.ID, "error", err)
	}
}

func summaryText(c domain.MasterChiefConsultation) string {
	if c.Recorded {
		names := make([]string, 0, len(c.Targets))
		for _, t := range c.Targets {
			names = append(names, fmt.Sprintf("%s (%s)", t.ProjectName, t.Availability))
		}
		return "Recorded facts only: no project was asked. " + strings.Join(names, "; ") + "."
	}
	var answered, missing []string
	for _, t := range c.Targets {
		if t.State == domain.TargetAnswered {
			answered = append(answered, t.ProjectName)
			continue
		}
		reason := t.Reason
		if reason == "" {
			reason = string(t.State)
		}
		missing = append(missing, fmt.Sprintf("%s (%s)", t.ProjectName, strings.ReplaceAll(reason, "_", " ")))
	}
	var b strings.Builder
	if c.State == domain.ConsultationCancelled {
		fmt.Fprintf(&b, "Stopped: %d of %d answered.", len(answered), len(c.Targets))
	} else {
		fmt.Fprintf(&b, "%d of %d answered.", len(answered), len(c.Targets))
	}
	if len(answered) > 0 {
		fmt.Fprintf(&b, " Answered: %s.", strings.Join(answered, ", "))
	}
	if len(missing) > 0 {
		fmt.Fprintf(&b, " No answer from: %s.", strings.Join(missing, "; "))
	}
	if len(answered) > 0 && len(missing) > 0 {
		b.WriteString(" This is a partial result.")
	}
	return b.String()
}

// CancelConsultation stops a consultation: nothing not yet asked is asked,
// copies already asked are stopped, and answers already saved stay.
func (s *Service) CancelConsultation(ctx context.Context, caller Caller, id string) (domain.MasterChiefConsultation, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionAskCancel)
	if err != nil {
		return domain.MasterChiefConsultation{}, err
	}
	c, err := s.consultation(ctx, id)
	if err != nil {
		return domain.MasterChiefConsultation{}, err
	}
	switch c.State {
	case domain.ConsultationPrepared:
		if _, err := s.d.Store.ClosePreparedMasterChiefConsultation(ctx, id, domain.ConsultationCancelled, ReasonCancelled, s.d.Clock()); err != nil {
			return domain.MasterChiefConsultation{}, err
		}
	case domain.ConsultationOpen:
		cancelled, err := s.d.Store.CancelMasterChiefConsultation(ctx, id, ReasonCancelled, s.d.Clock())
		if err != nil {
			return domain.MasterChiefConsultation{}, err
		}
		if cancelled {
			s.record(ctx, caller, domain.MasterChiefActionAskCancel, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
			if !s.cancelTracked(consultKey(id)) {
				s.summarize(ctx, id)
			}
			s.waitSummary(ctx, id)
		}
	default:
		return c, nil
	}
	return s.consultation(ctx, id)
}

func (s *Service) waitSummary(ctx context.Context, id string) {
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		c, found, err := s.d.Store.MasterChiefConsultation(ctx, id)
		if err != nil || !found || c.SummaryMessageID != "" {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-tick.C:
		}
	}
}

func (s *Service) consultation(ctx context.Context, id string) (domain.MasterChiefConsultation, error) {
	c, found, err := s.d.Store.MasterChiefConsultation(ctx, id)
	if err != nil {
		return domain.MasterChiefConsultation{}, err
	}
	if !found {
		return domain.MasterChiefConsultation{}, apierr.NotFound(consultNotFoundCode, "No consultation with that id")
	}
	return c, nil
}

// Consultation reads one consultation and its targets.
func (s *Service) Consultation(ctx context.Context, caller Caller, id string) (domain.MasterChiefConsultation, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionThreadRead); err != nil {
		return domain.MasterChiefConsultation{}, err
	}
	return s.consultation(ctx, id)
}

// Consultations lists the newest consultations with their targets.
func (s *Service) Consultations(ctx context.Context, caller Caller, limit int) ([]domain.MasterChiefConsultation, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionThreadRead); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultRequestPage
	}
	if limit > MaxPageLimit {
		return nil, apierr.Invalid("INVALID_LIMIT", fmt.Sprintf("limit must be between 1 and %d", MaxPageLimit), nil)
	}
	return s.d.Store.MasterChiefConsultations(ctx, limit)
}

// recoverConsultations runs after a restart. A claim that never reached a
// provider waits again, with no attempt spent. A handoff under way is read back by
// its answer key: a saved answer is bound once, anything else is uncertain
// and never asked again on its own. Each open consultation resumes, and an
// ended one missing its summary gets it.
func (s *Service) recoverConsultations(ctx context.Context) (int, error) {
	now := s.d.Clock()
	if _, err := s.d.Store.RecoverUnsentMasterChiefConsultTargets(ctx, ReasonInterrupted, now); err != nil {
		return 0, err
	}
	reconciled := 0
	for _, state := range []domain.MasterChiefTargetState{domain.TargetSubmitted, domain.TargetTimedOut} {
		targets, err := s.d.Store.MasterChiefConsultTargetsInState(ctx, state)
		if err != nil {
			return reconciled, err
		}
		for _, t := range targets {
			reconciled++
			if s.readBack(ctx, t) {
				continue
			}
			end := domain.TargetUncertain
			if state == domain.TargetTimedOut {
				end = domain.TargetUnanswered
			}
			if _, err := s.d.Store.EndMasterChiefConsultTarget(ctx, t.ID, end, ReasonInterrupted, now); err != nil {
				return reconciled, err
			}
		}
	}
	open, err := s.d.Store.MasterChiefConsultationsInState(ctx, domain.ConsultationOpen)
	if err != nil {
		return reconciled, err
	}
	for _, c := range open {
		s.startConsultation(c.ID, Caller{Kind: domain.MasterChiefCallerLocal, RequestID: "recover"})
	}
	ended, err := s.d.Store.UnsummarizedMasterChiefConsultations(ctx)
	if err != nil {
		return reconciled, err
	}
	for _, c := range ended {
		s.summarize(ctx, c.ID)
	}
	return reconciled, nil
}

func (s *Service) readBack(ctx context.Context, t domain.MasterChiefConsultTarget) bool {
	chief, found, err := s.d.Store.MasterChief(ctx)
	if err != nil || !found {
		return false
	}
	msg, found, err := s.d.Store.MasterChiefMessageByClientKey(ctx, chief.HomeThreadID, domain.MasterChiefAuthorProject, string(t.ProjectID), answerClientKey(t.ID))
	if err != nil || !found {
		return false
	}
	bound, err := s.d.Store.AnswerMasterChiefConsultTarget(ctx, t.ID, msg.ID, s.d.Clock())
	return err == nil && bound
}
