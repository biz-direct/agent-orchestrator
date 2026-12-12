package controllers_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
)

// serverWorkers owns the sessions this computer placed on a worker host.
type serverWorkers struct {
	controllers.RemoteSessionRouter
	ids map[string]bool
}

func (s serverWorkers) OwnsSession(_ context.Context, id string) (bool, error) {
	return s.ids[id], nil
}

// Park, wake and pin are not forwarded to a worker host. A server worker must
// get an answer that says so, not SESSION_NOT_FOUND, which reads as if the
// worker had ended and invites a respawn of live work.
func TestParkWakePinRefuseServerWorkersClearly(t *testing.T) {
	svc := newFakeSessionService()
	deps := httpd.APIDeps{Sessions: svc, RemoteSessions: serverWorkers{ids: map[string]bool{"vm-app-1": true}}}
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, deps, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct{ method, path, body, action string }{
		{http.MethodPost, "/api/v1/sessions/vm-app-1/park", `{"note":"check CI","wakeAt":"2099-01-02T03:04:05Z"}`, "park"},
		{http.MethodPost, "/api/v1/sessions/vm-app-1/wake", "", "wake"},
		{http.MethodPost, "/api/v1/sessions/vm-app-1/pin", "", "pin"},
		{http.MethodDelete, "/api/v1/sessions/vm-app-1/pin", "", "unpin"},
	} {
		body, status, _ := doRequest(t, srv, tc.method, tc.path, tc.body)
		text := string(body)
		if status != http.StatusConflict || !strings.Contains(text, "SESSION_ON_WORKER_HOST") ||
			!strings.Contains(text, tc.action+" is not supported for server workers") || !strings.Contains(text, "ao send") {
			t.Errorf("%s %s = %d %s, want 409 SESSION_ON_WORKER_HOST naming the action and ao send", tc.method, tc.path, status, body)
		}
	}
	if svc.parkedNote != "" {
		t.Fatalf("a server worker's park reached the local service (note %q)", svc.parkedNote)
	}

	// A local worker still parks here.
	if body, status, _ := doRequest(t, srv, http.MethodPost, "/api/v1/sessions/ao-1/park", `{"note":"waiting"}`); status != http.StatusOK {
		t.Fatalf("local park = %d %s, want 200", status, body)
	}
}
