package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/masterchief"
)

// MasterChiefCapabilityVersion is the version of the /masterchief contract this daemon serves.
const MasterChiefCapabilityVersion = 6

// MasterChiefService is the controller-facing MasterChief contract.
type MasterChiefService interface {
	Status(ctx context.Context, caller masterchief.Caller) (masterchief.Status, error)
	Scope(ctx context.Context) (masterchief.Scope, error)
	SetProjects(ctx context.Context, caller masterchief.Caller, projects []domain.ProjectID) (masterchief.Status, error)
	StartAgentSession(ctx context.Context, caller masterchief.Caller, req masterchief.StartAgent) (masterchief.Status, error)
	SetActive(ctx context.Context, caller masterchief.Caller, active bool, expectedVersion int64) (masterchief.Status, error)
	Inspect(ctx context.Context, caller masterchief.Caller, cursor string, limit int) (masterchief.InspectPage, error)
	Briefing(ctx context.Context, caller masterchief.Caller, cursor string, limit int) (masterchief.BriefingPage, error)
	Source(ctx context.Context, caller masterchief.Caller, session domain.SessionID) ([]domain.SourceReport, error)
	Inbox(ctx context.Context, caller masterchief.Caller) (masterchief.InboxPage, error)
	UpdateInbox(ctx context.Context, caller masterchief.Caller, id string, action masterchief.InboxAction, expectedVersion int64, snoozeUntil *time.Time) (masterchief.InboxEntry, error)
	Messages(ctx context.Context, caller masterchief.Caller, threadID string, cursor masterchief.MessageCursor) (masterchief.MessagePage, error)
	PostMessage(ctx context.Context, caller masterchief.Caller, threadID string, in masterchief.PostMessage) (masterchief.MessageReceipt, error)
	Capacity(ctx context.Context, caller masterchief.Caller) (masterchief.CapacityView, error)
	SetCapacity(ctx context.Context, caller masterchief.Caller, c domain.MasterChiefCapacity, expectedVersion int64) (masterchief.CapacityView, error)
	Setup(ctx context.Context, caller masterchief.Caller) (masterchief.SetupView, error)
	SetSetup(ctx context.Context, caller masterchief.Caller, update masterchief.SetupUpdate, expectedVersion int64) (masterchief.SetupView, error)
	DecideGroup(ctx context.Context, caller masterchief.Caller, proposalKey string, accept bool) (masterchief.SetupView, error)
	Chair(ctx context.Context, caller masterchief.Caller) (masterchief.ChairView, error)
	SetChair(ctx context.Context, caller masterchief.Caller, update masterchief.ChairUpdate, expectedVersion int64) (masterchief.ChairView, error)
	Certify(ctx context.Context, caller masterchief.Caller) (masterchief.ChairView, error)
	Requests(ctx context.Context, caller masterchief.Caller, limit int) ([]domain.MasterChiefRequest, error)
	Ask(ctx context.Context, caller masterchief.Caller, req masterchief.AskRequest) (domain.MasterChiefRequest, bool, error)
	CancelRequest(ctx context.Context, caller masterchief.Caller, id string) (domain.MasterChiefRequest, error)
	PrepareInstruction(ctx context.Context, caller masterchief.Caller, req masterchief.PrepareInstruction) (masterchief.IntentView, bool, error)
	PrepareWake(ctx context.Context, caller masterchief.Caller, req masterchief.PrepareWake) (masterchief.WakeOffer, error)
	ConfirmIntent(ctx context.Context, caller masterchief.Caller, id string, decision masterchief.Confirm) (masterchief.IntentView, error)
	CancelIntent(ctx context.Context, caller masterchief.Caller, id string) (masterchief.IntentView, error)
	ReconcileIntent(ctx context.Context, caller masterchief.Caller, id string) (masterchief.IntentView, error)
	Consultations(ctx context.Context, caller masterchief.Caller, limit int) ([]domain.MasterChiefConsultation, error)
	PrepareConsultation(ctx context.Context, caller masterchief.Caller, req masterchief.PrepareConsultation) (domain.MasterChiefConsultation, bool, error)
	Consultation(ctx context.Context, caller masterchief.Caller, id string) (domain.MasterChiefConsultation, error)
	ConfirmConsultation(ctx context.Context, caller masterchief.Caller, id string, req masterchief.ConfirmConsultation) (domain.MasterChiefConsultation, error)
	CancelConsultation(ctx context.Context, caller masterchief.Caller, id string) (domain.MasterChiefConsultation, error)
	Intent(ctx context.Context, caller masterchief.Caller, id string) (masterchief.IntentView, error)
	Intents(ctx context.Context, caller masterchief.Caller, limit int) ([]masterchief.IntentView, error)
}

// MasterChiefController owns /masterchief: the optional command center of this daemon.
type MasterChiefController struct{ Svc MasterChiefService }

