package masterchief

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
)

// Intent bounds.
const (
	IntentLifetime     = 10 * time.Minute
	DefaultIntentPage  = 20
	intentNotFoundCode = "MASTERCHIEF_INTENT_NOT_FOUND"
	instructSender     = "MasterChief (operator instruction)"
	handoffTimeout     = 30 * time.Second
	recoverIntentLimit = 100
)

// Intent end reasons.
const (
	ReasonWakeRequired       = "wake_required"
	ReasonTargetChanged      = "target_changed"
	ReasonPermissionsChanged = "permissions_changed"
	ReasonAlreadyAwake       = "already_awake"
	ReasonExpired            = "expired"
	ReasonHandoffUnconfirmed = "handoff_unconfirmed"
	ReasonResumeFailed       = "resume_failed"
	ReasonAbandoned          = "abandoned"
	ReasonInterrupted        = "interrupted"
	ReasonNoTarget           = "no_current_target"
)

// Delivery hands an operator's text to a project orchestrator's live Chat and
// reads back where it landed. It never queues for or wakes a cold session.
type Delivery interface {
	DeliverLive(ctx context.Context, id domain.SessionID, text, clientMessageID string, options ports.MessageDeliveryOptions) (domain.ConversationTurn, error)
	DeliveredTurn(ctx context.Context, id domain.SessionID, clientMessageID string) (domain.ConversationTurn, bool, error)
}

// Candidate is a project an instruction could be meant for.
type Candidate struct {
	ProjectID   domain.ProjectID
	ProjectName string
}

// AmbiguousError asks the operator which project an instruction is for.
type AmbiguousError struct{ Candidates []Candidate }

func (e *AmbiguousError) Error() string { return "masterchief: instruction target is ambiguous" }

// TargetError refuses an intent whose target cannot take it now.
type TargetError struct {
	ProjectID    domain.ProjectID
	ProjectName  string
	Reason       string
	Availability domain.OrchestratorAvailability
	Wake         domain.MasterChiefWakeKind
}

func (e *TargetError) Error() string { return "masterchief: target unavailable: " + e.Reason }

// StaleError refuses a confirmation that no longer matches the intent.
type StaleError struct {
	Intent domain.MasterChiefIntent
}

func (e *StaleError) Error() string { return "masterchief: intent changed since it was shown" }

// IntentView is an intent with the progress of its handoff, read now.
type IntentView struct {
	Intent domain.MasterChiefIntent
	// Progress is accepted, started, completed, failed, interrupted or cancelled
	// for a handed-off instruction, read from the project's own turn; empty otherwise.
	Progress string
}

// PrepareInstruction freezes an operator message for one project.
type PrepareInstruction struct {
	ClientKey string
	MessageID string
	ProjectID domain.ProjectID
}

// PrepareWake asks what waking one project would take.
type PrepareWake struct {
	ClientKey string
	ProjectID domain.ProjectID
	RequestID string
}

// WakeOffer is what waking a project would take. Intent is set only for a
// resume, the one kind carried out here.
type WakeOffer struct {
	ProjectID    domain.ProjectID
	ProjectName  string
	Kind         domain.MasterChiefWakeKind
	Availability domain.OrchestratorAvailability
	Reason       string
	Intent       *IntentView
	Created      bool
}

// Confirm is the operator's decision on the intent as it was shown.
type Confirm struct {
	ExpectedVersion int64
	PayloadHash     string
}

var mentionPattern = regexp.MustCompile(`@([A-Za-z0-9][A-Za-z0-9._-]*)`)

