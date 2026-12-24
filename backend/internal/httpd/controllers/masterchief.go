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
const MasterChiefCapabilityVersion = 2

// MasterChiefService is the controller-facing MasterChief contract.
type MasterChiefService interface {
	Status(ctx context.Context, caller masterchief.Caller) (masterchief.Status, error)
	SetActive(ctx context.Context, caller masterchief.Caller, active bool, expectedVersion int64) (masterchief.Status, error)
	Inspect(ctx context.Context, caller masterchief.Caller, cursor string, limit int) (masterchief.InspectPage, error)
	Briefing(ctx context.Context, caller masterchief.Caller, cursor string, limit int) (masterchief.BriefingPage, error)
	Source(ctx context.Context, caller masterchief.Caller, session domain.SessionID) ([]domain.SourceReport, error)
	Inbox(ctx context.Context, caller masterchief.Caller) (masterchief.InboxPage, error)
	UpdateInbox(ctx context.Context, caller masterchief.Caller, id string, action masterchief.InboxAction, expectedVersion int64, snoozeUntil *time.Time) (masterchief.InboxEntry, error)
}

// MasterChiefController owns /masterchief: the optional command center of this daemon.
type MasterChiefController struct{ Svc MasterChiefService }

// Register mounts the MasterChief routes.
func (c *MasterChiefController) Register(r chi.Router) {
	r.Get("/masterchief", c.status)
	r.Put("/masterchief", c.setActive)
	r.Get("/masterchief/availability", c.availability)
	r.Get("/masterchief/briefing", c.briefing)
	r.Get("/masterchief/sources/{sessionId}", c.source)
	r.Get("/masterchief/inbox", c.inbox)
	r.Put("/masterchief/inbox/{id}", c.updateInbox)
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
	envelope.WriteErrorWithCode(w, r, err, "MASTERCHIEF_FAILED", "MasterChief could not complete the request")
}

func masterChiefResponse(st masterchief.Status) MasterChiefResponse {
	out := MasterChiefResponse{
		Capability: MasterChiefCapability{Version: MasterChiefCapabilityVersion},
		State:      string(st.State),
		Adapters: []MasterChiefAdapter{
			{Kind: "consultation", Available: false, Reason: string(domain.MasterChiefReasonUnsupportedConsultation)},
			{Kind: "model", Available: false, Reason: string(domain.MasterChiefReasonNoCertifiedModel)},
		},
	}
	if id := st.Identity; id != nil {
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
