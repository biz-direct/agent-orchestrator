package workerhost_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

const rendererOrigin = "app://renderer"

// liveAPI is this daemon's router as the desktop reaches it (the renderer's
// origin allowed), paired with a fake worker host named vm.
func liveAPI(t *testing.T) (*controllerAPI, *workerhost.FakeHost) {
	t.Helper()
	return liveAPIWith(t, workerhost.LiveTimeouts{})
}

func liveAPIWith(t *testing.T, timeouts workerhost.LiveTimeouts) (*controllerAPI, *workerhost.FakeHost) {
	t.Helper()
	fake := workerhost.StartFakeHost(t)
	dataDir := t.TempDir()
	registry, err := sqlite.Open(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	logs := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc := workerhost.New(workerhost.Deps{
		Registry: registry, CredentialsPath: filepath.Join(dataDir, "worker-host-credentials.json"),
		LocalHostID: "h_local", Projects: noProjects{}, Orchestrators: noOrchestrators{}, HTTP: fake.Client, Log: log,
		Live: timeouts,
	})
	router := httpd.NewRouterWithControl(config.Config{AllowedOrigins: []string{rendererOrigin}}, log, nil,
		httpd.APIDeps{WorkerHosts: svc, RemoteSessions: svc, Sessions: &localSessions{}}, httpd.ControlDeps{})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	api := &controllerAPI{t: t, url: server.URL, svc: svc, dataDir: dataDir, logs: logs}
	if reply := api.pair("vm", fake.URL, nil); reply.Status != http.StatusCreated {
		t.Fatalf("pair = %d %s", reply.Status, reply.Code)
	}
	return api, fake
}

type liveReply struct {
	status int
	header http.Header
	body   string
}

func (a *controllerAPI) live(method, path string, headers map[string]string) liveReply {
	a.t.Helper()
	req, err := http.NewRequest(method, a.url+"/api/v1/worker-hosts/"+path, strings.NewReader(""))
	if err != nil {
		a.t.Fatal(err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	a.bodies = append(a.bodies, string(raw))
	return liveReply{status: resp.StatusCode, header: resp.Header, body: string(raw)}
}

func decodeLive(t *testing.T, reply liveReply) map[string]string {
	t.Helper()
	var out map[string]string
	if err := json.Unmarshal([]byte(reply.body), &out); err != nil {
		t.Fatalf("decode %q: %v", reply.body, err)
	}
	return out
}

func TestLiveForwardsTheRendererToTheHostWithItsCredential(t *testing.T) {
	api, _ := liveAPI(t)

	reply := api.live(http.MethodGet, "vm/live/api/v1/sessions/vm-app-1/live-echo?after=latest", map[string]string{
		"Origin": rendererOrigin, "Cookie": "local=1", "Authorization": "Bearer not-for-the-host", "Sec-Fetch-Site": "cross-site",
	})
	if reply.status != http.StatusOK {
		t.Fatalf("live read = %d %s", reply.status, reply.body)
	}
	seen := decodeLive(t, reply)
	if seen["path"] != "/api/v1/sessions/vm-app-1/live-echo" || seen["query"] != "after=latest" {
		t.Fatalf("the host must get the path and query the desktop asked for: %+v", seen)
	}
	if seen["expectedHostId"] != workerhost.TestHostID {
		t.Fatalf("a live request must be pinned to the paired identity: %+v", seen)
	}
	if seen["origin"] != rendererOrigin || seen["cookie"] != "" || seen["secFetchSite"] != "" {
		t.Fatalf("only the renderer's origin travels; this daemon's cookies and fetch metadata do not: %+v", seen)
	}
	if got := reply.header.Values("Access-Control-Allow-Origin"); len(got) != 1 || got[0] != rendererOrigin {
		t.Fatalf("this daemon answers CORS once, for the renderer; got %v", got)
	}
	if reply.header.Get("Set-Cookie") != "" {
		t.Fatalf("a host's cookie must not reach this daemon's origin: %v", reply.header)
	}

	posted := api.live(http.MethodPost, "vm/live/api/v1/live-echo", map[string]string{"Origin": rendererOrigin})
	if posted.status != http.StatusOK || decodeLive(t, posted)["method"] != http.MethodPost {
		t.Fatalf("a write is forwarded as a write: %d %s", posted.status, posted.body)
	}
	api.assertNoCredentialLeak()
}

func TestLiveRefusesWhatItMustNotForward(t *testing.T) {
	api, _ := liveAPI(t)
	cases := []struct {
		name, path string
		headers    map[string]string
		status     int
		code       string
	}{
		{"a path outside /mux and /api/v1", "vm/live/hooks/abc", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"a path that is not canonical", "vm/live/api/v1/sessions//x", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"an encoded slash", "vm/live/api%2Fv1%2Fsessions", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"an encoded slash climbing out of /api/v1", "vm/live/api/v1/sessions%2F..%2F..%2Fhooks%2Fabc", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"an encoded slash in the server name", "vm%2F..%2Fnope/live/api/v1/sessions", nil, http.StatusNotFound, "WORKER_HOST_NOT_FOUND"},
		{"../ out of /api/v1", "vm/live/api/v1/../../hooks/abc", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"../ that stays under /api/v1", "vm/live/api/v1/sessions/../events", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"../ from /mux", "vm/live/mux/../api/v1/sessions", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"an encoded ../", "vm/live/api/v1/%2e%2e/%2e%2e/hooks/abc", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"a ./ segment", "vm/live/api/v1/./sessions", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"../ out of the live route into another server", "vm/live/../../nope/live/api/v1/sessions", nil, http.StatusNotFound, ""},
		{"an absolute URL", "vm/live/http://evil.example/api/v1/sessions", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"an encoded absolute URL", "vm/live/http:%2F%2Fevil.example%2Fapi%2Fv1%2Fsessions", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"a scheme-relative URL", "vm/live//evil.example/api/v1/sessions", nil, http.StatusNotFound, "WORKER_HOST_LIVE_PATH_REFUSED"},
		{"an unknown host", "nope/live/api/v1/sessions", nil, http.StatusNotFound, "WORKER_HOST_NOT_FOUND"},
		{"a page of another origin", "vm/live/api/v1/sessions", map[string]string{"Origin": "https://example.com"}, http.StatusForbidden, "ORIGIN_FORBIDDEN"},
		{"a browser request without an origin", "vm/live/mux", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusForbidden, "ORIGIN_FORBIDDEN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reply := api.live(http.MethodGet, tc.path, tc.headers)
			var body struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal([]byte(reply.body), &body)
			if reply.status != tc.status || (tc.code != "" && body.Code != tc.code) {
				t.Fatalf("got %d %s (%s), want %d %s", reply.status, body.Code, reply.body, tc.status, tc.code)
			}
		})
	}
}

func TestLiveSaysAnUnreachableHostDidNotAnswer(t *testing.T) {
	api, fake := liveAPI(t)
	fake.Stop()
	reply := api.live(http.MethodGet, "vm/live/api/v1/sessions/vm-app-1/live-echo", map[string]string{"Origin": rendererOrigin})
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal([]byte(reply.body), &body)
	if reply.status != http.StatusServiceUnavailable || body.Code != "UPSTREAM_UNAVAILABLE" {
		t.Fatalf("an unreachable host = %d %s, want 503 UPSTREAM_UNAVAILABLE (the desktop's unreachable code)", reply.status, reply.body)
	}
	if reply.header.Get("Access-Control-Allow-Origin") != rendererOrigin {
		t.Fatalf("the renderer must be able to read why: %v", reply.header)
	}
}

func TestLiveStreamsTheHostsEvents(t *testing.T) {
	api, _ := liveAPI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, api.url+"/api/v1/worker-hosts/vm/live/api/v1/events?after=latest", nil)
	req.Header.Set("Origin", rendererOrigin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("events = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	// The host's first event arrives while the stream stays open: it is not
	// held until the response ends.
	lines := bufio.NewScanner(resp.Body)
	for lines.Scan() {
		if lines.Text() == "event: cursor" {
			return
		}
	}
	t.Fatalf("no event before the stream closed: %v", lines.Err())
}

func TestLiveAttachesTheHostsTerminal(t *testing.T) {
	api, _ := liveAPI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(api.url, "http") + "/api/v1/worker-hosts/vm/live/mux"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {rendererOrigin}}})
	if err != nil {
		t.Fatalf("attach the host's terminal through this daemon: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"ch":"terminal","type":"data"}`)); err != nil {
		t.Fatal(err)
	}
	_, got, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `echo:{"ch":"terminal","type":"data"}` {
		t.Fatalf("terminal input must reach the host and its output come back: %q", got)
	}

	_, _, err = websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://example.com"}}})
	if err == nil {
		t.Fatal("a page of another origin must not attach a terminal on the host")
	}
}

func TestLiveIgnoresTheMachineAnAbsoluteRequestTargetNames(t *testing.T) {
	api, _ := liveAPI(t)
	daemon, err := url.Parse(api.url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", daemon.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	request := "GET http://evil.example/api/v1/worker-hosts/vm/live/api/v1/sessions/vm-app-1/live-echo HTTP/1.1\r\n" +
		"Host: evil.example\r\nOrigin: " + rendererOrigin + "\r\nConnection: close\r\n\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("absolute-form live read = %d %s", resp.StatusCode, raw)
	}
	seen := decodeLive(t, liveReply{body: string(raw)})
	if seen["path"] != "/api/v1/sessions/vm-app-1/live-echo" || seen["expectedHostId"] != workerhost.TestHostID {
		t.Fatalf("the paired host must get the request, pinned and with the path only: %+v", seen)
	}
}

func TestLiveFailsFastWhenTheHostNeverAnswers(t *testing.T) {
	api, fake := liveAPIWith(t, workerhost.LiveTimeouts{ResponseHeader: 300 * time.Millisecond})

	hang, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	req, _ := http.NewRequestWithContext(hang, http.MethodGet, api.url+"/api/v1/worker-hosts/vm/live/api/v1/live-hang", nil)
	req.Header.Set("Origin", rendererOrigin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("a host that never answers must fail within the response timeout, not hang: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &body)
	if resp.StatusCode != http.StatusServiceUnavailable || body.Code != "UPSTREAM_UNAVAILABLE" {
		t.Fatalf("a host that never answers = %d %s, want 503 UPSTREAM_UNAVAILABLE", resp.StatusCode, raw)
	}

	slow := api.live(http.MethodPost, "vm/live/api/v1/live-slow", map[string]string{"Origin": rendererOrigin})
	if slow.status != http.StatusOK || decodeLive(t, slow)["method"] != http.MethodPost {
		t.Fatalf("a write slower than the response timeout must still succeed: %d %s", slow.status, slow.body)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream := openLiveEvents(ctx, t, api)
	time.Sleep(600 * time.Millisecond)
	fake.PushEvent("vm-app-1")
	if !stream.await("event: session_updated") {
		t.Fatalf("an open event stream must outlive the response timeout: %v", stream.err())
	}
}

func TestLiveClosesOpenViewsWhenTheServerIsRemoved(t *testing.T) {
	api, _ := liveAPI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream := openLiveEvents(ctx, t, api)
	terminal := attachLiveTerminal(ctx, t, api)

	if got := api.call(http.MethodDelete, "/worker-hosts/vm", nil); got.Status != http.StatusNoContent {
		t.Fatalf("remove = %d %s %q", got.Status, got.Code, got.Message)
	}
	if stream.await("event: session_updated") {
		t.Fatal("no event can arrive after removal")
	}
	if ctx.Err() != nil {
		t.Fatal("the event stream stayed open after the server was removed")
	}
	if _, _, err := terminal.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("the terminal must close when the server is removed, not stay open: %v", err)
	}
	reply := api.live(http.MethodGet, "vm/live/api/v1/sessions/vm-app-1/live-echo", map[string]string{"Origin": rendererOrigin})
	if reply.status != http.StatusNotFound || !strings.Contains(reply.body, "WORKER_HOST_NOT_FOUND") {
		t.Fatalf("a live view of a removed server = %d %s", reply.status, reply.body)
	}
}

func TestLiveClosesOpenTerminalWhenTheServerIsForgotten(t *testing.T) {
	workerhost.ShortenMirrorTimings(t)
	api, fake := liveAPI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	terminal := attachLiveTerminal(ctx, t, api)

	// The hijacked terminal connection survives Stop, like one to a host that dropped off the network.
	fake.Stop()
	echoTerminal(ctx, t, terminal, "still-open")

	if got := api.call(http.MethodDelete, "/worker-hosts/vm?forget=true", nil); got.Status != http.StatusNoContent {
		t.Fatalf("forget = %d %s %q", got.Status, got.Code, got.Message)
	}
	if _, _, err := terminal.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("the terminal must close when the server is forgotten, not stay open: %v", err)
	}
}

type liveEvents struct {
	lines *bufio.Scanner
}

func openLiveEvents(ctx context.Context, t *testing.T, api *controllerAPI) *liveEvents {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, api.url+"/api/v1/worker-hosts/vm/live/api/v1/events?after=latest", nil)
	req.Header.Set("Origin", rendererOrigin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events = %d", resp.StatusCode)
	}
	stream := &liveEvents{lines: bufio.NewScanner(resp.Body)}
	if !stream.await("event: cursor") {
		t.Fatalf("no first event: %v", stream.err())
	}
	return stream
}

func (e *liveEvents) await(line string) bool {
	for e.lines.Scan() {
		if e.lines.Text() == line {
			return true
		}
	}
	return false
}

func (e *liveEvents) err() error { return e.lines.Err() }

func attachLiveTerminal(ctx context.Context, t *testing.T, api *controllerAPI) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(api.url, "http") + "/api/v1/worker-hosts/vm/live/mux"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {rendererOrigin}}})
	if err != nil {
		t.Fatalf("attach the host's terminal: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	echoTerminal(ctx, t, conn, "hello")
	return conn
}

func echoTerminal(ctx context.Context, t *testing.T, conn *websocket.Conn, text string) {
	t.Helper()
	if err := conn.Write(ctx, websocket.MessageText, []byte(text)); err != nil {
		t.Fatal(err)
	}
	_, got, err := conn.Read(ctx)
	if err != nil || string(got) != "echo:"+text {
		t.Fatalf("terminal echo = %q, %v", got, err)
	}
}