// PrepareInstruction freezes the exact text of an operator message and the
// target it was shown for. Nothing is sent until the operator confirms it.
func (s *Service) PrepareInstruction(ctx context.Context, caller Caller, req PrepareInstruction) (IntentView, bool, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionInstruct)
	if err != nil {
		return IntentView{}, false, err
	}
	if !clientKeyPattern.MatchString(req.ClientKey) {
		return IntentView{}, false, apierr.Invalid("INVALID_CLIENT_KEY", "clientKey must be 8 to 128 letters, digits, '_', ':' or '-'", nil)
	}
	msg, found, err := s.d.Store.MasterChiefMessage(ctx, req.MessageID)
	if err != nil {
		return IntentView{}, false, err
	}
	if !found || msg.ThreadID != chief.HomeThreadID || msg.AuthorKind != domain.MasterChiefAuthorOperator {
		return IntentView{}, false, apierr.NotFound("MASTERCHIEF_MESSAGE_NOT_FOUND", "Only an operator message in the home thread can be sent as an instruction")
	}
	if existing, found, err := s.d.Store.MasterChiefIntentByClientKey(ctx, req.ClientKey); err != nil {
		return IntentView{}, false, err
	} else if found {
		return s.existingIntent(ctx, existing, domain.IntentInstruct, req.MessageID)
	}
	projectID := req.ProjectID
	if projectID == "" {
		projectID, err = s.instructionTarget(ctx, msg.Text)
		if err != nil {
			return IntentView{}, false, err
		}
	}
	item, err := s.projectAvailability(ctx, projectID)
	if err != nil {
		return IntentView{}, false, err
	}
	if item.Availability != domain.OrchestratorAvailable && item.Availability != domain.OrchestratorBusy {
		return IntentView{}, false, targetRefusal(item)
	}
	sess, err := s.orchestratorSession(ctx, item)
	if err != nil {
		return IntentView{}, false, err
	}
	now := s.d.Clock()
	in := domain.MasterChiefIntent{
		ID: uuid.NewString(), ClientKey: req.ClientKey, Kind: domain.IntentInstruct, ProjectID: item.ProjectID, ProjectName: item.ProjectName,
		SessionID: sess.ID, Generation: item.Orchestrator.Generation, Permissions: sess.Metadata.Permissions,
		MessageID: msg.ID, Text: msg.Text, Epoch: chief.Epoch, ExpiresAt: now.Add(IntentLifetime), CreatedAt: now,
	}
	in.PayloadHash = intentHash(in)
	stored, created, err := s.d.Store.CreateMasterChiefIntent(ctx, in)
	if err != nil {
		return IntentView{}, false, err
	}
	if !created {
		return s.existingIntent(ctx, stored, domain.IntentInstruct, req.MessageID)
	}
	s.record(ctx, caller, domain.MasterChiefActionInstruct, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return IntentView{Intent: stored}, true, nil
}

func (s *Service) existingIntent(ctx context.Context, in domain.MasterChiefIntent, kind domain.MasterChiefIntentKind, messageID string) (IntentView, bool, error) {
	if in.Kind != kind || (kind == domain.IntentInstruct && in.MessageID != messageID) {
		return IntentView{}, false, apierr.Conflict("MASTERCHIEF_INTENT_KEY_REUSED", "That clientKey already prepared another action", nil)
	}
	return s.view(ctx, in), false, nil
}

// instructionTarget resolves the one project an instruction names. With no
// mention, the only project with a live orchestrator is proposed; anything
// else asks the operator to choose.
func (s *Service) instructionTarget(ctx context.Context, text string) (domain.ProjectID, error) {
	projects, err := s.d.Store.ListProjects(ctx)
	if err != nil {
		return "", errors.Errorf("list projects: %w", err)
	}
	mentioned := map[string]bool{}
	for _, m := range mentionPattern.FindAllStringSubmatch(text, -1) {
		mentioned[strings.ToLower(strings.TrimRight(m[1], "._-"))] = true
	}
	var candidates []Candidate
	for _, p := range projects {
		name := projectName(p)
		if mentioned[strings.ToLower(p.ID)] || mentioned[strings.ToLower(name)] {
			candidates = append(candidates, Candidate{ProjectID: domain.ProjectID(p.ID), ProjectName: name})
		}
	}
	if len(mentioned) == 0 {
		page, err := s.InspectProjects(ctx, "", MaxPageLimit)
		if err != nil {
			return "", err
		}
		for _, item := range page.Projects {
			if item.Availability == domain.OrchestratorAvailable || item.Availability == domain.OrchestratorBusy {
				candidates = append(candidates, Candidate{ProjectID: item.ProjectID, ProjectName: item.ProjectName})
			}
		}
	}
	if len(candidates) == 1 {
		return candidates[0].ProjectID, nil
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ProjectID < candidates[j].ProjectID })
	return "", &AmbiguousError{Candidates: candidates}
}

