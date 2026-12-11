package workerhost_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
			if reply.status != tc.status || body.Code != tc.code {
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
