package controllers

import (
	"context"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
)

// RoutingLogReader serves local routing history.
type RoutingLogReader interface {
	ListRoutingLog(context.Context, domain.ProjectID, int, bool) ([]domain.RoutingLogRecord, error)
	GetRoutingLog(context.Context, domain.ProjectID, int64) (domain.RoutingLogRecord, bool, error)
}

func (c *ProjectsController) listRoutingLog(w http.ResponseWriter, r *http.Request) {
	if requestscope.IsLAN(r.Context()) {
		envelope.WriteAPIError(w, r, http.StatusNotFound, "not_found", "NOT_FOUND", "Route not found", nil)
		return
	}
	if c.RoutingLog == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/projects/{id}/routing-log")
		return
	}
	query := r.URL.Query()
	limit := 100
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000 {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_ROUTING_LOG_LIMIT", "limit must be between 1 and 1000", nil)
			return
		}
		limit = n
	}
	includePrompt := false
	if raw := query.Get("includePrompt"); raw != "" {
		var err error
		includePrompt, err = strconv.ParseBool(raw)
		if err != nil {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_ROUTING_LOG_QUERY", "includePrompt must be a boolean", nil)
			return
		}
	}
	rows, err := c.RoutingLog.ListRoutingLog(r.Context(), projectID(r), limit, includePrompt)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	envelope.WriteJSON(w, http.StatusOK, RoutingLogResponse{Records: rows})
}

func (c *ProjectsController) getRoutingLog(w http.ResponseWriter, r *http.Request) {
	if requestscope.IsLAN(r.Context()) {
		envelope.WriteAPIError(w, r, http.StatusNotFound, "not_found", "NOT_FOUND", "Route not found", nil)
		return
	}
	if c.RoutingLog == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/projects/{id}/routing-log/{decisionId}")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "decisionId"), 10, 64)
	if err != nil || id < 1 {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_ROUTING_LOG_ID", "decisionId must be a positive integer", nil)
		return
	}
	row, found, err := c.RoutingLog.GetRoutingLog(r.Context(), projectID(r), id)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	if !found {
		envelope.WriteAPIError(w, r, http.StatusNotFound, "not_found", "ROUTING_LOG_NOT_FOUND", "Routing decision not found", nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	envelope.WriteJSON(w, http.StatusOK, row)
}
