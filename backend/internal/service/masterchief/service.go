// Package masterchief owns the optional per-daemon command center: its identity,
// the action policy every MasterChief operation passes, and passive reads.
package masterchief

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
)

// Paging bounds of passive reads.
const (
	DefaultPageLimit = 25
	MaxPageLimit     = 100
)

// Store is the durable state MasterChief reads and writes.
type Store interface {
	MasterChief(ctx context.Context) (domain.MasterChief, bool, error)
	CreateMasterChief(ctx context.Context, chiefID, homeThreadID string, at time.Time) (bool, error)
	SetMasterChiefActive(ctx context.Context, active bool, expectedVersion int64, at time.Time) (bool, error)
	RecordMasterChiefDecision(ctx context.Context, d domain.MasterChiefDecision) error
	ListProjects(ctx context.Context) ([]domain.ProjectRecord, error)
	ConversationForSession(ctx context.Context, session domain.SessionID) (domain.ConversationRecord, error)
	ConversationBranch(ctx context.Context, conversationID, branchID string) (domain.ConversationBranch, error)
	LatestFinishedProviderTurn(ctx context.Context, conversationID string, session domain.SessionID) (string, *time.Time, bool, error)
	LiveWorkerLatestReports(ctx context.Context, limit int) ([]domain.WorkerLatestReport, error)
	AppendMasterChiefMessage(ctx context.Context, msg domain.MasterChiefMessage) (domain.MasterChiefMessage, bool, error)
	MasterChiefMessage(ctx context.Context, id string) (domain.MasterChiefMessage, bool, error)
	MasterChiefThreadHead(ctx context.Context, threadID string) (int64, error)
	MasterChiefMessagesAfter(ctx context.Context, threadID string, after int64, limit int) ([]domain.MasterChiefMessage, error)
	MasterChiefMessagesBefore(ctx context.Context, threadID string, before int64, limit int) ([]domain.MasterChiefMessage, error)
	MasterChiefCapacity(ctx context.Context) (domain.MasterChiefCapacity, bool, error)
	SetMasterChiefCapacity(ctx context.Context, c domain.MasterChiefCapacity, expectedVersion int64, at time.Time) (bool, error)
	AdmitMasterChiefReservation(ctx context.Context, r domain.MasterChiefReservation, fallback domain.MasterChiefCapacity, at time.Time) (domain.MasterChiefAdmission, error)
	MasterChiefReservation(ctx context.Context, id string) (domain.MasterChiefReservation, bool, error)
	StartMasterChiefReservation(ctx context.Context, id string, at time.Time) (bool, error)
	SettleMasterChiefReservation(ctx context.Context, id string, input, output *int64, reason string, at time.Time) (bool, error)
	ReleaseMasterChiefReservation(ctx context.Context, id, reason string, at time.Time) (bool, error)
	ReturnUnsentMasterChiefReservation(ctx context.Context, id, reason string, at time.Time) (bool, error)
	RecoverMasterChiefReservations(ctx context.Context, at time.Time) (released, uncertain int64, err error)
	MasterChiefReservations(ctx context.Context, windowStart time.Time, limit int) ([]domain.MasterChiefReservation, error)
	MasterChiefWindowUsage(ctx context.Context, windowStart time.Time) (active, used int, err error)
	SessionStateReports(ctx context.Context, session domain.SessionID, limit int) ([]domain.SourceReport, error)
	MasterChiefInboxItemBySource(ctx context.Context, project domain.ProjectID, session domain.SessionID) (domain.InboxItem, bool, error)
	MasterChiefInboxItem(ctx context.Context, id string) (domain.InboxItem, bool, error)
	CreateMasterChiefInboxItem(ctx context.Context, item domain.InboxItem) (bool, error)
	UpdateMasterChiefInboxEvidence(ctx context.Context, item domain.InboxItem, expectedVersion int64) (bool, error)
	SetMasterChiefInboxState(ctx context.Context, item domain.InboxItem, expectedVersion int64) (bool, error)
	MasterChiefInboxItems(ctx context.Context, limit int) ([]domain.InboxItem, error)
	MasterChiefSetup(ctx context.Context) (domain.MasterChiefSetup, bool, error)
	SetMasterChiefSetup(ctx context.Context, setup domain.MasterChiefSetup, expectedVersion int64, at time.Time) (bool, error)
	MasterChiefGroups(ctx context.Context) ([]domain.MasterChiefGroup, error)
	DecideMasterChiefGroup(ctx context.Context, g domain.MasterChiefGroup) (domain.MasterChiefGroup, bool, error)
	MasterChiefChair(ctx context.Context) (domain.MasterChiefChair, bool, error)
	SetMasterChiefChair(ctx context.Context, c domain.MasterChiefChair, expectedVersion int64, at time.Time) (bool, error)
	MasterChiefCertification(ctx context.Context, harness domain.AgentHarness, harnessVersion, aoVersion string) (domain.MasterChiefCertification, bool, error)
	RecordMasterChiefCertification(ctx context.Context, c domain.MasterChiefCertification) error
	CreateMasterChiefRequest(ctx context.Context, r domain.MasterChiefRequest) (domain.MasterChiefRequest, bool, error)
	MasterChiefRequest(ctx context.Context, id string) (domain.MasterChiefRequest, bool, error)
	StartMasterChiefRequest(ctx context.Context, id, reservationID, harnessVersion string, evidenceCount int, at time.Time) (bool, error)
	FinishMasterChiefRequest(ctx context.Context, id string, state domain.MasterChiefRequestState, reason, answerMessageID string, at time.Time) (bool, error)
	InterruptMasterChiefRequests(ctx context.Context, reason string, at time.Time) (int64, error)
	MasterChiefRequests(ctx context.Context, limit int) ([]domain.MasterChiefRequest, error)
	CreateMasterChiefIntent(ctx context.Context, in domain.MasterChiefIntent) (domain.MasterChiefIntent, bool, error)
	MasterChiefIntent(ctx context.Context, id string) (domain.MasterChiefIntent, bool, error)
	MasterChiefIntentByClientKey(ctx context.Context, clientKey string) (domain.MasterChiefIntent, bool, error)
	ConfirmMasterChiefIntent(ctx context.Context, id string, expectedVersion int64, payloadHash string, at time.Time) (bool, error)
	CloseMasterChiefIntent(ctx context.Context, id string, state domain.MasterChiefIntentState, reason string, at time.Time) (bool, error)
	FinishMasterChiefIntent(ctx context.Context, id string, state domain.MasterChiefIntentState, reason, receipt string, at time.Time) (bool, error)
	MasterChiefIntentsInState(ctx context.Context, state domain.MasterChiefIntentState, limit int) ([]domain.MasterChiefIntent, error)
	MasterChiefIntents(ctx context.Context, limit int) ([]domain.MasterChiefIntent, error)
	CreateMasterChiefConsultation(ctx context.Context, c domain.MasterChiefConsultation) (domain.MasterChiefConsultation, bool, error)
	MasterChiefConsultation(ctx context.Context, id string) (domain.MasterChiefConsultation, bool, error)
	MasterChiefConsultationByClientKey(ctx context.Context, clientKey string) (domain.MasterChiefConsultation, bool, error)
	MasterChiefConsultations(ctx context.Context, limit int) ([]domain.MasterChiefConsultation, error)
	MasterChiefConsultationsInState(ctx context.Context, state domain.MasterChiefConsultationState) ([]domain.MasterChiefConsultation, error)
	UnsummarizedMasterChiefConsultations(ctx context.Context) ([]domain.MasterChiefConsultation, error)
	ConfirmMasterChiefConsultation(ctx context.Context, id string, expectedVersion int64, payloadHash string, recorded bool, deadline, at time.Time) (bool, error)
	ClosePreparedMasterChiefConsultation(ctx context.Context, id string, state domain.MasterChiefConsultationState, reason string, at time.Time) (bool, error)
	CancelMasterChiefConsultation(ctx context.Context, id, reason string, at time.Time) (bool, error)
	SummarizeMasterChiefConsultation(ctx context.Context, id, messageID string, at time.Time) (bool, error)
	MasterChiefConsultTarget(ctx context.Context, id string) (domain.MasterChiefConsultTarget, bool, error)
	MasterChiefConsultTargetsInState(ctx context.Context, state domain.MasterChiefTargetState) ([]domain.MasterChiefConsultTarget, error)
	HoldMasterChiefConsultTarget(ctx context.Context, id, reason string, at time.Time) (bool, error)
	ClaimMasterChiefConsultTarget(ctx context.Context, id, anchorTurnID string, maxAttempts int, at time.Time) (bool, error)
	ReleaseMasterChiefConsultTarget(ctx context.Context, id, reason string, at time.Time) (bool, error)
	SubmitMasterChiefConsultTarget(ctx context.Context, id, reservationID string, at time.Time) (bool, error)
	ReopenMasterChiefConsultTarget(ctx context.Context, id, reason string, at time.Time) (bool, error)
	TimeOutMasterChiefConsultTarget(ctx context.Context, id, reason string, at time.Time) (bool, error)
	AnswerMasterChiefConsultTarget(ctx context.Context, id, messageID string, at time.Time) (bool, error)
	EndMasterChiefConsultTarget(ctx context.Context, id string, state domain.MasterChiefTargetState, reason string, at time.Time) (bool, error)
	RecoverUnsentMasterChiefConsultTargets(ctx context.Context, reason string, at time.Time) (int64, error)
	MasterChiefMessageByClientKey(ctx context.Context, threadID string, kind domain.MasterChiefAuthorKind, authorID, clientKey string) (domain.MasterChiefMessage, bool, error)
	SetMasterChiefSession(ctx context.Context, session domain.SessionID, at time.Time) (bool, error)
	MasterChiefProjects(ctx context.Context) ([]domain.ProjectID, error)
	SetMasterChiefProjects(ctx context.Context, projects []domain.ProjectID, at time.Time) error
}

