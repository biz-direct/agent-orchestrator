package controllers

import (
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
)

// WorkerHostAccountParam names the server account targeted by a mutation.
type WorkerHostAccountParam struct {
	AccountID string `path:"accountId" description:"Server Codex account ID, or a unique name or email for a saved sign-in."`
}

func (c *WorkerHostsController) changeCodexAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	path := "/api/v1/worker-hosts/{name}/accounts/{accountId}"
	if r.Method == http.MethodPost {
		path += "/default"
	}
	if c.unavailable(w, r, r.Method, path) {
		return
	}
	change := c.Svc.RemoveCodexAccount
	if r.Method == http.MethodPost {
		change = c.Svc.SetDefaultCodexAccount
	}
	selector := chi.URLParam(r, "accountId")
	if r.URL.RawPath != "" {
		var err error
		selector, err = url.PathUnescape(selector)
		if err != nil {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "WORKER_HOST_ACCOUNT_INVALID", "Invalid account selector", nil)
			return
		}
	}
	if err := change(r.Context(), chi.URLParam(r, "name"), selector); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
