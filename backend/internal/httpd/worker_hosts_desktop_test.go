package httpd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

const (
	desktopTestHostPassword = "QbKTfQ8F"
	desktopTestHostID       = "h_remote-worker-host"
)

// fakePairingHost answers the two calls pairing makes the way a real host's
// authenticated listener does: the identity probe is open, and a wrong
// password is refused with 401 BAD_PASSWORD before reaching the token issuer.
func fakePairingHost(t *testing.T) *httptest.Server {
	t.Helper()
	write := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/identity", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"hostId": desktopTestHostID, "apiVersion": 1, "workerHostProtocol": workerhost.ProtocolVersion})
	})
	mux.HandleFunc("POST /api/v1/remote-host/account-token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+desktopTestHostPassword {
			write(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized", "code": "BAD_PASSWORD", "message": "missing or invalid connection password"})
			return
		}
		write(w, http.StatusOK, map[string]any{"hostId": desktopTestHostID, "token": strings.Repeat("ab", 32)})
	})
	host := httptest.NewServer(mux)
	t.Cleanup(host.Close)
	return host
}

// newWorkerHostRouter is the daemon's real router with a real worker-host
// service, configured with the packaged renderer's origin as the daemon is.
func newWorkerHostRouter(t *testing.T, host *httptest.Server) *httptest.Server {
	t.Helper()
	dataDir := t.TempDir()
	registry, err := sqlite.Open(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	svc := workerhost.New(workerhost.Deps{
		Registry: registry, CredentialsPath: filepath.Join(dataDir, "worker-host-credentials.json"),
		LocalHostID: "h_local", HTTP: host.Client(), Log: discardLogger(),
	})
	router := NewRouterWithControl(config.Config{AllowedOrigins: []string{"app://renderer", "http://localhost:5173"}},
		discardLogger(), nil, APIDeps{WorkerHosts: svc}, ControlDeps{})
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return srv
}

// desktopPairRequest is the request Settings › Servers › Add server sends:
// the renderer's fetch from app://renderer with the body ServersSection
// builds (worker limit included) and the client time zone header every write
// carries.
func desktopPairRequest(t *testing.T, base, origin, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/api/v1/worker-hosts", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("X-AO-Client-Time-Zone", "America/Edmonton")
	return req
}

// cliPairRequest is what `ao worker-host add` sends: no browser headers.
func cliPairRequest(t *testing.T, base, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/api/v1/worker-hosts", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	return req
}

type pairAnswer struct {
	status int
	Code   string         `json:"code"`
	Msg    string         `json:"message"`
	Detail map[string]any `json:"details"`
	Host   struct {
		Name   string `json:"name"`
		HostID string `json:"hostId"`
	} `json:"host"`
}

func sendPair(t *testing.T, client *http.Client, req *http.Request) pairAnswer {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer := pairAnswer{status: resp.StatusCode}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatalf("decode %d answer: %v", resp.StatusCode, err)
	}
	return answer
}

// The desktop's Add server request pairs through the same route and service
// as the CLI: no origin, CSRF or loopback guard refuses it (#135).
func TestDesktopAddServerPairsLikeTheCLI(t *testing.T) {
	host := fakePairingHost(t)
	srv := newWorkerHostRouter(t, host)
	address := strings.TrimPrefix(host.URL, "http://")

	desktop := sendPair(t, srv.Client(), desktopPairRequest(t, srv.URL, "app://renderer",
		`{"name":"vm","url":"`+address+`","password":"`+desktopTestHostPassword+`","workerLimit":3}`))
	if desktop.status != http.StatusCreated || desktop.Host.Name != "vm" || desktop.Host.HostID != desktopTestHostID {
		t.Fatalf("desktop pairing = %+v, want 201 for vm", desktop)
	}
	// The development renderer is an allowed origin too.
	dev := sendPair(t, srv.Client(), desktopPairRequest(t, srv.URL, "http://localhost:5173",
		`{"name":"vm","url":"`+address+`","password":"`+desktopTestHostPassword+`","workerLimit":3}`))
	if dev.status != http.StatusCreated {
		t.Fatalf("dev renderer pairing = %+v, want 201", dev)
	}
	cli := sendPair(t, srv.Client(), cliPairRequest(t, srv.URL,
		`{"name":"vm","url":"`+address+`","password":"`+desktopTestHostPassword+`"}`))
	if cli.status != http.StatusCreated || cli.Host.Name != "vm" {
		t.Fatalf("CLI pairing = %+v, want 201 for vm", cli)
	}
}

// A wrong password reaches the host and comes back as the host's own 401,
// reported as a rejected password with the host's status and code. It is not
// a 403, which reads as a local guard refusing the request.
func TestDesktopAddServerReportsTheHostsRefusal(t *testing.T) {
	host := fakePairingHost(t)
	srv := newWorkerHostRouter(t, host)
	address := strings.TrimPrefix(host.URL, "http://")
	body := `{"name":"vm","url":"` + address + `","password":"bcfHFTZx","workerLimit":3}`

	for name, req := range map[string]*http.Request{
		"desktop": desktopPairRequest(t, srv.URL, "app://renderer", body),
		"cli":     cliPairRequest(t, srv.URL, body),
	} {
		answer := sendPair(t, srv.Client(), req)
		if answer.status != http.StatusBadRequest || answer.Code != "WORKER_HOST_PASSWORD_REJECTED" {
			t.Fatalf("%s: answer = %+v, want 400 WORKER_HOST_PASSWORD_REJECTED", name, answer)
		}
		if answer.Detail["hostStatus"] != float64(http.StatusUnauthorized) || answer.Detail["hostCode"] != "BAD_PASSWORD" || answer.Detail["field"] != "password" {
			t.Fatalf("%s: details = %v, want the host's 401 BAD_PASSWORD on the password field", name, answer.Detail)
		}
		if !strings.Contains(answer.Msg, "ao remote --show-password") {
			t.Fatalf("%s: message %q must name the host command that prints the password", name, answer.Msg)
		}
	}
}

// The browser boundary still refuses every other origin before the service
// runs, so the only 403 this route gives is a refused origin.
func TestAddServerRefusesOtherOrigins(t *testing.T) {
	host := fakePairingHost(t)
	srv := newWorkerHostRouter(t, host)
	address := strings.TrimPrefix(host.URL, "http://")
	body := `{"name":"vm","url":"` + address + `","password":"` + desktopTestHostPassword + `"}`
	for _, origin := range []string{"http://evil.example", "null", "http://127.0.0.1:8080"} {
		answer := sendPair(t, srv.Client(), desktopPairRequest(t, srv.URL, origin, body))
		if answer.status != http.StatusForbidden || answer.Code != "ORIGIN_FORBIDDEN" {
			t.Fatalf("origin %s: answer = %+v, want 403 ORIGIN_FORBIDDEN", origin, answer)
		}
	}
	list, err := srv.Client().Get(srv.URL + "/api/v1/worker-hosts")
	if err != nil {
		t.Fatal(err)
	}
	defer list.Body.Close()
	var hosts struct {
		Hosts []any `json:"hosts"`
	}
	if err := json.NewDecoder(list.Body).Decode(&hosts); err != nil || len(hosts.Hosts) != 0 {
		t.Fatalf("a refused origin must pair nothing: %+v, %v", hosts, err)
	}
}
