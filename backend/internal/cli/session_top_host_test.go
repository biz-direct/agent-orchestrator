package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const topMemoryWithHostBody = `{"sessions":[
	{"sessionId":"demo-1","rssBytes":641728512,"processCount":5,"sampledAt":"2026-09-18T00:00:00Z","processes":[]},
	{"sessionId":"demo-2","rssBytes":2254857830,"processCount":9,"sampledAt":"2026-09-18T00:00:00Z","processes":[]}],
	"system":{"totalBytes":34359738368,"availableBytes":6442450944,"swapTotalBytes":4294967296,"swapUsedBytes":1073741824,
	"swapBytesPerSec":2097152,"swapMeasured":true,"cpuCount":10,"load1":5,"cpuPercent":0,"cpuMeasured":false,
	"pressureRaw":2,"pressureSource":"memorystatus","pressureLevel":"warn"}}`

// A Windows host: no load average, no swap traffic counter yet.
const topMemoryWindowsBody = `{"sessions":[],
	"system":{"totalBytes":17179869184,"availableBytes":8589934592,"swapTotalBytes":0,"swapUsedBytes":0,
	"swapBytesPerSec":0,"swapMeasured":false,"cpuCount":8,"load1":-1,"cpuPercent":0,"cpuMeasured":false,
	"pressureRaw":50,"pressureSource":"available_pct","pressureLevel":"normal"}}`

func TestSessionTop_PrintsHostSummaryAboveSessions(t *testing.T) {
	cfg := setConfigEnv(t)
	srv := sessionTopServer(t, http.StatusOK, topMemoryWithHostBody)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "session", "top")
	if err != nil {
		t.Fatalf("session top failed: %v\nstderr=%s", err, errOut)
	}
	host, list, ok := strings.Cut(out, "\n\n")
	if !ok {
		t.Fatalf("host summary should be one block before the list:\n%s", out)
	}
	for _, want := range []string{
		"PRESSURE  warn (memorystatus 2)",
		"MEMORY    6.0 GB available of 32.0 GB",
		"LOAD      0.50 per core (5.00 over 10 cores)",
		"SWAP      2.0 MB/s (1.0 GB of 4.0 GB used)",
		"SESSIONS  2 live",
	} {
		if !strings.Contains(host, want) {
			t.Errorf("host summary missing %q:\n%s", want, host)
		}
	}
	if !strings.HasPrefix(list, "SESSION") || !strings.Contains(list, "demo-2") {
		t.Fatalf("session list should follow the host summary:\n%s", out)
	}
}

func TestSessionTop_HostReadingsUnavailableAreNotZero(t *testing.T) {
	cfg := setConfigEnv(t)
	srv := sessionTopServer(t, http.StatusOK, topMemoryWindowsBody)
	writeRunFileFor(t, cfg, srv)

	out, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "session", "top")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"LOAD      unavailable", "SWAP      unavailable", "PRESSURE  normal (available_pct 50)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}

	out, _, err = executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "session", "top", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Meta struct {
			Host map[string]any `json:"host"`
		} `json:"meta"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out)
	}
	host := parsed.Meta.Host
	for _, field := range []string{"load1", "loadPerCore", "swapBytesPerSec"} {
		if v, ok := host[field]; !ok || v != nil {
			t.Errorf("%s = %v (present %v), want null", field, v, ok)
		}
	}
	if host["totalBytes"] != float64(16<<30) || host["pressureLevel"] != "normal" {
		t.Errorf("host = %v", host)
	}
}

// Without any host reading every field is null, and the list still prints.
func TestSessionTop_NoHostReadingIsUnavailable(t *testing.T) {
	cfg := setConfigEnv(t)
	srv := sessionTopServer(t, http.StatusOK, topMemoryBody)
	writeRunFileFor(t, cfg, srv)

	out, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "session", "top")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PRESSURE  unavailable", "MEMORY    unavailable", "SESSIONS  2 live"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
}

func TestSessionTop_JSONIncludesHostReadings(t *testing.T) {
	cfg := setConfigEnv(t)
	srv := sessionTopServer(t, http.StatusOK, topMemoryWithHostBody)
	writeRunFileFor(t, cfg, srv)

	out, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "session", "top", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Data []json.RawMessage `json:"data"`
		Meta struct {
			Host sessionTopHost `json:"host"`
		} `json:"meta"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out)
	}
	h := parsed.Meta.Host
	if h.PressureLevel == nil || *h.PressureLevel != "warn" || h.PressureSource == nil || *h.PressureSource != "memorystatus" ||
		h.PressureRaw == nil || *h.PressureRaw != 2 {
		t.Fatalf("pressure wrong: %s", out)
	}
	if h.AvailableBytes == nil || *h.AvailableBytes != 6<<30 || h.TotalBytes == nil || *h.TotalBytes != 32<<30 {
		t.Fatalf("memory wrong: %s", out)
	}
	if h.LoadPerCore == nil || *h.LoadPerCore != 0.5 || h.Load1 == nil || *h.Load1 != 5 || h.CPUCount == nil || *h.CPUCount != 10 {
		t.Fatalf("load wrong: %s", out)
	}
	if h.SwapBytesPerSec == nil || *h.SwapBytesPerSec != 2<<20 || h.SwapUsedBytes == nil || *h.SwapUsedBytes != 1<<30 {
		t.Fatalf("swap wrong: %s", out)
	}
	if h.LiveSessions != 2 || len(parsed.Data) != 3 {
		t.Fatalf("live sessions = %d, rows = %d", h.LiveSessions, len(parsed.Data))
	}
}