// Register mounts the MasterChief routes.
func (c *MasterChiefController) Register(r chi.Router) {
	r.Get("/masterchief", c.status)
	r.Put("/masterchief", c.setActive)
	r.Put("/masterchief/projects", c.setProjects)
	r.Post("/masterchief/agent", c.startAgent)
	r.Get("/masterchief/availability", c.availability)
	r.Get("/masterchief/briefing", c.briefing)
	r.Get("/masterchief/sources/{sessionId}", c.source)
	r.Get("/masterchief/inbox", c.inbox)
	r.Put("/masterchief/inbox/{id}", c.updateInbox)
	r.Get("/masterchief/threads/{threadId}/messages", c.messages)
	r.Post("/masterchief/threads/{threadId}/messages", c.postMessage)
	r.Get("/masterchief/capacity", c.capacity)
	r.Put("/masterchief/capacity", c.setCapacity)
	r.Get("/masterchief/setup", c.setup)
	r.Put("/masterchief/setup", c.setSetup)
	r.Post("/masterchief/setup/groups", c.decideGroup)
	r.Get("/masterchief/chair", c.chair)
	r.Put("/masterchief/chair", c.setChair)
	r.Post("/masterchief/chair/self-test", c.certify)
	r.Get("/masterchief/requests", c.requests)
	r.Post("/masterchief/requests", c.ask)
	r.Post("/masterchief/requests/{requestId}/cancel", c.cancelRequest)
	c.registerIntents(r)
	c.registerConsultations(r)
}

func (c *MasterChiefController) registerIntents(r chi.Router) {
	r.Get("/masterchief/intents", c.intents)
	r.Post("/masterchief/instructions", c.prepareInstruction)
	r.Post("/masterchief/wakes", c.prepareWake)
	r.Get("/masterchief/intents/{intentId}", c.intent)
	r.Post("/masterchief/intents/{intentId}/confirm", c.confirmIntent)
	r.Post("/masterchief/intents/{intentId}/cancel", c.cancelIntent)
	r.Post("/masterchief/intents/{intentId}/reconcile", c.reconcileIntent)
}

func (c *MasterChiefController) registerConsultations(r chi.Router) {
	r.Get("/masterchief/consultations", c.consultations)
	r.Post("/masterchief/consultations", c.prepareConsultation)
	r.Get("/masterchief/consultations/{consultationId}", c.consultation)
	r.Post("/masterchief/consultations/{consultationId}/confirm", c.confirmConsultation)
	r.Post("/masterchief/consultations/{consultationId}/cancel", c.cancelConsultation)
}

// masterChiefCaller classifies a request from transport facts alone. A caller
// header can only narrow what a request may do, never widen it.
func masterChiefCaller(r *http.Request) masterchief.Caller {
	ctx := r.Context()
	kind := domain.MasterChiefCallerLocal
	switch {
	case access.CallerFrom(ctx).Grant != nil:
		kind = domain.MasterChiefCallerGrant
	case requestscope.IsLAN(ctx) || requestscope.CredentialFrom(ctx).Kind != "":
		kind = domain.MasterChiefCallerLAN
	case fromAgent(r):
		kind = domain.MasterChiefCallerAgent
	}
	return masterchief.Caller{Kind: kind, RequestID: middleware.GetReqID(ctx)}
}

func (c *MasterChiefController) status(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief")
		return
	}
	st, err := c.Svc.Status(r.Context(), masterChiefCaller(r))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefResponse(st))
}

func (c *MasterChiefController) setActive(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPut, "/api/v1/masterchief")
		return
	}
	var req SetMasterChiefRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Active == nil || req.ExpectedVersion < 0 {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST",
			"The body needs active (true or false) and expectedVersion, and nothing else", nil)
		return
	}
	st, err := c.Svc.SetActive(r.Context(), masterChiefCaller(r), *req.Active, req.ExpectedVersion)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefResponse(st))
}

func (c *MasterChiefController) setProjects(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPut, "/api/v1/masterchief/projects")
		return
	}
	var req SetMasterChiefProjectsRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST", "The body needs projects, a list of project ids", nil)
		return
	}
	st, err := c.Svc.SetProjects(r.Context(), masterChiefCaller(r), projectIDs(req.Projects))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefResponse(st))
}

func (c *MasterChiefController) startAgent(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/agent")
		return
	}
	var req StartMasterChiefAgentRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST", "The body needs harness and projects", nil)
		return
	}
	st, err := c.Svc.StartAgentSession(r.Context(), masterChiefCaller(r), masterchief.StartAgent{
		Harness: domain.AgentHarness(req.Harness), Model: req.Model, Effort: req.Effort, Mode: req.Mode, Permissions: domain.PermissionMode(req.Permissions),
		Projects: projectIDs(req.Projects),
	})
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefResponse(st))
}

func projectIDs(ids []string) []domain.ProjectID {
	out := make([]domain.ProjectID, len(ids))
	for i, id := range ids {
		out[i] = domain.ProjectID(id)
	}
	return out
}