// Sessions is the session read model; it never acquires a controller.
type Sessions interface {
	List(ctx context.Context, filter sessionsvc.ListFilter) ([]domain.Session, error)
}

// Deps wires a Service. LiveChat reports, from memory only, whether a Chat
// controller is running for a session.
type Deps struct {
	Store    Store
	Sessions Sessions
	LiveChat func(domain.SessionID) bool
	Clock    func() time.Time
	Logger   *slog.Logger
	// Chair runs MasterChief's confined turns; nil leaves only the deterministic briefing.
	Chair ChairRunner
	// AOVersion is this build, part of every certification.
	AOVersion string
	// ScratchDir holds self-test scratch homes.
	ScratchDir string
	// Delivery hands confirmed instructions to live project orchestrators.
	Delivery Delivery
	// Wake resumes one hibernated Chat session; nil leaves wake unavailable.
	Wake func(context.Context, domain.SessionID) error
	// Consulter asks a live orchestrator through a confined copy; nil leaves consultation unsupported.
	Consulter Consulter
	// RoundTimeout and AnswerTimeout bound a consultation, and RetryAfter spaces
	// the tries of a target that capacity or a busy source turned away; zero
	// takes the defaults.
	RoundTimeout  time.Duration
	AnswerTimeout time.Duration
	RetryAfter    time.Duration
	// Agents starts MasterChief's agent session; nil leaves it unavailable.
	Agents AgentSessions
}

