package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A start on a server may wait too, and says which server it waits for.
func TestSpawnOnAServerMayWaitForAnAccountWithRoom(t *testing.T) {
	cfg := setConfigEnv(t)
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/demo":
			_, _ = io.WriteString(w, `{"status":"ok","project":{"id":"demo","name":"Demo","path":"/repo/demo","repo":"https://github.com/aoagents/agent-orchestrator","defaultBranch":"main"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions":
			_ = json.NewDecoder(r.Body).Decode(&sent)
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"queuedStart":{"id":"qs-1","projectId":"demo","displayName":"worker","state":"queued","server":"host-a","nextCheckAt":"2026-12-24T03:00:00Z","expiresAt":"2026-12-30T03:00:00Z","createdAt":"2026-12-23T03:00:00Z"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "spawn", "--project", "demo", "--name", "worker", "--worker-host", "host-a", "--queue-until-reset")
	if err != nil {
		t.Fatalf("spawn failed: %v stderr=%s", err, errOut)
	}
	if sent["queueUntilReset"] != true || sent["workerHost"] != "host-a" {
		t.Fatalf("request = %v", sent)
	}
	if !strings.Contains(out, `"worker" on host-a, starts when an account has room`) {
		t.Fatalf("output = %s", out)
	}
}

func TestQueuedStartWhenNamesItsServer(t *testing.T) {
	at := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		q    queuedStartView
		want string
	}{
		{q: queuedStartView{State: "queued"}, want: "starts when an account has room"},
		{q: queuedStartView{State: "queued", Server: "pool"}, want: "on a server, starts when an account has room"},
		{q: queuedStartView{State: "queued", Server: "host-a", ResetsAt: &at}, want: "on host-a, starts at " + at.Local().Format("Mon Jan 2 15:04")},
		{q: queuedStartView{State: "failed", Server: "host-a", Reason: "server host-a was removed"}, want: "server host-a was removed"},
	} {
		if got := queuedStartWhen(tc.q); got != tc.want {
			t.Errorf("%+v = %q, want %q", tc.q, got, tc.want)
		}
	}
}