func (c *MasterChiefController) availability(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/availability")
		return
	}
	limit, ok := masterChiefLimit(w, r)
	if !ok {
		return
	}
	page, err := c.Svc.Inspect(r.Context(), masterChiefCaller(r), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	out := MasterChiefAvailabilityResponse{ObservedAt: page.ObservedAt, Total: page.Total, NextCursor: page.NextCursor,
		Projects: make([]MasterChiefProjectAvailability, len(page.Projects))}
	for i, p := range page.Projects {
		out.Projects[i] = masterChiefProjectAvailability(p)
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *MasterChiefController) briefing(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/briefing")
		return
	}
	limit, ok := masterChiefLimit(w, r)
	if !ok {
		return
	}
	page, err := c.Svc.Briefing(r.Context(), masterChiefCaller(r), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	out := MasterChiefBriefingResponse{ObservedAt: page.ObservedAt, Total: page.Total, NextCursor: page.NextCursor, Partial: page.Partial,
		Projects: make([]MasterChiefBriefingProject, len(page.Projects)), NeedsYou: make([]MasterChiefBriefingWorker, len(page.NeedsYou))}
	for i, p := range page.Projects {
		out.Projects[i] = MasterChiefBriefingProject{
			MasterChiefProjectAvailability: masterChiefProjectAvailability(p.ProjectAvailability),
			Reports:                        p.Reports, Workers: p.Workers, LatestReportAt: p.LatestReportAt,
			Counts: MasterChiefBriefingCounts{Urgent: p.Counts.Urgent, Decision: p.Counts.Decision,
				Informational: p.Counts.Informational, Background: p.Counts.Background, NoReport: p.Counts.NoReport},
		}
	}
	for i, n := range page.NeedsYou {
		out.NeedsYou[i] = MasterChiefBriefingWorker{SessionID: string(n.SessionID), SessionName: n.SessionName, ProjectID: string(n.ProjectID),
			ProjectName: n.ProjectName, Owner: n.Owner, Category: string(n.Category), ReportID: n.ReportID,
			ReportState: string(n.ReportState), Summary: n.Summary, ReportedAt: n.ReportedAt}
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *MasterChiefController) source(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/sources/{sessionId}")
		return
	}
	session := domain.SessionID(chi.URLParam(r, "sessionId"))
	reports, err := c.Svc.Source(r.Context(), masterChiefCaller(r), session)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	out := MasterChiefSourceResponse{SessionID: string(session), Reports: make([]MasterChiefSourceReport, len(reports))}
	for i, rep := range reports {
		out.Reports[i] = MasterChiefSourceReport{ID: rep.ID, State: string(rep.State), Note: rep.Note, CreatedAt: rep.CreatedAt, RepeatCount: rep.RepeatCount}
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *MasterChiefController) inbox(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/inbox")
		return
	}
	page, err := c.Svc.Inbox(r.Context(), masterChiefCaller(r))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	out := MasterChiefInboxResponse{ObservedAt: page.ObservedAt, Ingested: page.Ingested, Partial: page.Partial,
		Items: make([]MasterChiefInboxItem, len(page.Items))}
	for i, item := range page.Items {
		out.Items[i] = masterChiefInboxItem(item)
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *MasterChiefController) updateInbox(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPut, "/api/v1/masterchief/inbox/{id}")
		return
	}
	var req UpdateMasterChiefInboxItemRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Action == "" || req.ExpectedVersion == nil || *req.ExpectedVersion < 1 {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST",
			"The body needs action and expectedVersion, and snoozeUntil only to snooze", nil)
		return
	}
	item, err := c.Svc.UpdateInbox(r.Context(), masterChiefCaller(r), chi.URLParam(r, "id"), masterchief.InboxAction(req.Action), *req.ExpectedVersion, req.SnoozeUntil)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefInboxItem(item))
}

func (c *MasterChiefController) messages(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/threads/{threadId}/messages")
		return
	}
	cursor, ok := masterChiefMessageCursor(w, r)
	if !ok {
		return
	}
	page, err := c.Svc.Messages(r.Context(), masterChiefCaller(r), chi.URLParam(r, "threadId"), cursor)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	out := MasterChiefMessagesResponse{ThreadID: page.ThreadID, Head: page.Head, HasOlder: page.HasOlder, HasNewer: page.HasNewer,
		Resync: page.Resync, Messages: make([]MasterChiefMessage, len(page.Messages))}
	for i, m := range page.Messages {
		out.Messages[i] = masterChiefMessage(m)
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func masterChiefMessageCursor(w http.ResponseWriter, r *http.Request) (masterchief.MessageCursor, bool) {
	var cursor masterchief.MessageCursor
	query := r.URL.Query()
	for name, dst := range map[string]**int64{"after": &cursor.After, "before": &cursor.Before} {
		raw := query.Get(name)
		if raw == "" {
			continue
		}
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MESSAGE_CURSOR", name+" must be a sequence number", nil)
			return cursor, false
		}
		*dst = &v
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > masterchief.MaxMessagePage {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_LIMIT", "limit must be between 1 and 200", nil)
			return cursor, false
		}
		cursor.Limit = limit
	}
	return cursor, true
}

func (c *MasterChiefController) postMessage(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/threads/{threadId}/messages")
		return
	}
	var req PostMasterChiefMessageRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.ClientKey == "" || req.Text == "" {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST",
			"The body needs clientKey and text, and replyToId only to reply", nil)
		return
	}
	receipt, err := c.Svc.PostMessage(r.Context(), masterChiefCaller(r), chi.URLParam(r, "threadId"),
		masterchief.PostMessage{ClientKey: req.ClientKey, Text: req.Text, ReplyToID: req.ReplyToID})
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	status := http.StatusOK
	if receipt.Created {
		status = http.StatusCreated
	}
	envelope.WriteJSON(w, status, MasterChiefMessageReceipt{Message: masterChiefMessage(receipt.Message), Created: receipt.Created})
}

