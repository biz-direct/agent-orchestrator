package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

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
const MasterChiefCapabilityVersion = 1

// MasterChiefService is the controller-facing MasterChief contract.
type MasterChiefService interface {
	Status(ctx context.Context, caller masterchief.Caller) (masterchief.Status, error)
	SetActive(ctx context.Context, caller masterchief.Caller, active bool, expectedVersion int64) (masterchief.Status, error)
	Inspect(ctx context.Context, caller masterchief.Caller, cursor string, limit int) (masterchief.InspectPage, error)
}

// MasterChiefController owns /masterchief: the optional command center of this daemon.
type MasterChiefController struct{ Svc MasterChiefService }

// Register mounts the MasterChief routes.
func (c *MasterChiefController) Register(r chi.Router) {
	r.Get("/masterchief", c.status)
	r.Put("/masterchief", c.setActive)
	r.Get("/masterchief/availability", c.availability)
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
