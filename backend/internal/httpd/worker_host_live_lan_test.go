package httpd

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/mobilebridge"
)

type recordingWorkerHostLive struct {
	controllers.WorkerHostService
	mu     sync.Mutex
	served []string
}

func (r *recordingWorkerHostLive) LiveHandler(_ context.Context, name, target string, _ func(http.ResponseWriter, *http.Request, error)) (http.Handler, error) {
	r.mu.Lock()
	r.served = append(r.served, name+" "+target)
	r.mu.Unlock()
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "forwarded")
	}), nil
}

func (r *recordingWorkerHostLive) reached() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.served...)
}

func TestLANListenerRefusesWorkerHostLiveViews(t *testing.T) {
	live := &recordingWorkerHostLive{}
	router := NewRouterWithControl(config.Config{AllowedOrigins: []string{"app://renderer"}}, discardLogger(), nil,
		APIDeps{WorkerHosts: live}, ControlDeps{})

	// Loopback serves it, so the LAN refusals below are the listener's doing.
	loopback := httptest.NewServer(router)
	t.Cleanup(loopback.Close)
	req, _ := http.NewRequest(http.MethodGet, loopback.URL+"/api/v1/worker-hosts/vm/live/api/v1/events", nil)
	req.Header.Set("Origin", "app://renderer")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(live.reached()) != 1 {
		t.Fatalf("loopback live view = %d, reached %v; want it served", resp.StatusCode, live.reached())
	}

	st := &authState{}
	st.setHash(mobilebridge.HashPassword("secret12"))
	m := NewLANManager(router, st, 0, discardLogger(), nil)
	port, err := m.Start(0)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = m.Stop(context.Background()) })

	paths := []string{
		"/api/v1/worker-hosts/vm/live/mux",
		"/api/v1/worker-hosts/vm/live/api/v1/events",
		"/api/v1/worker-hosts/vm/live/api/v1/sessions/vm-app-1/conversation",
		"/api/v1/worker-hosts/vm/live/",
		"/api/v1/worker-hosts/vm/live/mux/",
		"/api/v1/worker-hosts/vm/live/api%2Fv1%2Fevents",
		"/api/v1/worker-hosts%2Fvm%2Flive%2Fmux",
		"/api/v1%2Fworker-hosts/vm/live/mux",
		"/api/v1/worker%2Dhosts/vm/live/mux",
		"/api/v1//worker-hosts/vm/live/mux",
		"/api/v1/./worker-hosts/vm/live/mux",
		"/api/v1/x/../worker-hosts/vm/live/mux",
		"/api/v1/%2e/worker-hosts/vm/live/mux",
		"//api/v1/worker-hosts/vm/live/mux",
	}
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	for _, path := range paths {
		for _, method := range methods {
			req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
			req.URL.Opaque = path  // sent exactly as written, not cleaned
			req.Host = "127.0.0.1" // spoofed loopback Host
			req.Header.Set("Authorization", "Bearer secret12")
			req.Header.Set("Origin", "app://renderer")
			if method == http.MethodGet {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
				req.Header.Set("Sec-WebSocket-Version", "13")
				req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound || string(body) == "forwarded" {
				t.Fatalf("LAN %s %s = %d %q; want 404, as if the route were not mounted", method, path, resp.StatusCode, body)
			}
		}
	}
	if got := live.reached(); len(got) != 1 {
		t.Fatalf("a LAN request reached the worker-host live proxy: %v", got[1:])
	}
}