func masterChiefMessage(m domain.MasterChiefMessage) MasterChiefMessage {
	out := MasterChiefMessage{ID: m.ID, ThreadID: m.ThreadID, Sequence: m.Sequence, AuthorKind: string(m.AuthorKind),
		AuthorLabel: m.AuthorLabel, ReplyToID: m.ReplyToID, Channel: m.Channel, Text: m.Text, CreatedAt: m.CreatedAt}
	if m.AuthorKind == domain.MasterChiefAuthorOperator {
		out.ClientKey = m.ClientKey
	}
	if m.ProvenanceJSON != "" {
		var p domain.MasterChiefProvenance
		if json.Unmarshal([]byte(m.ProvenanceJSON), &p) == nil {
			out.Provenance = &MasterChiefProvenance{ConsultationID: p.ConsultationID, TargetID: p.TargetID, ProjectID: string(p.ProjectID),
				SessionID: string(p.SessionID), Generation: p.Generation, AnchorTurnID: p.AnchorTurnID, Via: p.Via, Late: p.Late}
		}
	}
	if m.ClaimsJSON != "" {
		var claims []masterchief.Claim
		if json.Unmarshal([]byte(m.ClaimsJSON), &claims) == nil {
			for _, claim := range claims {
				dto := MasterChiefClaim{Text: claim.Text, Kind: claim.Kind, Evidence: make([]MasterChiefEvidence, 0, len(claim.Evidence))}
				for _, e := range claim.Evidence {
					dto.Evidence = append(dto.Evidence, MasterChiefEvidence{ID: e.ID, Kind: e.Kind, ProjectID: string(e.ProjectID), ProjectName: e.ProjectName,
						SessionID: string(e.SessionID), SessionName: e.SessionName, ReportID: e.ReportID, State: e.State, At: e.At})
				}
				out.Claims = append(out.Claims, dto)
			}
		}
	}
	return out
}

func (c *MasterChiefController) capacity(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/capacity")
		return
	}
	view, err := c.Svc.Capacity(r.Context(), masterChiefCaller(r))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefCapacity(view))
}

func (c *MasterChiefController) setCapacity(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPut, "/api/v1/masterchief/capacity")
		return
	}
	var req SetMasterChiefCapacityRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.ExpectedVersion == nil || *req.ExpectedVersion < 0 {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST",
			"The body needs expectedVersion, maxConcurrent, windowUnits and windowMinutes, and spendCeilingCents only to require one", nil)
		return
	}
	view, err := c.Svc.SetCapacity(r.Context(), masterChiefCaller(r), domain.MasterChiefCapacity{
		MaxConcurrent: req.MaxConcurrent, WindowUnits: req.WindowUnits, Window: time.Duration(req.WindowMinutes) * time.Minute,
		SpendCeilingCents: req.SpendCeilingCents,
	}, *req.ExpectedVersion)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefCapacity(view))
}

func masterChiefCapacity(v masterchief.CapacityView) MasterChiefCapacityResponse {
	out := MasterChiefCapacityResponse{
		Limits: MasterChiefCapacityLimits{MaxConcurrent: v.Capacity.MaxConcurrent, WindowUnits: v.Capacity.WindowUnits,
			WindowMinutes: int(v.Capacity.Window / time.Minute), SpendCeilingCents: v.Capacity.SpendCeilingCents, Version: v.Capacity.Version},
		Bounds: MasterChiefCapacityBounds{MaxConcurrent: masterchief.MaxConcurrentBound, MaxWindowUnits: masterchief.MaxWindowUnitsBound,
			MinWindowMinutes: int(masterchief.MinWindow / time.Minute), MaxWindowMinutes: int(masterchief.MaxWindow / time.Minute)},
		Saved: v.Saved, WindowStart: v.WindowStart, WindowEnd: v.WindowEnd, Active: v.Active, WindowUsed: v.WindowUsed,
		Hold: string(v.Hold), ResumesAt: v.ResumesAt, Work: make([]MasterChiefWork, len(v.Work)),
	}
	for i, w := range v.Work {
		out.Work[i] = MasterChiefWork{ID: w.ID, Purpose: w.Purpose, Units: w.Units, State: string(w.State), WindowStart: w.WindowStart,
			UsageKnown: w.UsageKnown, InputTokens: w.InputTokens, OutputTokens: w.OutputTokens, Reason: w.Reason,
			CreatedAt: w.CreatedAt, StartedAt: w.StartedAt, FinishedAt: w.FinishedAt}
	}
	return out
}

func masterChiefInboxItem(e masterchief.InboxEntry) MasterChiefInboxItem {
	return MasterChiefInboxItem{ID: e.ID, ProjectID: string(e.ProjectID), ProjectName: e.ProjectName, SessionID: string(e.SessionID),
		SessionName: e.SessionName, Owner: e.Owner, Revision: e.Revision, ReportState: string(e.ReportState), Category: string(e.Category),
		State: string(e.State), Effective: string(e.Effective), SnoozeUntil: e.SnoozeUntil, Explanation: string(e.Explanation),
		Version: e.Version, SourceAt: e.SourceAt, FirstSeenAt: e.FirstSeenAt, UpdatedAt: e.UpdatedAt, ResolvedAt: e.ResolvedAt}
}

func masterChiefLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return 0, true
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > masterchief.MaxPageLimit {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_LIMIT", "limit must be between 1 and 100", nil)
		return 0, false
	}
	return limit, true
}

// writeMasterChiefError answers a refused action with its safe reason only.
func writeMasterChiefError(w http.ResponseWriter, r *http.Request, err error) {
	var denied *masterchief.DeniedError
	if errors.As(err, &denied) {
		envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "MASTERCHIEF_DENIED", "MasterChief refused this action",
			map[string]any{"reason": string(denied.Reason), "action": string(denied.Action)})
		return
	}
	var held *masterchief.HeldError
	if errors.As(err, &held) {
		details := map[string]any{"reason": string(held.Reason)}
		if held.ResumesAt != nil {
			details["resumesAt"] = held.ResumesAt.UTC().Format(time.RFC3339)
		}
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "MASTERCHIEF_HELD", "MasterChief is holding new work", details)
		return
	}
	var ambiguous *masterchief.AmbiguousError
	if errors.As(err, &ambiguous) {
		candidates := make([]map[string]string, 0, len(ambiguous.Candidates))
		for _, c := range ambiguous.Candidates {
			candidates = append(candidates, map[string]string{"projectId": string(c.ProjectID), "projectName": c.ProjectName})
		}
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "MASTERCHIEF_TARGET_AMBIGUOUS",
			"Choose the one project this instruction is for", map[string]any{"candidates": candidates})
		return
	}
	var target *masterchief.TargetError
	if errors.As(err, &target) {
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "MASTERCHIEF_TARGET_UNAVAILABLE",
			"The project's orchestrator cannot take this now", map[string]any{
				"reason": target.Reason, "availability": string(target.Availability), "wake": string(target.Wake),
				"projectId": string(target.ProjectID), "projectName": target.ProjectName})
		return
	}
	var staleConsult *masterchief.ConsultationStaleError
	if errors.As(err, &staleConsult) {
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "MASTERCHIEF_CONSULTATION_STALE",
			"This question changed since it was shown; review it again", map[string]any{
				"state": string(staleConsult.Consultation.State), "reason": staleConsult.Consultation.Reason,
				"currentVersion": staleConsult.Consultation.Version})
		return
	}
	var stale *masterchief.StaleError
	if errors.As(err, &stale) {
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "MASTERCHIEF_INTENT_STALE",
			"This action changed since it was shown; review it again", map[string]any{
				"state": string(stale.Intent.State), "reason": stale.Intent.Reason, "currentVersion": stale.Intent.Version})
		return
	}
	envelope.WriteErrorWithCode(w, r, err, "MASTERCHIEF_FAILED", "MasterChief could not complete the request")
}

func masterChiefResponse(st masterchief.Status) MasterChiefResponse {
	out := MasterChiefResponse{
		Capability: MasterChiefCapability{Version: MasterChiefCapabilityVersion},
		State:      string(st.State),
		Adapters: []MasterChiefAdapter{
			{Kind: "consultation", Available: true},
			{Kind: "model", Available: false, Reason: string(domain.MasterChiefReasonNoCertifiedModel)},
		},
	}
	out.Projects = make([]string, len(st.Projects))
	for i, p := range st.Projects {
		out.Projects[i] = string(p)
	}
	if id := st.Identity; id != nil {
		out.SessionID = string(id.SessionID)
		out.Identity = &MasterChiefIdentity{ChiefID: id.ChiefID, HomeThreadID: id.HomeThreadID, Version: id.Version,
			Epoch: id.Epoch, ActivatedAt: id.ActivatedAt, PausedAt: id.PausedAt, CreatedAt: id.CreatedAt}
	}
	return out
}

func masterChiefProjectAvailability(p domain.ProjectAvailability) MasterChiefProjectAvailability {
	out := MasterChiefProjectAvailability{ProjectID: string(p.ProjectID), ProjectName: p.ProjectName,
		Availability: string(p.Availability), Reason: p.Reason, Candidates: p.Candidates, ObservedAt: p.ObservedAt}
	if t := p.Orchestrator; t != nil {
		out.Orchestrator = &MasterChiefOrchestrator{SessionID: string(t.SessionID), Generation: t.Generation,
			Harness: string(t.Harness), Mode: string(t.Mode), Status: string(t.Status), EvidenceAt: t.EvidenceAt,
			LatestFinishedTurnAt: t.LatestFinishedTurnAt}
	}
	return out
}

func decodeMasterChiefBody(w http.ResponseWriter, r *http.Request, limit int64, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST",
			"The body has an unknown field or is not valid JSON", nil)
		return false
	}
	return true
}

func (c *MasterChiefController) setup(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/setup")
		return
	}
	view, err := c.Svc.Setup(r.Context(), masterChiefCaller(r))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefSetup(view))
}