// PrepareWake reads what waking a project would take. Only a hibernated Chat
// orchestrator gets a resume intent; every other state is manual guidance.
func (s *Service) PrepareWake(ctx context.Context, caller Caller, req PrepareWake) (WakeOffer, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionWake)
	if err != nil {
		return WakeOffer{}, err
	}
	if !clientKeyPattern.MatchString(req.ClientKey) {
		return WakeOffer{}, apierr.Invalid("INVALID_CLIENT_KEY", "clientKey must be 8 to 128 letters, digits, '_', ':' or '-'", nil)
	}
	if existing, found, err := s.d.Store.MasterChiefIntentByClientKey(ctx, req.ClientKey); err != nil {
		return WakeOffer{}, err
	} else if found {
		if existing.Kind != domain.IntentWake || existing.ProjectID != req.ProjectID {
			return WakeOffer{}, apierr.Conflict("MASTERCHIEF_INTENT_KEY_REUSED", "That clientKey already prepared another action", nil)
		}
		view := s.view(ctx, existing)
		return WakeOffer{ProjectID: existing.ProjectID, ProjectName: existing.ProjectName, Kind: existing.WakeKind, Intent: &view}, nil
	}
	item, err := s.projectAvailability(ctx, req.ProjectID)
	if err != nil {
		return WakeOffer{}, err
	}
	offer := WakeOffer{ProjectID: item.ProjectID, ProjectName: item.ProjectName, Availability: item.Availability, Reason: item.Reason, Kind: wakeKind(item)}
	if offer.Kind != domain.WakeResume {
		return offer, nil
	}
	now := s.d.Clock()
	in := domain.MasterChiefIntent{
		ID: uuid.NewString(), ClientKey: req.ClientKey, Kind: domain.IntentWake, ProjectID: item.ProjectID, ProjectName: item.ProjectName,
		SessionID: item.Orchestrator.SessionID, Generation: item.Orchestrator.Generation, RequestID: req.RequestID,
		WakeKind: domain.WakeResume, Epoch: chief.Epoch, ExpiresAt: now.Add(IntentLifetime), CreatedAt: now,
	}
	in.PayloadHash = intentHash(in)
	stored, created, err := s.d.Store.CreateMasterChiefIntent(ctx, in)
	if err != nil {
		return WakeOffer{}, err
	}
	if created {
		s.record(ctx, caller, domain.MasterChiefActionWake, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	}
	view := s.view(ctx, stored)
	offer.Intent, offer.Created = &view, created
	return offer, nil
}

// wakeKind maps a passive availability to what waking it would take.
func wakeKind(item domain.ProjectAvailability) domain.MasterChiefWakeKind {
	switch item.Availability {
	case domain.OrchestratorAvailable, domain.OrchestratorBusy:
		return domain.WakeNone
	case domain.OrchestratorCold:
		switch item.Reason {
		case "hibernated":
			return domain.WakeResume
		case "no_live_controller":
			return domain.WakeRestore
		}
		return domain.WakeManual
	case domain.OrchestratorStopped:
		return domain.WakeRestore
	case domain.OrchestratorAbsent:
		return domain.WakeCreate
	}
	return domain.WakeManual
}

