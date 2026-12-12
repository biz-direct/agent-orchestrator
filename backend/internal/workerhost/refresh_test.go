package workerhost

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func pairedTestService(t *testing.T) (*Service, *fakeHost) {
	t.Helper()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	if _, err := svc.Pair(context.Background(), PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	return svc, host
}

func identityCalls(host *fakeHost) int {
	host.mu.Lock()
	defer host.mu.Unlock()
	return host.identityCalls
}

// expireRefreshCooldown makes the server's last refresh old enough that the
// next one checks it again.
func expireRefreshCooldown(svc *Service, name string) {
	svc.refreshMu.Lock()
	defer svc.refreshMu.Unlock()
	svc.refreshedAt[name] = svc.refreshedAt[name].Add(-refreshCooldown)
}

// Needs sign-in names each missing sign-in and the command that fixes it on
// the server, and the view lists every sign-in with its state.
func TestRefreshSaysWhichSignInIsMissingAndHowToFixIt(t *testing.T) {
	svc, host := pairedTestService(t)
	host.set(func(h *fakeHost) {
		h.githubSignedOut = true
		h.agentSignedOut = true
		h.codexAuth = "unauthorized"
	})
	view, err := svc.Refresh(context.Background(), "vm")
	if err != nil {
		t.Fatal(err)
	}
	wantReason := "Sign in to GitHub and a coding agent (Claude Code or Codex CLI) on the server: run `gh auth login` and `claude auth login` or `codex login --device-auth` there"
	if view.State != domain.WorkerHostStateNeedsSignIn || view.StateReason != wantReason {
		t.Fatalf("state = %q (%q), want needs_sign_in (%q)", view.State, view.StateReason, wantReason)
	}
	want := []SignIn{
		{ID: "github", Label: "GitHub", State: SignInSignedOut, Fix: "gh auth login"},
		{ID: "claude-code", Label: "Claude Code", State: SignInSignedOut, Fix: "claude auth login"},
		{ID: "codex", Label: "Codex CLI", State: SignInSignedOut, Fix: "codex login --device-auth"},
	}
	if !reflect.DeepEqual(view.SignIns, want) {
		t.Fatalf("sign-ins = %+v, want %+v", view.SignIns, want)
	}
	// Get shows the same, from what the check recorded.
	got, err := svc.Get(context.Background(), "vm")
	if err != nil || !reflect.DeepEqual(got.SignIns, want) {
		t.Fatalf("get sign-ins = %+v (%v), want %+v", got.SignIns, err, want)
	}

	// Signing in to one agent on the server is enough.
	host.set(func(h *fakeHost) { h.githubSignedOut = false; h.codexAuth = "authorized" })
	expireRefreshCooldown(svc, "vm")
	view, err = svc.Refresh(context.Background(), "vm")
	if err != nil {
		t.Fatal(err)
	}
	if view.State != domain.WorkerHostStateConnected || view.StateReason != "" {
		t.Fatalf("state = %q (%q), want connected", view.State, view.StateReason)
	}
	if view.SignIns[2].State != SignInSignedIn || view.SignIns[1].State != SignInSignedOut {
		t.Fatalf("sign-ins = %+v", view.SignIns)
	}
}

// A server that cannot be checked shows no sign-ins, rather than stale ones.
func TestRefreshDropsSignInsOfAnUnreachableServer(t *testing.T) {
	svc, host := pairedTestService(t)
	if view, _ := svc.Get(context.Background(), "vm"); len(view.SignIns) == 0 {
		t.Fatal("pairing checked the sign-ins, so the view lists them")
	}
	host.set(func(h *fakeHost) { h.revoked = true })
	view, err := svc.Refresh(context.Background(), "vm")
	if err != nil {
		t.Fatal(err)
	}
	if view.State != domain.WorkerHostStateUnreachable || view.SignIns != nil {
		t.Fatalf("view = %q with sign-ins %+v, want unreachable with none", view.State, view.SignIns)
	}
}

func TestSignInReason(t *testing.T) {
	cases := []struct {
		name          string
		github, agent signInResult
		agents        []SignIn
		want          string
	}{
		{"github only", signedOut, signedIn, nil, "Sign in to GitHub on the server: run `gh auth login` there"},
		{"one agent", signedIn, signedOut, []SignIn{agentSignInOf("claude-code", "", signedOut)}, "Sign in to Claude Code on the server: run `claude auth login` there"},
		{"agent with no known command", signedIn, signedOut, []SignIn{agentSignInOf("aider", "Aider", signedOut)}, "Sign in to Aider on the server"},
		{"no agent installed", signedIn, signedOut, nil, "Sign in to a coding agent on the server. No coding agent is installed there; install one, such as Claude Code"},
		{"an unconfirmed agent is not listed", signedIn, signedOut, []SignIn{agentSignInOf("codex", "", signedOut), agentSignInOf("aider", "Aider", signInUnconfirmed)}, "Sign in to Codex on the server: run `codex login --device-auth` there"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := signInReason(tc.github, tc.agent, tc.agents); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

// Refreshes of a server that arrive while one runs share its check.
func TestRefreshCoalescesConcurrentRefreshes(t *testing.T) {
	svc, host := pairedTestService(t)
	before := identityCalls(host)
	hold := make(chan struct{})
	host.set(func(h *fakeHost) { h.identityHold = hold; h.agentSignedOut = true })

	const callers = 5
	views := make([]HostView, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			views[i], errs[i] = svc.Refresh(context.Background(), "vm")
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for identityCalls(host) == before {
		if time.Now().After(deadline) {
			t.Fatal("no refresh reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Let the late callers join the check under way before it ends.
	time.Sleep(50 * time.Millisecond)
	close(hold)
	wg.Wait()
	if got := identityCalls(host) - before; got != 1 {
		t.Fatalf("%d concurrent refreshes made %d checks, want 1", callers, got)
	}
	for i := range callers {
		if errs[i] != nil || views[i].State != domain.WorkerHostStateNeedsSignIn {
			t.Fatalf("caller %d: %q, %v", i, views[i].State, errs[i])
		}
	}
}

// A refresh soon after the last returns the state that one recorded without
// checking the server again; after the cooldown it checks again.
func TestRefreshIsRateLimited(t *testing.T) {
	svc, host := pairedTestService(t)
	if _, err := svc.Refresh(context.Background(), "vm"); err != nil {
		t.Fatal(err)
	}
	calls := identityCalls(host)
	host.set(func(h *fakeHost) { h.agentSignedOut = true })
	for range 10 {
		view, err := svc.Refresh(context.Background(), "vm")
		if err != nil {
			t.Fatal(err)
		}
		if view.State != domain.WorkerHostStateConnected {
			t.Fatalf("a refresh inside the cooldown checked the server: %q", view.State)
		}
	}
	if got := identityCalls(host); got != calls {
		t.Fatalf("refreshes inside the cooldown made %d checks", got-calls)
	}
	expireRefreshCooldown(svc, "vm")
	view, err := svc.Refresh(context.Background(), "vm")
	if err != nil {
		t.Fatal(err)
	}
	if view.State != domain.WorkerHostStateNeedsSignIn || identityCalls(host) != calls+1 {
		t.Fatalf("after the cooldown: %q with %d checks, want needs_sign_in with 1", view.State, identityCalls(host)-calls)
	}
}

// A caller that gives up does not cancel the check the others wait on.
func TestRefreshCallerThatGivesUpLeavesTheCheckRunning(t *testing.T) {
	svc, host := pairedTestService(t)
	before := identityCalls(host)
	hold := make(chan struct{})
	host.set(func(h *fakeHost) { h.identityHold = hold })

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := svc.Refresh(ctx, "vm")
		first <- err
	}()
	for identityCalls(host) == before {
		time.Sleep(5 * time.Millisecond)
	}
	second := make(chan HostView, 1)
	go func() {
		view, _ := svc.Refresh(context.Background(), "vm")
		second <- view
	}()
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that gave up got %v", err)
	}
	close(hold)
	select {
	case view := <-second:
		if view.State != domain.WorkerHostStateConnected {
			t.Fatalf("the waiting caller got %q", view.State)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting caller never got the result")
	}
}

func TestRefreshUnknownServer(t *testing.T) {
	svc, _ := pairedTestService(t)
	if _, err := svc.Refresh(context.Background(), "nope"); err == nil {
		t.Fatal("refreshing an unknown server succeeded")
	}
}

// Refresh all checks each server and lists it; it is rate limited per server.
func TestRefreshAll(t *testing.T) {
	svc, host := pairedTestService(t)
	host.set(func(h *fakeHost) { h.githubSignedOut = true })
	views, err := svc.RefreshAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Name != "vm" || views[0].State != domain.WorkerHostStateNeedsSignIn {
		t.Fatalf("views = %+v", views)
	}
	calls := identityCalls(host)
	if _, err := svc.RefreshAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if identityCalls(host) != calls {
		t.Fatal("refresh all inside the cooldown checked the server again")
	}
}

// A removed server's cooldown and sign-ins go with it.
func TestRemoveForgetsRefreshState(t *testing.T) {
	svc, _ := pairedTestService(t)
	if _, err := svc.Refresh(context.Background(), "vm"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(context.Background(), "vm", false); err != nil {
		t.Fatal(err)
	}
	svc.refreshMu.Lock()
	_, cooling := svc.refreshedAt["vm"]
	svc.refreshMu.Unlock()
	if cooling || len(svc.signInsOf("vm")) != 0 {
		t.Fatal("the removed server's refresh state was kept")
	}
}