func (c *MasterChiefController) setSetup(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPut, "/api/v1/masterchief/setup")
		return
	}
	var req SetMasterChiefSetupRequest
	if !decodeMasterChiefBody(w, r, 16<<10, &req) {
		return
	}
	if req.ExpectedVersion == nil || *req.ExpectedVersion < 0 {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST", "expectedVersion is required", nil)
		return
	}
	view, err := c.Svc.SetSetup(r.Context(), masterChiefCaller(r), masterchief.SetupUpdate{
		Step: domain.MasterChiefSetupStep(req.Step), Goals: req.Goals, QuietStart: req.QuietStart, QuietEnd: req.QuietEnd,
		Landing: domain.MasterChiefLanding(req.Landing), HistoryScope: req.HistoryScope, Skip: req.Skip, Complete: req.Complete,
	}, *req.ExpectedVersion)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefSetup(view))
}

func (c *MasterChiefController) decideGroup(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/setup/groups")
		return
	}
	var req DecideMasterChiefGroupRequest
	if !decodeMasterChiefBody(w, r, 4096, &req) {
		return
	}
	if req.ProposalKey == "" || (req.Decision != "accept" && req.Decision != "reject") {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST", "The body needs proposalKey and decision accept or reject", nil)
		return
	}
	view, err := c.Svc.DecideGroup(r.Context(), masterChiefCaller(r), req.ProposalKey, req.Decision == "accept")
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefSetup(view))
}

func masterChiefSetup(v masterchief.SetupView) MasterChiefSetupResponse {
	out := MasterChiefSetupResponse{
		Saved: v.Saved, Version: v.Setup.Version, Step: string(v.Setup.Step), Goals: v.Setup.Goals, QuietStart: v.Setup.QuietStart,
		QuietEnd: v.Setup.QuietEnd, Landing: string(v.Setup.Landing), HistoryScope: v.Setup.HistoryScope,
		SkippedAt: v.Setup.SkippedAt, CompletedAt: v.Setup.CompletedAt,
		Projects: make([]MasterChiefSetupProject, 0, len(v.Projects)), Proposals: make([]MasterChiefGroupProposal, 0, len(v.Proposals)),
		Groups: make([]MasterChiefGroup, 0, len(v.Groups)),
		Coverage: MasterChiefCoverage{Scope: v.Coverage.Scope, Projects: v.Coverage.Projects, Covered: v.Coverage.Covered,
			Complete: v.Coverage.Complete, Incomplete: make([]MasterChiefCoverageGap, 0, len(v.Coverage.Incomplete)),
			Archived: "not_processed", CheckedAt: v.Coverage.CheckedAt},
	}
	current := map[string]time.Time{}
	for _, p := range v.Projects {
		out.Projects = append(out.Projects, MasterChiefSetupProject{ProjectID: string(p.ProjectID), Name: p.Name,
			RegisteredAt: p.RegisteredAt, ActiveSessions: p.ActiveSessions, Group: p.Group})
		current[string(p.ProjectID)] = p.RegisteredAt
		if reason, gap := v.Coverage.Incomplete[p.ProjectID]; gap {
			out.Coverage.Incomplete = append(out.Coverage.Incomplete, MasterChiefCoverageGap{ProjectID: string(p.ProjectID), Reason: reason})
		}
	}
	for _, p := range v.Proposals {
		ids := make([]string, 0, len(p.Projects))
		for _, id := range p.Projects {
			ids = append(ids, string(id))
		}
		out.Proposals = append(out.Proposals, MasterChiefGroupProposal{Key: p.Key, Name: p.Name, ProjectIDs: ids})
	}
	for _, g := range v.Groups {
		ids := []string{}
		for _, m := range g.Projects {
			if at, ok := current[string(m.ProjectID)]; ok && at.Equal(m.RegisteredAt.UTC()) {
				ids = append(ids, string(m.ProjectID))
			}
		}
		out.Groups = append(out.Groups, MasterChiefGroup{ID: g.ID, Name: g.Name, State: g.State, DecidedAt: g.DecidedAt, ProjectIDs: ids})
	}
	return out
}

func (c *MasterChiefController) chair(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/chair")
		return
	}
	view, err := c.Svc.Chair(r.Context(), masterChiefCaller(r))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefChair(view))
}

func (c *MasterChiefController) setChair(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPut, "/api/v1/masterchief/chair")
		return
	}
	var req SetMasterChiefChairRequest
	if !decodeMasterChiefBody(w, r, 4096, &req) {
		return
	}
	if req.ExpectedVersion == nil || *req.ExpectedVersion < 0 {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST", "expectedVersion is required", nil)
		return
	}
	view, err := c.Svc.SetChair(r.Context(), masterChiefCaller(r), masterchief.ChairUpdate{
		Harness: domain.AgentHarness(req.Harness), Model: req.Model, Consent: req.Consent,
	}, *req.ExpectedVersion)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefChair(view))
}

func (c *MasterChiefController) certify(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/chair/self-test")
		return
	}
	view, err := c.Svc.Certify(r.Context(), masterChiefCaller(r))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefChair(view))
}

func masterChiefChair(v masterchief.ChairView) MasterChiefChairResponse {
	supported := make([]string, 0, len(v.Supported))
	for _, h := range v.Supported {
		supported = append(supported, string(h))
	}
	out := MasterChiefChairResponse{
		Saved: v.Saved, Version: v.Chair.Version, Harness: string(v.Chair.Harness), Model: v.Chair.Model, Supported: supported,
		Consented: v.Consented(), HarnessVersion: v.HarnessVersion, Certification: v.Certification, Detail: v.Detail, CheckedAt: v.CheckedAt,
	}
	if out.Consented {
		out.ConsentAt = v.Chair.ConsentAt
	}
	return out
}