// ConfirmIntent carries out a prepared intent once, exactly as it was shown.
// A replay of the same decision returns the first result; a decision on a
// changed, expired or replaced intent is refused with the reason.
func (s *Service) ConfirmIntent(ctx context.Context, caller Caller, id string, decision Confirm) (IntentView, error) {
	in, err := s.intent(ctx, id)
	if err != nil {
		return IntentView{}, err
	}
	action := domain.MasterChiefActionInstruct
	if in.Kind == domain.IntentWake {
		action = domain.MasterChiefActionWake
	}
	chief, err := s.Authorize(ctx, caller, action)
	if err != nil {
		return IntentView{}, err
	}
	if decision.PayloadHash != in.PayloadHash {
		return IntentView{}, &StaleError{Intent: in}
	}
	if !in.State.Open() {
		return s.replay(ctx, in)
	}
	now := s.d.Clock()
	if reason := s.confirmBlocker(ctx, chief, in, now); reason != "" {
		state := domain.IntentStale
		if reason == ReasonExpired {
			state = domain.IntentExpired
		}
		if _, err := s.d.Store.CloseMasterChiefIntent(ctx, in.ID, state, reason, now); err != nil {
			return IntentView{}, err
		}
		closed, err := s.intent(ctx, id)
		if err != nil {
			return IntentView{}, err
		}
		return IntentView{}, &StaleError{Intent: closed}
	}
	won, err := s.d.Store.ConfirmMasterChiefIntent(ctx, in.ID, decision.ExpectedVersion, decision.PayloadHash, now)
	if err != nil {
		return IntentView{}, err
	}
	if !won {
		current, err := s.intent(ctx, id)
		if err != nil {
			return IntentView{}, err
		}
		if current.State.Open() {
			return IntentView{}, &StaleError{Intent: current}
		}
		return s.replay(ctx, current)
	}
	s.record(ctx, caller, action, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	switch in.Kind {
	case domain.IntentInstruct:
		handoffCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handoffTimeout)
		s.handOffInstruction(handoffCtx, in)
		cancel()
	case domain.IntentWake:
		go s.resume(context.WithoutCancel(ctx), in)
	}
	done, err := s.intent(ctx, id)
	if err != nil {
		return IntentView{}, err
	}
	return s.view(ctx, done), nil
}

func (s *Service) replay(ctx context.Context, in domain.MasterChiefIntent) (IntentView, error) {
	switch in.State {
	case domain.IntentStale, domain.IntentExpired, domain.IntentCancelled:
		return IntentView{}, &StaleError{Intent: in}
	}
	return s.view(ctx, in), nil
}

// confirmBlocker rechecks, at the last safe point before a handoff, everything
// the operator was shown: epoch, expiry, target generation and permissions.
func (s *Service) confirmBlocker(ctx context.Context, chief domain.MasterChief, in domain.MasterChiefIntent, now time.Time) string {
	if !now.Before(in.ExpiresAt) {
		return ReasonExpired
	}
	if chief.Epoch != in.Epoch {
		return string(domain.MasterChiefReasonPaused)
	}
	item, err := s.projectAvailability(ctx, in.ProjectID)
	if err != nil {
		return ReasonNoTarget
	}
	if item.Orchestrator == nil {
		return ReasonNoTarget
	}
	if item.Orchestrator.SessionID != in.SessionID || item.Orchestrator.Generation != in.Generation {
		return ReasonTargetChanged
	}
	switch in.Kind {
	case domain.IntentInstruct:
		if item.Availability != domain.OrchestratorAvailable && item.Availability != domain.OrchestratorBusy {
			return ReasonWakeRequired
		}
		sess, err := s.orchestratorSession(ctx, item)
		if err != nil {
			return ReasonNoTarget
		}
		if sess.Metadata.Permissions != in.Permissions {
			return ReasonPermissionsChanged
		}
	case domain.IntentWake:
		if wakeKind(item) != domain.WakeResume {
			if item.Availability == domain.OrchestratorAvailable || item.Availability == domain.OrchestratorBusy {
				return ReasonAlreadyAwake
			}
			return ReasonTargetChanged
		}
	}
	return ""
}

