package workerhost

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func checkState(t *testing.T, svc *Service, want domain.WorkerHostState, reasonPart string) {
	t.Helper()
	view, err := svc.Check(context.Background(), "vm")
	if err != nil {
		t.Fatal(err)
	}
	if view.State != want || !strings.Contains(view.StateReason, reasonPart) {
		t.Fatalf("state = %q (%q), want %q containing %q", view.State, view.StateReason, want, reasonPart)
	}
}

func TestHealthRequestsParkingOnlyForMemoryPressure(t *testing.T) {
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	host.set(func(h *fakeHost) { h.capacity = capacityFixture(10, 8) })
	pairWithLimit(t, svc, url, 3)
	floor, load := 5.0, 1.5
	setAutoLimit(t, svc, "vm", &AutoLimitChange{MinFreeGB: &floor, LoadPerCore: &load})

	for _, tc := range []struct {
		availableGB float64
		reason      string
		parkCalls   int
	}{
		{10, "load", 0},
		{3, "memory", 1},
		{4.5, "floor", 2},
	} {
		host.set(func(h *fakeHost) { h.capacity = capacityFixture(tc.availableGB, 8) })
		view, err := svc.Check(t.Context(), "vm")
		if err != nil {
			t.Fatal(err)
		}
		if view.Capacity == nil || view.Capacity.PressureReason != tc.reason {
			t.Fatalf("capacity = %+v, want pressure reason %q", view.Capacity, tc.reason)
		}
		host.mu.Lock()
		parkCalls := host.capacityParks
		host.mu.Unlock()
		if parkCalls != tc.parkCalls {
			t.Fatalf("park requests with pressure reason %q = %d, want %d", tc.reason, parkCalls, tc.parkCalls)
		}
	}
}

// A failed sign-in check proves nothing, so it never promotes a host to
// connected: the last observation stands until a check succeeds.
func TestHealthKeepsLastObservationWhenSignInCheckFails(t *testing.T) {
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(context.Background(), PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	checkState(t, svc, domain.WorkerHostStateConnected, "")

	host.set(func(h *fakeHost) { h.githubFails = true })
	checkState(t, svc, domain.WorkerHostStateConnected, "")

	host.set(func(h *fakeHost) { h.githubFails = false; h.agentSignedOut = true })
	checkState(t, svc, domain.WorkerHostStateNeedsSignIn, "Sign in to Claude Code on the server: run `claude auth login` there")

	// The agent check now fails, GitHub is fine: still needs sign-in.
	host.set(func(h *fakeHost) { h.readinessFails = true })
	checkState(t, svc, domain.WorkerHostStateNeedsSignIn, "Sign in to Claude Code on the server: run `claude auth login` there")
	// An inconclusive agent snapshot behaves the same.
	host.set(func(h *fakeHost) { h.readinessFails = false; h.agentAuth = "unknown" })
	checkState(t, svc, domain.WorkerHostStateNeedsSignIn, "Sign in to Claude Code on the server: run `claude auth login` there")
	// Both checks failing too.
	host.set(func(h *fakeHost) { h.githubFails = true; h.readinessFails = true })
	checkState(t, svc, domain.WorkerHostStateNeedsSignIn, "Sign in to Claude Code on the server: run `claude auth login` there")

	// A definite signed-out answer still wins over a failed check.
	host.set(func(h *fakeHost) {
		h.readinessFails = false
		h.agentAuth = ""
		h.agentSignedOut = false
		h.githubFails = false
		h.githubSignedOut = true
	})
	checkState(t, svc, domain.WorkerHostStateNeedsSignIn, "Sign in to GitHub on the server")

	host.set(func(h *fakeHost) { h.githubSignedOut = false })
	checkState(t, svc, domain.WorkerHostStateConnected, "")
}

// With no earlier observation, an inconclusive check leaves the host unknown
// and says which check could not be confirmed.
func TestHealthUnknownWhenFirstSignInCheckIsInconclusive(t *testing.T) {
	cases := []struct {
		name   string
		change func(*fakeHost)
		reason string
	}{
		{"github status fails", func(h *fakeHost) { h.githubFails = true }, "Could not confirm the sign-in to GitHub on the server"},
		{"readiness fails", func(h *fakeHost) { h.readinessFails = true }, "Could not confirm the sign-in to a coding agent on the server"},
		{"agent unknown", func(h *fakeHost) { h.agentAuth = "unknown" }, "Could not confirm the sign-in to a coding agent on the server"},
		// configured means a credential on disk that nothing has verified.
		{"only agent configured", func(h *fakeHost) { h.agentAuth = "configured" }, "Could not confirm the sign-in to a coding agent on the server"},
		// A stored credential the provider check could not reach stays open.
		{"agent configured, provider unreachable", func(h *fakeHost) {
			h.agentAuth = "configured"
			h.agentDiagnostics = []string{"provider_unreachable", "credential_present"}
		}, "Could not confirm the sign-in to a coding agent on the server"},
		{"both fail", func(h *fakeHost) { h.githubFails = true; h.readinessFails = true }, "GitHub and a coding agent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
			host.set(tc.change)
			view, err := svc.Pair(context.Background(), PairInput{Name: "vm", URL: url, Password: testPassword})
			if err != nil {
				t.Fatal(err)
			}
			if view.State != domain.WorkerHostStateUnknown || !strings.Contains(view.StateReason, tc.reason) {
				t.Fatalf("state = %q (%q), want unknown containing %q", view.State, view.StateReason, tc.reason)
			}
		})
	}
}