// Service is the MasterChief use-case layer.
type Service struct {
	d         Deps
	mu        sync.Mutex
	running   map[string]context.CancelFunc
	certifyMu sync.Mutex
	scope     scopeCache
}

// New constructs a Service.
func New(d Deps) *Service {
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{d: d, running: map[string]context.CancelFunc{}}
}

// Caller is what the transport says about a request; nothing a body carries.
type Caller struct {
	Kind      domain.MasterChiefCallerKind
	RequestID string
}

// Status is the installation as GET /masterchief shows it.
type Status struct {
	State    domain.MasterChiefState
	Identity *domain.MasterChief
	// Projects are the projects MasterChief works on.
	Projects []domain.ProjectID
	// SessionID is MasterChief's agent session while it exists and is not terminated.
	SessionID domain.SessionID
}

// Status reads the installation. A store failure is an error, never "off".
func (s *Service) Status(ctx context.Context, caller Caller) (Status, error) {
	chief, found, err := s.authorize(ctx, caller, domain.MasterChiefActionRead)
	if err != nil {
		return Status{}, err
	}
	st := statusOf(chief, found)
	if st.Projects, err = s.d.Store.MasterChiefProjects(ctx); err != nil {
		return Status{}, apierr.InternalCause("MASTERCHIEF_UNREADABLE", "MasterChief state could not be read", err)
	}
	if chief.SessionID != "" && s.liveSession(ctx, chief.SessionID) {
		st.SessionID = chief.SessionID
	}
	return st, nil
}

