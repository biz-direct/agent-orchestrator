package controllers

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/issuechain"
)

const issueChainRoute = "/sessions/{sessionId}/issue-chain"

// IssueChainsController serves opt-in chain configuration and status.
type IssueChainsController struct {
	Service *issuechain.Service
}

// Register mounts the worker issue chain routes.
func (c IssueChainsController) Register(r chi.Router) {
	r.Get(issueChainRoute, c.handle)
	r.Post(issueChainRoute, c.handle)
	r.Put(issueChainRoute, c.handle)
}

func (c IssueChainsController) handle(w http.ResponseWriter, r *http.Request) {
	if c.Service == nil {
		apispec.NotImplemented(w, r, r.Method, "/api/v1"+issueChainRoute)
		return
	}
	var out issuechain.Status
	var err error
	id := sessionID(r)
	switch r.Method {
	case http.MethodGet:
		out, err = c.Service.Get(r.Context(), id)
	case http.MethodPost:
		var in issuechain.StartInput
		if err = decodeJSONStrict(r, &in); err == nil {
			out, err = c.Service.Start(r.Context(), id, in)
		} else {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid issue chain request", nil)
			return
		}
	case http.MethodPut:
		var in struct {
			Paused *bool `json:"paused"`
		}
		if decodeJSONStrict(r, &in) != nil || in.Paused == nil {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "An explicit paused value is required", nil)
			return
		}
		out, err = c.Service.Control(r.Context(), id, issuechain.ControlInput{Paused: *in.Paused})
	}
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}