func instructClientID(intentID string) string { return "masterchief-instruct-" + intentID }

// handOffInstruction sends the frozen text once under the intent's stable
// key. A refusal before sending fails it; any other outcome that cannot be
// read back is uncertain and is never sent again on its own.
func (s *Service) handOffInstruction(ctx context.Context, in domain.MasterChiefIntent) {
	finish := func(state domain.MasterChiefIntentState, reason, receipt string) {
		if _, err := s.d.Store.FinishMasterChiefIntent(context.WithoutCancel(ctx), in.ID, state, reason, receipt, s.d.Clock()); err != nil {
			s.d.Logger.Warn("masterchief: finish intent", "intent", in.ID, "error", err)
		}
	}
	if s.d.Delivery == nil {
		finish(domain.IntentFailed, string(domain.MasterChiefReasonUnsupportedConsultation), "")
		return
	}
	turn, err := s.d.Delivery.DeliverLive(ctx, in.SessionID, in.Text, instructClientID(in.ID), ports.MessageDeliveryOptions{
		SenderName: instructSender, AuthoredByUser: true,
	})
	switch {
	case err == nil && turn.ID != "":
		finish(domain.IntentHandedOff, "", turn.ID)
	case errors.Is(err, ports.ErrChatNotLive):
		finish(domain.IntentFailed, ReasonWakeRequired, "")
	default:
		s.d.Logger.Warn("masterchief: instruction handoff unconfirmed", "intent", in.ID, "error", err)
		finish(domain.IntentUncertain, ReasonHandoffUnconfirmed, "")
		s.reconcileInstruction(context.WithoutCancel(ctx), in)
	}
}

// reconcileInstruction reads back, by the intent's stable key, whether an
// uncertain handoff landed. It never sends.
func (s *Service) reconcile(ctx context.Context, in domain.MasterChiefIntent) {
	switch in.Kind {
	case domain.IntentInstruct:
		s.reconcileInstruction(ctx, in)
	case domain.IntentWake:
		s.reconcileWake(ctx, in)
	}
}

// reconcileWake settles an uncertain wake once the same session generation is live.
func (s *Service) reconcileWake(ctx context.Context, in domain.MasterChiefIntent) {
	if s.d.LiveChat == nil || !s.d.LiveChat(in.SessionID) {
		return
	}
	item, err := s.projectAvailability(ctx, in.ProjectID)
	if err != nil || item.Orchestrator == nil || item.Orchestrator.SessionID != in.SessionID || item.Orchestrator.Generation != in.Generation {
		return
	}
	if _, err := s.d.Store.FinishMasterChiefIntent(ctx, in.ID, domain.IntentHandedOff, "", string(in.SessionID), s.d.Clock()); err != nil {
		s.d.Logger.Warn("masterchief: reconcile wake", "intent", in.ID, "error", err)
	}
}

func (s *Service) reconcileInstruction(ctx context.Context, in domain.MasterChiefIntent) {
	if s.d.Delivery == nil {
		return
	}
	turn, found, err := s.d.Delivery.DeliveredTurn(ctx, in.SessionID, instructClientID(in.ID))
	if err != nil || !found || turn.ID == "" {
		return
	}
	if _, err := s.d.Store.FinishMasterChiefIntent(ctx, in.ID, domain.IntentHandedOff, "", turn.ID, s.d.Clock()); err != nil {
		s.d.Logger.Warn("masterchief: reconcile intent", "intent", in.ID, "error", err)
	}
}

