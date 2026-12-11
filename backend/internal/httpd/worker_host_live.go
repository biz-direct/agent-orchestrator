package httpd

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
)

// WorkerHostLive forwards a desktop request to a paired worker host with this
// computer's scoped credential (see workerhost.Service.LiveHandler).
type WorkerHostLive interface {
	LiveHandler(ctx context.Context, name, target string, fail func(http.ResponseWriter, *http.Request, error)) (http.Handler, error)
}

// workerHostLiveMethods are the methods a remote worker's views use.
var workerHostLiveMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

const workerHostLivePattern = "/api/v1/worker-hosts/{name}/live/*"

// workerHostLiveController owns /worker-hosts/{name}/live/*: the desktop
// app's way to a remote worker's conversation, terminal (/mux), event stream
// and branch views, with the host's credential kept in this daemon. It is
// loopback-only (the LAN listener blocks /api/v1/worker-hosts) and long-lived,
// so it sits outside the REST timeout.
type workerHostLiveController struct {
	svc     WorkerHostLive
	allowed map[string]struct{}
}

func (c *workerHostLiveController) Register(r chi.Router) {
	for _, method := range workerHostLiveMethods {
		r.Method(method, "/worker-hosts/{name}/live/*", http.HandlerFunc(c.serve))
	}
}

func (c *workerHostLiveController) serve(w http.ResponseWriter, r *http.Request) {
	if c.svc == nil {
		apispec.NotImplemented(w, r, r.Method, workerHostLivePattern)
		return
	}
	// A forwarded terminal grants a PTY on another machine and a WebSocket is
	// not bound by CORS, so every live request meets the terminal mux's
	// stricter rule: an exact renderer origin or a native client, never a
	// preview page.
	if !terminalMuxRequestAllowed(r, c.allowed) {
		w.Header().Add("Vary", "Origin")
		w.Header().Add("Vary", "Sec-Fetch-Site")
		writeOriginForbidden(w, r)
		return
	}
	handler, err := c.svc.LiveHandler(r.Context(), chi.URLParam(r, "name"), "/"+chi.URLParam(r, "*"), envelope.WriteError)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	handler.ServeHTTP(w, r)
}