// A stored login whose access token expired but whose refresh token is still
// valid is signed in: the agent renews it on its next run. Right after pairing,
// before any worker has run, the host reads connected (#130).
func TestHealthConnectedWhenAgentLoginAwaitsRenewal(t *testing.T) {
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	host.set(func(h *fakeHost) {
		h.agentAuth = "configured"
		h.agentDiagnostics = []string{"token_renewal_pending", "credential_present"}
	})
	view, err := svc.Pair(context.Background(), PairInput{Name: "vm", URL: url, Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	if view.State != domain.WorkerHostStateConnected || view.StateReason != "" {
		t.Fatalf("state = %q (%q), want connected", view.State, view.StateReason)
	}
	checkState(t, svc, domain.WorkerHostStateConnected, "")
}

// A slow report listing must not hold the health checks back.
func TestHealthUpdatesWhileReportRelayStalls(t *testing.T) {
	oldRelay, oldHealth := relayInterval, healthInterval
	relayInterval, healthInterval = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { relayInterval, healthInterval = oldRelay, oldHealth })

	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", DisplayName: "task"}); err != nil {
		t.Fatal(err)
	}
	stall, asked := make(chan struct{}), make(chan struct{}, 1)
	host.set(func(h *fakeHost) { h.reportsStall = stall; h.reportsAsked = asked })

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { svc.Run(runCtx); close(done) }()
	t.Cleanup(func() {
		cancel()
		close(stall)
		<-done
	})

	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay never asked for reports")
	}
	// The relay is now stuck on the listing; health must still move.
	host.set(func(h *fakeHost) { h.agentSignedOut = true })
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, _, err := svc.registry.GetWorkerHost(ctx, "vm")
		if err != nil {
			t.Fatal(err)
		}
		if got.Health.State == domain.WorkerHostStateNeedsSignIn {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("health stayed %q while the relay was stalled", got.Health.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A release check that never answers must not hold the health checks back.
func TestHealthUpdatesWhileAutoUpdateStalls(t *testing.T) {
	oldRelay, oldHealth := relayInterval, healthInterval
	relayInterval, healthInterval = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { relayInterval, healthInterval = oldRelay, oldHealth })

	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	choice := AutoUpdateOn
	if _, err := svc.UpdateSettings(ctx, "vm", SettingsChange{AutoUpdate: &choice}); err != nil {
		t.Fatal(err)
	}
	svc.version = "0.3.4"
	svc.setRelease("vm", "0.3.3")
	asked := make(chan struct{}, 1)
	svc.releasePublished = func(ctx context.Context, _ string) (bool, error) {
		select {
		case asked <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return false, ctx.Err()
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { svc.Run(runCtx); close(done) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("automatic updates never checked the release")
	}
	// The release check is now stuck; health must still move.
	host.set(func(h *fakeHost) { h.agentSignedOut = true })
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, _, err := svc.registry.GetWorkerHost(ctx, "vm")
		if err != nil {
			t.Fatal(err)
		}
		if got.Health.State == domain.WorkerHostStateNeedsSignIn {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("health stayed %q while the release check was stalled", got.Health.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