// SetActive activates, pauses or resumes MasterChief. Asking for the state it is
// already in returns it unchanged; otherwise expectedVersion must be current.
func (s *Service) SetActive(ctx context.Context, caller Caller, active bool, expectedVersion int64) (Status, error) {
	action := domain.MasterChiefActionPause
	if active {
		action = domain.MasterChiefActionActivate
	}
	chief, found, err := s.authorize(ctx, caller, action)
	if err != nil {
		return Status{}, err
	}
	now := s.d.Clock()
	if !found {
		if !active {
			return Status{}, s.deny(ctx, caller, action, domain.MasterChiefReasonNotActive, 0)
		}
		if expectedVersion != 0 {
			return Status{}, versionConflict(0)
		}
		if _, err := s.d.Store.CreateMasterChief(ctx, uuid.NewString(), uuid.NewString(), now); err != nil {
			return Status{}, err
		}
	} else if chief.Active != active {
		if expectedVersion != chief.Version {
			return Status{}, versionConflict(chief.Version)
		}
		if _, err := s.d.Store.SetMasterChiefActive(ctx, active, expectedVersion, now); err != nil {
			return Status{}, err
		}
	}
	chief, found, err = s.d.Store.MasterChief(ctx)
	if err != nil {
		return Status{}, err
	}
	if !found || chief.Active != active {
		current := int64(0)
		if found {
			current = chief.Version
		}
		return Status{}, versionConflict(current)
	}
	if !active {
		s.cancelAllRequests()
	}
	s.record(ctx, caller, action, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return statusOf(chief, true), nil
}

// EgressRequest is a request to send evidence to a model provider account.
type EgressRequest struct {
	ProviderAccount string
	Harness         domain.AgentHarness
	HarnessVersion  string
	EvidenceCount   int
}

// AuthorizeEgress decides whether evidence may leave for a model: only to the
// certified harness, at a version whose self-test passed on this build, with
// the operator's consent for that provider. Every decision is recorded.
func (s *Service) AuthorizeEgress(ctx context.Context, caller Caller, req EgressRequest) error {
	chief, found, err := s.d.Store.MasterChief(ctx)
	if err != nil {
		return apierr.InternalCause("MASTERCHIEF_UNREADABLE", "MasterChief state could not be read", err)
	}
	action := domain.MasterChiefActionModelEgress
	reason := Evaluate(statusOf(chief, found).State, caller.Kind, action)
	if reason == domain.MasterChiefReasonAllowed {
		reason = s.egressReadiness(ctx, req)
	}
	allowed := reason == domain.MasterChiefReasonAllowed
	s.record(ctx, caller, action, reason, allowed, chief.Epoch, req.ProviderAccount, req.EvidenceCount)
	if !allowed {
		return &DeniedError{Action: action, Reason: reason}
	}
	return nil
}

func (s *Service) egressReadiness(ctx context.Context, req EgressRequest) domain.MasterChiefReason {
	if req.Harness != CertifiedHarness || req.HarnessVersion == "" {
		return domain.MasterChiefReasonNoCertifiedModel
	}
	cert, found, err := s.d.Store.MasterChiefCertification(ctx, req.Harness, req.HarnessVersion, s.d.AOVersion)
	if err != nil || !found || !cert.Passed {
		return domain.MasterChiefReasonNoCertifiedModel
	}
	chair, _, err := s.chair(ctx)
	if err != nil || chair.Harness != req.Harness || chair.ConsentAt == nil || chair.ConsentProvider != string(req.Harness) {
		return domain.MasterChiefReasonNoConsent
	}
	return domain.MasterChiefReasonAllowed
}

// Authorize runs the policy for an action other services of this package call.
func (s *Service) Authorize(ctx context.Context, caller Caller, action domain.MasterChiefAction) (domain.MasterChief, error) {
	chief, _, err := s.authorize(ctx, caller, action)
	return chief, err
}

func (s *Service) authorize(ctx context.Context, caller Caller, action domain.MasterChiefAction) (domain.MasterChief, bool, error) {
	chief, found, err := s.d.Store.MasterChief(ctx)
	if err != nil {
		return domain.MasterChief{}, false, apierr.InternalCause("MASTERCHIEF_UNREADABLE", "MasterChief state could not be read", err)
	}
	state := statusOf(chief, found).State
	if reason := Evaluate(state, caller.Kind, action); reason != domain.MasterChiefReasonAllowed {
		return chief, found, s.deny(ctx, caller, action, reason, chief.Epoch)
	}
	return chief, found, nil
}

// Evaluate is the action policy: caller limits first, then actions no adapter
// supports, then pause and activation. Explicit denials always win.
func Evaluate(state domain.MasterChiefState, caller domain.MasterChiefCallerKind, action domain.MasterChiefAction) domain.MasterChiefReason {
	switch caller {
	case domain.MasterChiefCallerLocal:
	case domain.MasterChiefCallerGrant:
		return domain.MasterChiefReasonScopeDenied
	case domain.MasterChiefCallerLAN:
		return domain.MasterChiefReasonChannelDenied
	default:
		return domain.MasterChiefReasonAgentCaller
	}
	switch action {
	case domain.MasterChiefActionRead, domain.MasterChiefActionActivate:
		return domain.MasterChiefReasonAllowed
	}
	switch state {
	case domain.MasterChiefActive:
		return domain.MasterChiefReasonAllowed
	case domain.MasterChiefPaused:
		switch action {
		case domain.MasterChiefActionPause, domain.MasterChiefActionInspect, domain.MasterChiefActionBriefing, domain.MasterChiefActionInboxRead,
			domain.MasterChiefActionThreadRead, domain.MasterChiefActionCapacity, domain.MasterChiefActionSetCapacity,
			domain.MasterChiefActionSetupRead, domain.MasterChiefActionSetupUpdate, domain.MasterChiefActionChairRead,
			domain.MasterChiefActionChairUpdate, domain.MasterChiefActionAskCancel,
			domain.MasterChiefActionIntentRead, domain.MasterChiefActionIntentClose:
			return domain.MasterChiefReasonAllowed
		}
		return domain.MasterChiefReasonPaused
	}
	return domain.MasterChiefReasonNotActive
}

// DeniedError is a refused MasterChief action with its safe reason.
type DeniedError struct {
	Action domain.MasterChiefAction
	Reason domain.MasterChiefReason
}

func (e *DeniedError) Error() string {
	return fmt.Sprintf("masterchief %s denied: %s", e.Action, e.Reason)
}

func (s *Service) deny(ctx context.Context, caller Caller, action domain.MasterChiefAction, reason domain.MasterChiefReason, epoch int64) error {
	s.record(ctx, caller, action, reason, false, epoch, "", 0)
	return &DeniedError{Action: action, Reason: reason}
}

// record keeps denials, mutations and egress decisions; allowed reads are not kept.
func (s *Service) record(ctx context.Context, caller Caller, action domain.MasterChiefAction, reason domain.MasterChiefReason, allowed bool, epoch int64, egressProvider string, egressCount int) {
	if allowed && !action.Mutates() && action != domain.MasterChiefActionModelEgress {
		return
	}
	err := s.d.Store.RecordMasterChiefDecision(context.WithoutCancel(ctx), domain.MasterChiefDecision{
		ID: uuid.NewString(), RequestID: caller.RequestID, Action: action, Allowed: allowed, Reason: reason,
		CallerKind: caller.Kind, Epoch: epoch, EgressProvider: egressProvider, EgressEvidenceCount: egressCount,
		CreatedAt: s.d.Clock(),
	})
	if err != nil {
		s.d.Logger.Warn("masterchief: record decision", "action", action, "reason", reason, "requestId", caller.RequestID, "error", err)
	}
}

func versionConflict(current int64) error {
	return apierr.Conflict("MASTERCHIEF_VERSION_CONFLICT", "MasterChief changed since it was read; review the current state",
		map[string]any{"currentVersion": current})
}

func statusOf(chief domain.MasterChief, found bool) Status {
	if !found {
		return Status{State: domain.MasterChiefOff}
	}
	state := domain.MasterChiefPaused
	if chief.Active {
		state = domain.MasterChiefActive
	}
	return Status{State: state, Identity: &chief}
}

// InspectPage is one page of passive project availability.
type InspectPage struct {
	Projects   []domain.ProjectAvailability
	NextCursor string
	ObservedAt time.Time
	// Total counts every project the page draws from.
	Total int
}

// Inspect reads each project's orchestrator without a controller, provider
// process, wake, queue entry, view lease or report acknowledgement.
func (s *Service) Inspect(ctx context.Context, caller Caller, cursor string, limit int) (InspectPage, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionInspect); err != nil {
		return InspectPage{}, err
	}
	return s.InspectProjects(ctx, cursor, limit)
}

