package controllers

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// HostCapacityParker parks an eligible delegated worker when a fresh reading shows pressure.
type HostCapacityParker interface {
	ParkDelegatedForPressure(context.Context, func(context.Context) (bool, error)) (domain.SessionID, error)
}

// HostCapacityController serves capacity readings and delegated pressure parking.
type HostCapacityController struct {
	Parker HostCapacityParker
	RSS    func(context.Context) (map[string]uint64, error)
}

// HostCapacityQuery selects which measurements the controller requests.
type HostCapacityQuery struct {
	WorkerRSS bool `query:"workerRss,omitempty" description:"Include measured RSS for live worker process trees."`
}

// HostCapacityParkResponse identifies the worker parked by one pressure check.
type HostCapacityParkResponse struct {
	ParkedSessionID domain.SessionID `json:"parkedSessionId,omitempty"`
}

// Register mounts the worker-host capacity routes.
func (c *HostCapacityController) Register(r chi.Router) {
	r.Get("/remote-host/capacity", c.read)
	r.Post("/remote-host/capacity/park", c.park)
}

func (c *HostCapacityController) read(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	resources, err := measureHostResources()
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	out := workerhost.CapacityReading{Resources: resources}
	if c.RSS != nil && r.URL.Query().Get("workerRss") == "true" {
		out.WorkerRSS, _ = c.RSS(r.Context())
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *HostCapacityController) park(w http.ResponseWriter, r *http.Request) {
	if requestscope.IsLAN(r.Context()) && requestscope.CredentialFrom(r.Context()).Kind != requestscope.CredentialAccount {
		envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "WORKER_HOST_CONTROLLER_REQUIRED", "Only the paired worker-host controller can park workers for server pressure", nil)
		return
	}
	if c.Parker == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/remote-host/capacity/park")
		return
	}
	var policy domain.WorkerHostAutoLimit
	if !decodeWorkerHostBody(w, r, &policy) {
		return
	}
	if field := policy.InvalidField(); field != "" {
		envelope.WriteError(w, r, apierr.Invalid("WORKER_HOST_SETTINGS_INVALID", "Invalid auto limit: "+field, map[string]any{"field": field}))
		return
	}
	id, err := c.Parker.ParkDelegatedForPressure(context.WithoutCancel(r.Context()), func(context.Context) (bool, error) {
		resources, err := measureHostResources()
		return err == nil && policy.MemoryPressureReason(resources) != "", err
	})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, HostCapacityParkResponse{ParkedSessionID: id})
}

func measureHostResources() (domain.WorkerHostResources, error) {
	sys, err := procmem.ReadSystem()
	if err != nil {
		return domain.WorkerHostResources{}, apierr.Unavailable("WORKER_HOST_CAPACITY_UNAVAILABLE", "Could not read host resources: "+err.Error())
	}
	resources := domain.WorkerHostResources{TotalBytes: sys.TotalBytes, AvailableBytes: sys.AvailableBytes, Load5: sys.Load5, CPUCount: sys.CPUCount}
	if !resources.Valid() {
		return domain.WorkerHostResources{}, apierr.Unavailable("WORKER_HOST_CAPACITY_UNAVAILABLE", "Host reported invalid resource measurements")
	}
	return resources, nil
}
