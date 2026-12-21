package workerhost

import (
	"context"
	"strings"
	"testing"
)

// A remote Codex spawn relies on the server's own Codex sign-in: this
// computer's Codex accounts never take part (none exist in these tests), and
// a server signed in to Codex takes the worker.
func TestRemoteCodexSpawnReliesOnTheServersSignIn(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	host.set(func(h *fakeHost) { h.codexAuth = "authorized" })
	if _, err := svc.Check(ctx, "vm"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"}); err != nil {
		t.Fatalf("a server signed in to Codex must take a Codex worker: %v", err)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.spawned) != 1 || host.spawned[0]["harness"] != "codex" {
		t.Fatalf("spawned %+v", host.spawned)
	}
}

// A server whose Codex is signed out refuses a Codex worker naming Codex and
// the command that signs it in there, even though another agent is signed in
// so the server itself is connected.
func TestRemoteSpawnRefusesAnAgentSignedOutOnTheServer(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	host.set(func(h *fakeHost) { h.codexAuth = "unauthorized" })
	view, err := svc.Check(ctx, "vm")
	if err != nil {
		t.Fatal(err)
	}
	if view.State != "connected" {
		t.Fatalf("Claude Code is signed in, so the server is connected: %+v", view)
	}
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"})
	if apiCode(err) != "WORKER_HOST_NEEDS_SIGN_IN" ||
		!strings.Contains(apiMessage(err), "Codex CLI") || !strings.Contains(apiMessage(err), "codex login --device-auth") {
		t.Fatalf("want a refusal naming Codex, got %v", err)
	}
	assertNothingStarted(t, svc, host)

	// Signed in on the server since: the spawn checks again and goes through.
	host.set(func(h *fakeHost) { h.codexAuth = "authorized" })
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"}); err != nil {
		t.Fatalf("a server signed in since must take the worker: %v", err)
	}
}

// A pool skips a server whose Codex is signed out for a Codex worker, and
// says why when no server can take it.
func TestPoolSkipsAServerWhoseAgentIsSignedOut(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	hosts["a"].fake.set(func(h *fakeHost) { h.codexAuth = "unauthorized" })
	hosts["b"].fake.set(func(h *fakeHost) { h.codexAuth = "authorized" })
	for _, name := range []string{"a", "b"} {
		host, err := svc.host(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		svc.recordHealth(ctx, host, svc.checkHealth(ctx, host))
	}
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if rs.Host != "b" || len(rs.PoolChoice.Skipped) != 1 || rs.PoolChoice.Skipped[0].Code != "WORKER_HOST_NEEDS_SIGN_IN" ||
		!strings.Contains(rs.PoolChoice.Skipped[0].Reason, "Codex") {
		t.Fatalf("%+v on %s", rs.PoolChoice, rs.Host)
	}

	hosts["b"].fake.set(func(h *fakeHost) { h.codexAuth = "unauthorized" })
	b, err := svc.host(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	svc.recordHealth(ctx, b, svc.checkHealth(ctx, b))
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex"})
	_, servers := poolRefusalOf(t, err)
	if len(servers) != 2 || servers[0].Code != "WORKER_HOST_NEEDS_SIGN_IN" || servers[1].Code != "WORKER_HOST_NEEDS_SIGN_IN" {
		t.Fatalf("every server needs Codex signed in: %+v", servers)
	}
}

// A server whose AO still runs the desktop Codex account check answers
// CODEX_ACCOUNT_AUTH_UNVERIFIED, whose message points at Settings on the
// server. It is reported as the server needing Codex signed in, and a pool
// tries the next server, since no worker exists on the one that refused.
func TestHostCodexAccountRefusalIsReportedAsTheServerNeedingSignIn(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	host.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "CODEX_ACCOUNT_AUTH_UNVERIFIED", Message: "Add or sign in to a Codex account in Settings before starting a Codex session"}
	})
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"})
	if apiCode(err) != "WORKER_HOST_NEEDS_SIGN_IN" || !strings.Contains(apiMessage(err), "Codex") ||
		!strings.Contains(apiMessage(err), "codex login --device-auth") || strings.Contains(apiMessage(err), "Settings") {
		t.Fatalf("got %v", err)
	}

	pool, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	hosts["a"].fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "CODEX_ACCOUNT_AUTH_UNVERIFIED", Message: "Add or sign in to a Codex account in Settings"}
	})
	hosts["b"].fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "CODEX_ACCOUNT_AUTH_UNVERIFIED", Message: "Add or sign in to a Codex account in Settings"}
	})
	_, err = pool.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex"})
	_, servers := poolRefusalOf(t, err)
	if len(servers) != 2 || servers[0].Code != "WORKER_HOST_NEEDS_SIGN_IN" || servers[1].Code != "WORKER_HOST_NEEDS_SIGN_IN" {
		t.Fatalf("both servers were tried and each needs Codex signed in: %+v", servers)
	}
}

// A server is signed in to Codex from this computer through its own device
// sign-in: this computer relays the link and code, and once the sign-in has
// succeeded the server re-checks Codex and leaves needs sign-in.
func TestServerSignsInToCodexFromThisComputer(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	host.set(func(h *fakeHost) { h.agentSignedOut, h.codexAuth = true, "unauthorized" })
	if view, err := svc.Check(ctx, "vm"); err != nil || view.State != "needs_sign_in" {
		t.Fatalf("no agent is signed in: %+v %v", view, err)
	}

	if _, err := svc.StartAgentSignIn(ctx, "vm", "claude-code"); apiCode(err) != "WORKER_HOST_SIGN_IN_AGENT_UNSUPPORTED" {
		t.Fatalf("only Codex is supported, got %v", err)
	}
	started, err := svc.StartAgentSignIn(ctx, "vm", "codex")
	if err != nil {
		t.Fatal(err)
	}
	if started.ID != "op-1" || started.Status != "running" || started.DeviceCode != "" {
		t.Fatalf("a server answers the start before Codex prints its code: %+v", started)
	}
	running, err := svc.AgentSignIn(ctx, "vm", "codex", started.ID)
	if err != nil || running.Status != "running" || running.DeviceCode != "ABCD-1234" || running.LoginURL == "" || running.Server != nil {
		t.Fatalf("a running sign-in carries the code and re-checks nothing: %+v %v", running, err)
	}

	host.set(func(h *fakeHost) { h.signInStatus, h.codexAuth = "succeeded", "authorized" })
	done, err := svc.AgentSignIn(ctx, "vm", "codex", started.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != "succeeded" || done.DeviceCode != "" || done.Server == nil || done.Server.State != "connected" {
		t.Fatalf("a succeeded sign-in returns the re-checked server: %+v", done)
	}
	host.mu.Lock()
	methods, probed := host.signInMethods, host.probed
	host.mu.Unlock()
	if len(methods) != 1 || methods[0] != "codex:device_code" || len(probed) != 1 || probed[0] != "codex" {
		t.Fatalf("started %v, probed %v", methods, probed)
	}

	cancelled, err := svc.CancelAgentSignIn(ctx, "vm", "codex", started.ID)
	if err != nil || cancelled.Status != "cancelled" {
		t.Fatalf("cancel: %+v %v", cancelled, err)
	}
}