// InspectProjects is Inspect for callers that already ran the policy.
func (s *Service) InspectProjects(ctx context.Context, cursor string, limit int) (InspectPage, error) {
	return s.inspectProjects(ctx, cursor, limit, nil)
}

// inspectProjects reads only the projects in only, or every project when it is nil.
func (s *Service) inspectProjects(ctx context.Context, cursor string, limit int, only []domain.ProjectID) (InspectPage, error) {
	if limit <= 0 {
		limit = DefaultPageLimit
	}
	if limit > MaxPageLimit {
		return InspectPage{}, apierr.Invalid("INVALID_LIMIT", fmt.Sprintf("limit must be between 1 and %d", MaxPageLimit), nil)
	}
	now := s.d.Clock()
	projects, err := s.d.Store.ListProjects(ctx)
	if err != nil {
		return InspectPage{}, errors.Errorf("list projects: %w", err)
	}
	if only != nil {
		projects = slices.DeleteFunc(projects, func(p domain.ProjectRecord) bool { return !slices.Contains(only, domain.ProjectID(p.ID)) })
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].ID < projects[j].ID })
	page := InspectPage{ObservedAt: now, Total: len(projects)}
	start := sort.Search(len(projects), func(i int) bool { return projects[i].ID > cursor })
	end := min(start+limit, len(projects))
	if end < len(projects) {
		page.NextCursor = projects[end-1].ID
	}
	orchestrators, listErr := s.d.Sessions.List(ctx, sessionsvc.ListFilter{OrchestratorOnly: true})
	byProject := map[domain.ProjectID][]domain.Session{}
	for _, sess := range orchestrators {
		byProject[sess.ProjectID] = append(byProject[sess.ProjectID], sess)
	}
	for _, p := range projects[start:end] {
		item := domain.ProjectAvailability{ProjectID: domain.ProjectID(p.ID), ProjectName: projectName(p), ObservedAt: now}
		if listErr != nil {
			item.Availability, item.Reason = domain.OrchestratorUncertain, "sessions_unreadable"
		} else {
			s.resolve(ctx, &item, byProject[item.ProjectID])
		}
		page.Projects = append(page.Projects, item)
	}
	if listErr != nil {
		s.d.Logger.Warn("masterchief: list orchestrators", "error", listErr)
	}
	return page, nil
}