func (c *MasterChiefController) requests(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/requests")
		return
	}
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_LIMIT", "limit must be a positive number", nil)
			return
		}
		limit = n
	}
	list, err := c.Svc.Requests(r.Context(), masterChiefCaller(r), limit)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	out := MasterChiefRequestsResponse{Requests: make([]MasterChiefRequest, 0, len(list))}
	for _, req := range list {
		out.Requests = append(out.Requests, masterChiefRequest(req))
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *MasterChiefController) ask(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/requests")
		return
	}
	var req AskMasterChiefRequest
	if !decodeMasterChiefBody(w, r, 4096, &req) {
		return
	}
	stored, created, err := c.Svc.Ask(r.Context(), masterChiefCaller(r), masterchief.AskRequest{ClientKey: req.ClientKey, MessageID: req.MessageID})
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	envelope.WriteJSON(w, status, MasterChiefRequestReceipt{Request: masterChiefRequest(stored), Created: created})
}

func (c *MasterChiefController) cancelRequest(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/requests/{requestId}/cancel")
		return
	}
	stored, err := c.Svc.CancelRequest(r.Context(), masterChiefCaller(r), chi.URLParam(r, "requestId"))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefRequest(stored))
}

func masterChiefRequest(r domain.MasterChiefRequest) MasterChiefRequest {
	return MasterChiefRequest{
		ID: r.ID, ClientKey: r.ClientKey, QuestionMessageID: r.QuestionMessageID, State: string(r.State), Reason: r.Reason,
		AnswerMessageID: r.AnswerMessageID, Harness: string(r.Harness), Model: r.Model, HarnessVersion: r.HarnessVersion,
		EvidenceCount: r.EvidenceCount, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, FinishedAt: r.FinishedAt,
	}
}

func (c *MasterChiefController) intents(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/intents")
		return
	}
	limit, ok := masterChiefLimit(w, r)
	if !ok {
		return
	}
	list, err := c.Svc.Intents(r.Context(), masterChiefCaller(r), limit)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	out := MasterChiefIntentsResponse{Intents: make([]MasterChiefIntent, 0, len(list))}
	for _, v := range list {
		out.Intents = append(out.Intents, masterChiefIntent(v))
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *MasterChiefController) prepareInstruction(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/instructions")
		return
	}
	var req PrepareMasterChiefInstructionRequest
	if !decodeMasterChiefBody(w, r, 4096, &req) {
		return
	}
	view, created, err := c.Svc.PrepareInstruction(r.Context(), masterChiefCaller(r), masterchief.PrepareInstruction{
		ClientKey: req.ClientKey, MessageID: req.MessageID, ProjectID: domain.ProjectID(req.ProjectID),
	})
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	envelope.WriteJSON(w, status, MasterChiefIntentReceipt{Intent: masterChiefIntent(view), Created: created})
}

func (c *MasterChiefController) prepareWake(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/wakes")
		return
	}
	var req PrepareMasterChiefWakeRequest
	if !decodeMasterChiefBody(w, r, 4096, &req) {
		return
	}
	offer, err := c.Svc.PrepareWake(r.Context(), masterChiefCaller(r), masterchief.PrepareWake{
		ClientKey: req.ClientKey, ProjectID: domain.ProjectID(req.ProjectID), RequestID: req.RequestID,
	})
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	out := MasterChiefWakeOffer{ProjectID: string(offer.ProjectID), ProjectName: offer.ProjectName, Kind: string(offer.Kind),
		Availability: string(offer.Availability), Reason: offer.Reason, Created: offer.Created}
	if offer.Intent != nil {
		in := masterChiefIntent(*offer.Intent)
		out.Intent = &in
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *MasterChiefController) intent(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/intents/{intentId}")
		return
	}
	view, err := c.Svc.Intent(r.Context(), masterChiefCaller(r), chi.URLParam(r, "intentId"))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefIntent(view))
}

func (c *MasterChiefController) confirmIntent(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/intents/{intentId}/confirm")
		return
	}
	var req ConfirmMasterChiefIntentRequest
	if !decodeMasterChiefBody(w, r, 4096, &req) {
		return
	}
	if req.ExpectedVersion == nil || req.PayloadHash == "" {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST",
			"The body needs expectedVersion and payloadHash as they were shown", nil)
		return
	}
	view, err := c.Svc.ConfirmIntent(r.Context(), masterChiefCaller(r), chi.URLParam(r, "intentId"), masterchief.Confirm{
		ExpectedVersion: *req.ExpectedVersion, PayloadHash: req.PayloadHash,
	})
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefIntent(view))
}

func (c *MasterChiefController) cancelIntent(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/intents/{intentId}/cancel")
		return
	}
	view, err := c.Svc.CancelIntent(r.Context(), masterChiefCaller(r), chi.URLParam(r, "intentId"))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefIntent(view))
}