// resume wakes the one pinned session through the hibernation resume.
func (s *Service) resume(ctx context.Context, in domain.MasterChiefIntent) {
	finish := func(state domain.MasterChiefIntentState, reason, receipt string) {
		if _, err := s.d.Store.FinishMasterChiefIntent(context.WithoutCancel(ctx), in.ID, state, reason, receipt, s.d.Clock()); err != nil {
			s.d.Logger.Warn("masterchief: finish intent", "intent", in.ID, "error", err)
		}
	}
	if s.d.Wake == nil {
		finish(domain.IntentFailed, ReasonResumeFailed, "")
		return
	}
	err := s.d.Wake(ctx, in.SessionID)
	switch {
	case err == nil:
		finish(domain.IntentHandedOff, "", string(in.SessionID))
	case errors.Is(err, context.DeadlineExceeded):
		finish(domain.IntentUncertain, ReasonResumeFailed, "")
	default:
		s.d.Logger.Warn("masterchief: resume failed", "intent", in.ID, "error", err)
		finish(domain.IntentFailed, ReasonResumeFailed, "")
	}
}

// CancelIntent fences a prepared intent, or abandons an uncertain one without
// undoing anything already done.
func (s *Service) CancelIntent(ctx context.Context, caller Caller, id string) (IntentView, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionIntentClose)
	if err != nil {
		return IntentView{}, err
	}
	in, err := s.intent(ctx, id)
	if err != nil {
		return IntentView{}, err
	}
	switch in.State {
	case domain.IntentPrepared:
		if _, err := s.d.Store.CloseMasterChiefIntent(ctx, id, domain.IntentCancelled, ReasonCancelled, s.d.Clock()); err != nil {
			return IntentView{}, err
		}
	case domain.IntentUncertain:
		if _, err := s.d.Store.FinishMasterChiefIntent(ctx, id, domain.IntentCancelled, ReasonAbandoned, "", s.d.Clock()); err != nil {
			return IntentView{}, err
		}
	default:
		return s.view(ctx, in), nil
	}
	s.record(ctx, caller, domain.MasterChiefActionIntentClose, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	done, err := s.intent(ctx, id)
	if err != nil {
		return IntentView{}, err
	}
	return s.view(ctx, done), nil
}

// ReconcileIntent reads back an uncertain instruction by its stable key.
func (s *Service) ReconcileIntent(ctx context.Context, caller Caller, id string) (IntentView, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionIntentRead); err != nil {
		return IntentView{}, err
	}
	in, err := s.intent(ctx, id)
	if err != nil {
		return IntentView{}, err
	}
	if in.State == domain.IntentUncertain {
		s.reconcile(ctx, in)
		if in, err = s.intent(ctx, id); err != nil {
			return IntentView{}, err
		}
	}
	return s.view(ctx, in), nil
}

// Intent reads one intent with its progress.
func (s *Service) Intent(ctx context.Context, caller Caller, id string) (IntentView, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionIntentRead); err != nil {
		return IntentView{}, err
	}
	in, err := s.intent(ctx, id)
	if err != nil {
		return IntentView{}, err
	}
	return s.view(ctx, in), nil
}

// Intents lists the newest intents with their progress.
func (s *Service) Intents(ctx context.Context, caller Caller, limit int) ([]IntentView, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionIntentRead); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultIntentPage
	}
	if limit > MaxPageLimit {
		return nil, apierr.Invalid("INVALID_LIMIT", "limit is too large", nil)
	}
	list, err := s.d.Store.MasterChiefIntents(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]IntentView, 0, len(list))
	for _, in := range list {
		out = append(out, s.view(ctx, in))
	}
	return out, nil
}

// recoverIntents runs after a restart: a handoff that was under way is read
// back by its key, and stays uncertain when it cannot be proven either way.
func (s *Service) recoverIntents(ctx context.Context) (int, error) {
	open, err := s.d.Store.MasterChiefIntentsInState(ctx, domain.IntentConfirmed, recoverIntentLimit)
	if err != nil {
		return 0, err
	}
	for _, in := range open {
		if _, err := s.d.Store.FinishMasterChiefIntent(ctx, in.ID, domain.IntentUncertain, ReasonInterrupted, "", s.d.Clock()); err != nil {
			return 0, err
		}
		s.reconcile(ctx, in)
	}
	return len(open), nil
}