func projectName(p domain.ProjectRecord) string {
	if name := strings.TrimSpace(p.DisplayName); name != "" {
		return name
	}
	return p.ID
}

func (s *Service) resolve(ctx context.Context, item *domain.ProjectAvailability, sessions []domain.Session) {
	var live, ended []domain.Session
	for _, sess := range sessions {
		if sess.IsTerminated {
			ended = append(ended, sess)
		} else {
			live = append(live, sess)
		}
	}
	item.Candidates = len(live)
	switch {
	case len(live) > 1:
		item.Availability, item.Reason = domain.OrchestratorUncertain, "ambiguous_candidates"
		return
	case len(live) == 0 && len(ended) == 0:
		item.Availability, item.Reason = domain.OrchestratorAbsent, "no_orchestrator"
		return
	case len(live) == 0:
		sort.Slice(ended, func(i, j int) bool { return ended[i].UpdatedAt.After(ended[j].UpdatedAt) })
		item.Availability, item.Reason = domain.OrchestratorStopped, "terminated"
		item.Orchestrator = s.target(ctx, ended[0], false)
		return
	}
	sess := live[0]
	item.Availability, item.Reason = s.classify(sess)
	item.Orchestrator = s.target(ctx, sess, true)
}

func (s *Service) classify(sess domain.Session) (domain.OrchestratorAvailability, string) {
	switch {
	case sess.MovedTo != nil:
		return domain.OrchestratorStopped, "moved"
	case sess.ProvisionState == domain.SessionProvisionFailed:
		return domain.OrchestratorStopped, "start_failed"
	case sess.ProvisionState == domain.SessionProvisionProvisioning:
		return domain.OrchestratorUncertain, "starting"
	case sess.StatusReadiness != "" && sess.StatusReadiness != "ready":
		return domain.OrchestratorUncertain, "status_" + sess.StatusReadiness
	case domain.NormalizeSessionMode(sess.Mode) != domain.SessionModeChat:
		return domain.OrchestratorUnsupported, "terminal_mode"
	case sess.Parked != nil:
		return domain.OrchestratorCold, "parked"
	case sess.HibernatedAt != nil:
		return domain.OrchestratorCold, "hibernated"
	}
	switch sess.Status {
	case domain.StatusExited, domain.StatusTerminated:
		return domain.OrchestratorStopped, "exited"
	case domain.StatusParked:
		return domain.OrchestratorCold, "parked"
	case domain.StatusNoSignal:
		return domain.OrchestratorUncertain, "no_signal"
	}
	if s.d.LiveChat == nil || !s.d.LiveChat(sess.ID) {
		return domain.OrchestratorCold, "no_live_controller"
	}
	switch sess.Status {
	case domain.StatusWorking:
		return domain.OrchestratorBusy, "working"
	case domain.StatusNeedsInput:
		return domain.OrchestratorBusy, "waiting_input"
	}
	return domain.OrchestratorAvailable, "idle"
}

