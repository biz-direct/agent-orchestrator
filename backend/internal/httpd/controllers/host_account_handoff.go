package controllers

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// ControllerAccountHandoffStore stores a placing controller's handoff setting.
type ControllerAccountHandoffStore interface {
	SetControllerAccountHandoff(ctx context.Context, controllerAccount string, on bool) (int64, error)
}

// HostAccountHandoffController lets the controller that placed workers on
// this host change their usage-limit account handoff setting.
type HostAccountHandoffController struct {
	Store        ControllerAccountHandoffStore
	MessageRelay *workerhost.MessageRelay
	// Changed runs after a setting is stored, so the handoff loop reads it.
	Changed func()
}

// SetAccountHandoffRequest is the placing controller's handoff setting.
type SetAccountHandoffRequest struct {
	Enabled *bool `json:"enabled" description:"The controller's Move to another account at a usage limit setting."`
}

// SetAccountHandoffResponse says how many of the caller's live workers took the setting.
type SetAccountHandoffResponse struct {
	Sessions int64 `json:"sessions"`
}

// Register mounts the route.
func (c *HostAccountHandoffController) Register(r chi.Router) {
	r.Put("/remote-host/account-handoff", c.set)
}

func (c *HostAccountHandoffController) set(w http.ResponseWriter, r *http.Request) {
	if c.Store == nil {
		envelope.WriteAPIError(w, r, http.StatusNotImplemented, "not_implemented", "NOT_IMPLEMENTED", "This host cannot store a controller's handoff setting", nil)
		return
	}
	if c.MessageRelay == nil || !requestscope.IsLAN(r.Context()) || requestscope.CredentialFrom(r.Context()).Kind != requestscope.CredentialAccount {
		envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "WORKER_HOST_CONTROLLER_REQUIRED", "Only the paired worker-host controller can set the handoff setting of the workers it placed", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	var in SetAccountHandoffRequest
	if err := decodeJSON(r, &in); err != nil || in.Enabled == nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "A JSON body with enabled is required", nil)
		return
	}
	owner, err := controllerAccount(r, c.MessageRelay)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	if owner == "" {
		envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "WORKER_CONTROLLER_REQUIRED", "The paired controller credential is required", nil)
		return
	}
	n, err := c.Store.SetControllerAccountHandoff(r.Context(), owner, *in.Enabled)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	if c.Changed != nil {
		c.Changed()
	}
	envelope.WriteJSON(w, http.StatusOK, SetAccountHandoffResponse{Sessions: n})
}