func (s *Service) intent(ctx context.Context, id string) (domain.MasterChiefIntent, error) {
	in, found, err := s.d.Store.MasterChiefIntent(ctx, id)
	if err != nil {
		return domain.MasterChiefIntent{}, err
	}
	if !found {
		return domain.MasterChiefIntent{}, apierr.NotFound(intentNotFoundCode, "No MasterChief intent with that id")
	}
	return in, nil
}

// view derives an instruction's progress from the project's own turn.
func (s *Service) view(ctx context.Context, in domain.MasterChiefIntent) IntentView {
	v := IntentView{Intent: in}
	if in.Kind != domain.IntentInstruct || in.State != domain.IntentHandedOff || s.d.Delivery == nil {
		return v
	}
	turn, found, err := s.d.Delivery.DeliveredTurn(ctx, in.SessionID, instructClientID(in.ID))
	if err != nil || !found {
		return v
	}
	switch turn.State {
	case domain.TurnStateQueued:
		v.Progress = "accepted"
	case domain.TurnStateRunning:
		v.Progress = "started"
	case domain.TurnStateCompleted, domain.TurnStateRecovered:
		v.Progress = "completed"
	default:
		v.Progress = string(turn.State)
	}
	return v
}

// projectAvailability is the passive read of one project.
func (s *Service) projectAvailability(ctx context.Context, id domain.ProjectID) (domain.ProjectAvailability, error) {
	projects, err := s.d.Store.ListProjects(ctx)
	if err != nil {
		return domain.ProjectAvailability{}, errors.Errorf("list projects: %w", err)
	}
	for _, p := range projects {
		if domain.ProjectID(p.ID) != id {
			continue
		}
		item := domain.ProjectAvailability{ProjectID: id, ProjectName: projectName(p), ObservedAt: s.d.Clock()}
		sessions, listErr := s.d.Sessions.List(ctx, sessionsvc.ListFilter{ProjectID: id, OrchestratorOnly: true})
		if listErr != nil {
			item.Availability, item.Reason = domain.OrchestratorUncertain, "sessions_unreadable"
		} else {
			own := sessions[:0:0]
			for _, sess := range sessions {
				if sess.ProjectID == id {
					own = append(own, sess)
				}
			}
			s.resolve(ctx, &item, own)
		}
		return item, nil
	}
	return domain.ProjectAvailability{}, apierr.NotFound("MASTERCHIEF_PROJECT_NOT_FOUND", "No project with that id")
}

func (s *Service) orchestratorSession(ctx context.Context, item domain.ProjectAvailability) (domain.Session, error) {
	if item.Orchestrator == nil {
		return domain.Session{}, &TargetError{Reason: ReasonNoTarget, Availability: item.Availability}
	}
	sessions, err := s.d.Sessions.List(ctx, sessionsvc.ListFilter{ProjectID: item.ProjectID, OrchestratorOnly: true})
	if err != nil {
		return domain.Session{}, err
	}
	for _, sess := range sessions {
		if sess.ID == item.Orchestrator.SessionID {
			return sess, nil
		}
	}
	return domain.Session{}, &TargetError{Reason: ReasonTargetChanged, Availability: item.Availability}
}

func targetRefusal(item domain.ProjectAvailability) error {
	reason := item.Reason
	if item.Availability == domain.OrchestratorCold {
		reason = ReasonWakeRequired
	}
	return &TargetError{ProjectID: item.ProjectID, ProjectName: item.ProjectName, Reason: reason, Availability: item.Availability, Wake: wakeKind(item)}
}

// intentHash binds a confirmation to every fact the operator was shown.
func intentHash(in domain.MasterChiefIntent) string {
	h := sha256.New()
	for _, part := range []string{
		string(in.Kind), string(in.ProjectID), string(in.SessionID), in.Generation, string(in.Permissions),
		in.MessageID, in.RequestID, in.Text, string(in.WakeKind), in.ExpiresAt.UTC().Format(time.RFC3339Nano),
	} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