func (s *Service) target(ctx context.Context, sess domain.Session, withProvider bool) *domain.OrchestratorTarget {
	t := &domain.OrchestratorTarget{
		SessionID: sess.ID, Generation: fmt.Sprintf("%s:%d", sess.ID, sess.CleanupGeneration),
		Harness: sess.Harness, Mode: domain.NormalizeSessionMode(sess.Mode), Status: sess.Status,
		EvidenceAt: latest(sess.UpdatedAt, sess.Activity.LastActivityAt),
	}
	if !withProvider || t.Mode != domain.SessionModeChat {
		return t
	}
	conv, err := s.d.Store.ConversationForSession(ctx, sess.ID)
	if err != nil {
		return t
	}
	if conv.ActiveBranchID != "" {
		if branch, err := s.d.Store.ConversationBranch(ctx, conv.ID, conv.ActiveBranchID); err == nil && (branch.SessionID == "" || branch.SessionID == sess.ID) {
			t.ProviderConversationID = branch.ProviderConversationID
		}
	}
	if turnID, at, found, err := s.d.Store.LatestFinishedProviderTurn(ctx, conv.ID, sess.ID); err == nil && found {
		t.LatestFinishedProviderTurnID, t.LatestFinishedTurnAt = turnID, at
	}
	return t
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