// A parked worker counts as parked, not live, and each paired server's slot
// usage shows on its own row, so one command answers "is there room?".
func TestSessionTop_ShowsParkedCountAndServerSlots(t *testing.T) {
	cfg := setConfigEnv(t)
	var parked map[string]any
	_ = json.Unmarshal([]byte(sessionJSON("demo-3", "demo", "worker", "idle", false)), &parked)
	parked["status"] = "parked"
	parked["parked"] = map[string]any{"parkedAt": "2026-12-11T10:00:00Z", "reason": "idle"}
	parkedJSON, _ := json.Marshal(parked)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/sessions":
			_, _ = io.WriteString(w, `{"sessions":[`+sessionJSON("demo-1", "demo", "worker", "working", false)+`,`+string(parkedJSON)+`]}`)
		case "/api/v1/usage/sessions/memory":
			_, _ = io.WriteString(w, topMemoryWithHostBody)
		case "/api/v1/worker-hosts":
			_, _ = io.WriteString(w, `{"hosts":[{"name":"vm","url":"https://vm:3001","state":"ready","liveWorkers":2,"workerLimit":3},
				{"name":"box","url":"https://box:3001","state":"needs_sign_in","liveWorkers":0,"workerLimit":2}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "session", "top")
	if err != nil {
		t.Fatalf("session top failed: %v\nstderr=%s", err, errOut)
	}
	for _, want := range []string{
		"SESSIONS  1 live, 1 parked",
		"SERVERS   vm 2 of 3 slots (ready), box 0 of 2 slots (needs sign-in)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}

	out, _, err = executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "session", "top", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Meta struct {
			Host        sessionTopHost         `json:"host"`
			WorkerHosts []sessionTopWorkerHost `json:"workerHosts"`
		} `json:"meta"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out)
	}
	if parsed.Meta.Host.LiveSessions != 1 || parsed.Meta.Host.ParkedSessions != 1 {
		t.Fatalf("host = %+v", parsed.Meta.Host)
	}
	want := []sessionTopWorkerHost{{Name: "vm", State: "ready", LiveWorkers: 2, WorkerLimit: 3}, {Name: "box", State: "needs_sign_in", LiveWorkers: 0, WorkerLimit: 2}}
	if len(parsed.Meta.WorkerHosts) != 2 || parsed.Meta.WorkerHosts[0] != want[0] || parsed.Meta.WorkerHosts[1] != want[1] {
		t.Fatalf("workerHosts = %+v", parsed.Meta.WorkerHosts)
	}
}

// Without paired servers there is no SERVERS row and workerHosts is empty,
// not null; a daemon that cannot list servers still prints the summary.
func TestSessionTop_NoServersNoSlotRow(t *testing.T) {
	cfg := setConfigEnv(t)
	srv := sessionTopServer(t, http.StatusOK, topMemoryWithHostBody)
	writeRunFileFor(t, cfg, srv)

	out, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "session", "top")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "SERVERS") || strings.Contains(out, "parked") {
		t.Fatalf("unexpected rows:\n%s", out)
	}
	out, _, err = executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "session", "top", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"workerHosts": []`) || !strings.Contains(out, `"parkedSessions": 0`) {
		t.Fatalf("json missing empty workerHosts or parkedSessions:\n%s", out)
	}
}
