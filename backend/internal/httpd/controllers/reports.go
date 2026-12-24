package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// ReportService is the controller-facing report creation contract.
type ReportService interface {
	Create(context.Context, reportsvc.CreateInput) (domain.ReportRecord, error)
}

type reportProjectReader interface {
	ListProject(context.Context, domain.ProjectID, ...domain.SessionID) ([]domain.ReportRecord, error)
}

// ReportsController owns the /reports routes.
type ReportsController struct {
	Svc          ReportService
	MessageRelay *workerhost.MessageRelay
}

// Register mounts report routes on r.
func (c *ReportsController) Register(r chi.Router) {
	r.Post("/reports", c.create)
	r.Get("/reports", c.list)
	r.Post("/reports/relay-messages", c.relayMessages)
}

func controllerAccount(r *http.Request, relay *workerhost.MessageRelay) (string, error) {
	if relay == nil || !requestscope.IsLAN(r.Context()) ||
		requestscope.CredentialFrom(r.Context()).Kind != requestscope.CredentialAccount {
		return "", nil
	}
	scheme, bearer, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(bearer) == "" {
		return "", nil
	}
	return relay.ControllerAccount(strings.TrimSpace(bearer))
}

func (c *ReportsController) relayMessages(w http.ResponseWriter, r *http.Request) {
	owner, err := controllerAccount(r, c.MessageRelay)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	if owner == "" {
		envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "WORKER_CONTROLLER_REQUIRED", "The paired controller credential is required", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var request workerhost.RelayMessagesRequest
	if err := decodeJSON(r, &request); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	if request.Result != nil {
		c.MessageRelay.Complete(owner, *request.Result)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, c.MessageRelay.Poll(owner, request.WorkerIDs))
}

func (c *ReportsController) list(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/reports")
		return
	}
	reader, ok := c.Svc.(reportProjectReader)
	if !ok {
		apispec.NotImplemented(w, r, "GET", "/api/v1/reports")
		return
	}
	projectID := domain.ProjectID(r.URL.Query().Get("projectId"))
	if projectID == "" {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "REPORT_PROJECT_REQUIRED", "Project id is required", nil)
		return
	}
	var sessions []domain.SessionID
	for _, id := range r.URL.Query()["sessionId"] {
		sessions = append(sessions, domain.SessionID(id))
	}
	records, err := reader.ListProject(r.Context(), projectID, sessions...)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "REPORT_LIST_FAILED", "Unable to list reports")
		return
	}
	response := ListReportsResponse{Reports: make([]ReportResponse, len(records)), RecordsDeliveredTurn: true}
	for i, record := range records {
		outputs := make([]ReportOutputResponse, len(record.Outputs))
		for j, output := range record.Outputs {
			outputs[j] = ReportOutputResponse{Kind: string(output.Kind), Reference: output.Reference, Label: output.Label}
		}
		response.Reports[i] = ReportResponse{
			ID: record.ID, SessionID: string(record.SessionID), ProjectID: string(record.ProjectID),
			State: string(record.State), Note: record.Note, Message: record.Message,
			Outputs: outputs, CreatedAt: record.CreatedAt, RepeatCount: record.RepeatCount,
			DeliveryState: string(record.DeliveryState), DeliveredTurnID: record.DeliveredTurnID,
		}
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

func (c *ReportsController) create(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/reports")
		return
	}
	var req CreateReportRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	outputs := make([]domain.ReportOutput, len(req.Outputs))
	for i, output := range req.Outputs {
		outputs[i] = domain.ReportOutput{Kind: domain.ReportOutputKind(output.Kind), Reference: output.Reference, Label: output.Label}
	}
	var waitingFor time.Duration
	if req.WaitingFor != "" {
		d, err := time.ParseDuration(req.WaitingFor)
		if err != nil || d <= 0 {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "REPORT_WAITING_FOR_INVALID", "waitingFor must be a duration such as 30m", nil)
			return
		}
		waitingFor = d
	}
	rec, err := c.Svc.Create(r.Context(), reportsvc.CreateInput{
		SessionID: domain.SessionID(req.SessionID), State: domain.ReportState(req.State),
		Note: req.Note, Message: req.Message, Outputs: outputs, FollowUpID: req.FollowUpID, WaitingFor: waitingFor,
	})
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "REPORT_CREATE_FAILED", "Unable to create report")
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, CreateReportResponse{ID: rec.ID})
}
