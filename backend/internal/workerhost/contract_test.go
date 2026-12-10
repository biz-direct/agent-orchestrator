package workerhost_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

const contractToken = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

// hostBridge is the worker host's Connect Mobile bridge: it only issues the
// scoped credential for the connection password.
type hostBridge struct{}

func (hostBridge) Status() controllers.MobileStatusResponse {
	return controllers.MobileStatusResponse{}
}
func (hostBridge) Enable() (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) EnableLANOnly() (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) EnableTunnelOnly() (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) Disable() error { return nil }
func (hostBridge) Regenerate() (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) StartRemoteAccess() (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) SetSecurePairing(bool) (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) SetKeepAwake(bool) (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) SetBrowserRemoteAccess(bool) (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) SetUseTailscale(bool) (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) SetKeepAwakeLid(bool, bool) (controllers.MobileStatusResponse, error) {
	return controllers.MobileStatusResponse{}, nil
}
func (hostBridge) IssueAccountToken(password, _ string) (controllers.RemoteHostAccountTokenResponse, error) {
	if password != workerhost.TestPassword {
		return controllers.RemoteHostAccountTokenResponse{}, fmt.Errorf("wrong password")
	}
	return controllers.RemoteHostAccountTokenResponse{HostID: "h_host", Token: contractToken}, nil
}

// hostSessions is the worker host's session service, in memory. The routes,
// request decoding and response shapes in front of it are the real daemon's.
type hostSessions struct {
	controllers.SessionService
	mu       sync.Mutex
	sessions []domain.Session
	spawns   []ports.SpawnConfig
	sent     []string
}

func (h *hostSessions) find(id domain.SessionID) (*domain.Session, error) {
	for i := range h.sessions {
		if h.sessions[i].ID == id {
			return &h.sessions[i], nil
		}
	}
	return nil, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
}

func (h *hostSessions) Spawn(_ context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.spawns = append(h.spawns, cfg)
	var s domain.Session
	s.ID = domain.SessionID(fmt.Sprintf("%s-%d", cfg.ProjectID, len(h.spawns)))
	s.ProjectID, s.Kind, s.DisplayName, s.Status = cfg.ProjectID, domain.KindWorker, cfg.DisplayName, "working"
	s.Metadata.Branch = "feat/contract"
	h.sessions = append(h.sessions, s)
	return s, 1, 1, nil
}

func (h *hostSessions) ListPage(_ context.Context, filter sessionsvc.ListFilter) (sessionsvc.ListPage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []domain.Session
	for _, s := range h.sessions {
		if filter.Active != nil && *filter.Active == s.IsTerminated {
			continue
		}
		out = append(out, s)
	}
	return sessionsvc.ListPage{Sessions: out}, nil
}

func (h *hostSessions) Get(_ context.Context, id domain.SessionID) (domain.Session, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, err := h.find(id)
	if err != nil {
		return domain.Session{}, err
	}
	return *s, nil
}

func (h *hostSessions) GetRecord(ctx context.Context, id domain.SessionID) (domain.SessionRecord, error) {
	s, err := h.Get(ctx, id)
	return s.SessionRecord, err
}

func (h *hostSessions) Send(_ context.Context, id domain.SessionID, message string, _ *ports.SpawnAttachment) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, err := h.find(id); err != nil {
		return err
	}
	h.sent = append(h.sent, message)
	return nil
}

func (h *hostSessions) SendWithOptions(ctx context.Context, id domain.SessionID, message string, attachment *ports.SpawnAttachment, _ ports.MessageDeliveryOptions) error {
	return h.Send(ctx, id, message, attachment)
}

func (h *hostSessions) RequestKill(_ context.Context, id domain.SessionID) (sessionmanager.KillResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, err := h.find(id)
	if err != nil {
		return sessionmanager.KillResult{}, err
	}
	s.IsTerminated, s.Status = true, "terminated"
	return sessionmanager.KillResult{Freed: true}, nil
}

// The controller's worker-host client is run against a real daemon API, so
// the fake host the other tests use cannot drift from the real contract.
func TestContractWorkerHostClientAgainstARealDaemonAPI(t *testing.T) {
	sessions := &hostSessions{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	hostRouter := httpd.NewRouterWithControl(config.Config{}, log, nil, httpd.APIDeps{
		HostID: "h_host", Sessions: sessions, Mobile: &controllers.MobileController{Bridge: hostBridge{}},
	}, httpd.ControlDeps{})
	host := httptest.NewServer(hostRouter)
	t.Cleanup(host.Close)

	fake := &workerhost.FakeHost{URL: host.URL, Client: host.Client()}
	api := newSessionsAPI(t, fake)
	api.pair(fake)
	// Cloning needs the host's project service; the link stands in for a clone
	// that already happened, so the session calls are what is checked here.
	if err := api.registry.AddWorkerHostProject(context.Background(), domain.WorkerHostProject{Host: "vm", LocalProjectID: "app", RemoteProjectID: "vm-app"}); err != nil {
		t.Fatal(err)
	}

	spawned := api.spawn()
	if spawned.ID != "vm-app-1" || spawned.ProjectID != "app" || spawned.Branch != "feat/contract" || spawned.WorkerHost == nil {
		t.Fatalf("spawn through the real API: %+v", spawned)
	}
	if got := sessions.spawns[0]; got.ProjectID != "vm-app" || got.Kind != domain.KindWorker || got.Prompt != "do it" || got.DisplayName != "task" {
		t.Fatalf("the host received %+v", got)
	}

	remote, ok := byID(api.call(http.MethodGet, "/sessions", nil).Sessions)["vm-app-1"]
	if !ok || remote.Status != "working" || remote.Branch != "feat/contract" {
		t.Fatalf("the listing must carry the real host's view: %+v", remote)
	}
	if got := api.call(http.MethodPost, "/sessions/vm-app-1/send", map[string]any{"message": "hello"}); got.Status != http.StatusOK {
		t.Fatalf("send through the real API: %+v", got)
	}
	if strings.Join(sessions.sent, ",") != "hello" {
		t.Fatalf("the host received messages %v", sessions.sent)
	}
	if got := api.call(http.MethodPost, "/sessions/vm-app-1/kill", map[string]any{}); got.Status != http.StatusOK {
		t.Fatalf("kill through the real API: %+v", got)
	}
	if got := api.call(http.MethodGet, "/sessions/vm-app-1", nil); !got.Session.IsTerminated {
		t.Fatalf("the killed worker must read terminated from the real host: %+v", got.Session)
	}
	if got := api.call(http.MethodGet, "/worker-hosts/vm", nil); got.Host.State == "unreachable" {
		t.Fatalf("the real host must not read unreachable: %+v", got.Host)
	}
}