func (c *MasterChiefController) reconcileIntent(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/intents/{intentId}/reconcile")
		return
	}
	view, err := c.Svc.ReconcileIntent(r.Context(), masterChiefCaller(r), chi.URLParam(r, "intentId"))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefIntent(view))
}

func masterChiefIntent(v masterchief.IntentView) MasterChiefIntent {
	in := v.Intent
	return MasterChiefIntent{
		ID: in.ID, ClientKey: in.ClientKey, Kind: string(in.Kind), State: string(in.State), Reason: in.Reason,
		ProjectID: string(in.ProjectID), ProjectName: in.ProjectName, SessionID: string(in.SessionID), Generation: in.Generation,
		Permissions: string(in.Permissions), MessageID: in.MessageID, RequestID: in.RequestID, Text: in.Text,
		PayloadHash: in.PayloadHash, WakeKind: string(in.WakeKind), Version: in.Version, Receipt: in.Receipt, Progress: v.Progress,
		ExpiresAt: in.ExpiresAt, CreatedAt: in.CreatedAt, UpdatedAt: in.UpdatedAt, DecidedAt: in.DecidedAt, FinishedAt: in.FinishedAt,
	}
}

func (c *MasterChiefController) consultations(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/consultations")
		return
	}
	limit, ok := masterChiefLimit(w, r)
	if !ok {
		return
	}
	list, err := c.Svc.Consultations(r.Context(), masterChiefCaller(r), limit)
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	out := MasterChiefConsultationsResponse{Consultations: make([]MasterChiefConsultation, 0, len(list))}
	for _, item := range list {
		out.Consultations = append(out.Consultations, masterChiefConsultation(item))
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *MasterChiefController) prepareConsultation(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/consultations")
		return
	}
	var req PrepareMasterChiefConsultationRequest
	if !decodeMasterChiefBody(w, r, 4096, &req) {
		return
	}
	ids := make([]domain.ProjectID, 0, len(req.ProjectIDs))
	for _, id := range req.ProjectIDs {
		ids = append(ids, domain.ProjectID(id))
	}
	consultation, created, err := c.Svc.PrepareConsultation(r.Context(), masterChiefCaller(r), masterchief.PrepareConsultation{
		ClientKey: req.ClientKey, MessageID: req.MessageID, ProjectIDs: ids, Recorded: req.Recorded,
	})
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	envelope.WriteJSON(w, status, MasterChiefConsultationReceipt{Consultation: masterChiefConsultation(consultation), Created: created})
}

func (c *MasterChiefController) consultation(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/masterchief/consultations/{consultationId}")
		return
	}
	consultation, err := c.Svc.Consultation(r.Context(), masterChiefCaller(r), chi.URLParam(r, "consultationId"))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefConsultation(consultation))
}

func (c *MasterChiefController) confirmConsultation(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/consultations/{consultationId}/confirm")
		return
	}
	var req ConfirmMasterChiefConsultationRequest
	if !decodeMasterChiefBody(w, r, 4096, &req) {
		return
	}
	if req.ExpectedVersion == nil || req.PayloadHash == "" {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_MASTERCHIEF_REQUEST",
			"The body needs expectedVersion and payloadHash as they were shown", nil)
		return
	}
	consultation, err := c.Svc.ConfirmConsultation(r.Context(), masterChiefCaller(r), chi.URLParam(r, "consultationId"), masterchief.ConfirmConsultation{
		ExpectedVersion: *req.ExpectedVersion, PayloadHash: req.PayloadHash, RecordedOnly: req.RecordedOnly,
	})
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefConsultation(consultation))
}

func (c *MasterChiefController) cancelConsultation(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/masterchief/consultations/{consultationId}/cancel")
		return
	}
	consultation, err := c.Svc.CancelConsultation(r.Context(), masterChiefCaller(r), chi.URLParam(r, "consultationId"))
	if err != nil {
		writeMasterChiefError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, masterChiefConsultation(consultation))
}

func masterChiefConsultation(c domain.MasterChiefConsultation) MasterChiefConsultation {
	out := MasterChiefConsultation{
		ID: c.ID, ClientKey: c.ClientKey, QuestionMessageID: c.QuestionMessageID, Recorded: c.Recorded, State: string(c.State),
		Reason: c.Reason, Version: c.Version, PayloadHash: c.PayloadHash, ExpiresAt: c.ExpiresAt, DeadlineAt: c.DeadlineAt,
		SummaryMessageID: c.SummaryMessageID, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, ConfirmedAt: c.ConfirmedAt,
		ClosedAt: c.ClosedAt, Targets: make([]MasterChiefConsultTarget, 0, len(c.Targets)),
	}
	for _, t := range c.Targets {
		out.Targets = append(out.Targets, MasterChiefConsultTarget{
			ID: t.ID, ProjectID: string(t.ProjectID), ProjectName: t.ProjectName, SessionID: string(t.SessionID), Generation: t.Generation,
			Harness: string(t.Harness), Availability: string(t.Availability), AvailabilityReason: t.AvailabilityReason,
			State: string(t.State), Reason: t.Reason, Attempt: t.Attempt, AnswerMessageID: t.AnswerMessageID, Late: t.Late,
			ObservedAt: t.ObservedAt, FinishedAt: t.FinishedAt,
		})
	}
	return out
}
