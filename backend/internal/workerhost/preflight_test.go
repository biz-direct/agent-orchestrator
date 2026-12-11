package workerhost

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// gitIn runs git in dir and returns its trimmed output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newClone returns an up-to-date clone of a fresh origin with one commit on main, and the origin.
func newClone(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	clone := filepath.Join(root, "clone")
	gitIn(t, root, "init", "--bare", "-b", "main", origin)
	gitIn(t, root, "clone", origin, clone)
	gitIn(t, clone, "checkout", "-b", "main")
	gitIn(t, clone, "commit", "--allow-empty", "-m", "first")
	gitIn(t, clone, "push", "origin", "main")
	return clone, origin
}

func commitIn(t *testing.T, dir, message string) {
	t.Helper()
	gitIn(t, dir, "commit", "--allow-empty", "-m", message)
}

// pairedWithClone pairs fake host "vm"; project "app" is the clone, starting from main.
func pairedWithClone(t *testing.T) (*Service, *fakeHost, string, string) {
	t.Helper()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	clone, origin := newClone(t)
	svc.projects = fakeProjects{repo: "https://github.com/acme/app.git", path: clone, defaultBranch: "main"}
	if _, err := svc.Pair(context.Background(), PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	return svc, host, clone, origin
}

func apiMessage(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Message
	}
	return ""
}

// assertNothingStarted checks the host cloned and started nothing and no worker was recorded.
func assertNothingStarted(t *testing.T, svc *Service, host *fakeHost) {
	t.Helper()
	host.mu.Lock()
	projects, spawned := len(host.projects), len(host.spawned)
	host.mu.Unlock()
	if projects != 0 || spawned != 0 {
		t.Fatalf("a refused spawn must not reach the host: %d projects, %d spawns", projects, spawned)
	}
	workers, err := svc.registry.ListRemoteWorkers(context.Background())
	if err != nil || len(workers) != 0 {
		t.Fatalf("a refused spawn must record no worker: %+v, %v", workers, err)
	}
}

func TestSpawnRefusesAStartBranchWithUnpushedCommits(t *testing.T) {
	ctx := context.Background()
	svc, host, clone, origin := pairedWithClone(t)
	pushed := gitIn(t, origin, "rev-parse", "main")
	commitIn(t, clone, "local one")
	commitIn(t, clone, "local two")

	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Prompt: "do it"})
	if apiCode(err) != "WORKER_HOST_BRANCH_NOT_PUSHED" {
		t.Fatalf("got %v", err)
	}
	if msg := apiMessage(err); !strings.Contains(msg, "Branch main has 2 commits") || !strings.Contains(msg, "git push origin main") {
		t.Fatalf("the refusal must name the branch and tell the user to push: %q", msg)
	}
	assertNothingStarted(t, svc, host)
	if got := gitIn(t, origin, "rev-parse", "main"); got != pushed {
		t.Fatalf("AO must push nothing itself: origin main moved from %s to %s", pushed, got)
	}

	// Pushed, the same spawn is clean.
	gitIn(t, clone, "push", "origin", "main")
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Prompt: "do it"}); err != nil {
		t.Fatalf("a pushed start branch must spawn: %v", err)
	}
}

func TestSpawnChecksTheRequestedBaseAndAnExistingWorkerBranch(t *testing.T) {
	ctx := context.Background()
	svc, host, clone, _ := pairedWithClone(t)

	// A base branch that was never pushed.
	gitIn(t, clone, "checkout", "-b", "feature")
	commitIn(t, clone, "feature work")
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", BaseBranch: "origin/feature"})
	if apiCode(err) != "WORKER_HOST_BRANCH_NOT_PUSHED" || !strings.Contains(apiMessage(err), "Branch feature is not on origin") {
		t.Fatalf("an unpushed base branch must be refused, got %v", err)
	}

	// The worker's own branch, when it exists here with commits no origin branch has.
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Branch: "feature"})
	if apiCode(err) != "WORKER_HOST_BRANCH_NOT_PUSHED" || !strings.Contains(apiMessage(err), "feature") {
		t.Fatalf("an unpushed worker branch must be refused, got %v", err)
	}
	assertNothingStarted(t, svc, host)

	// A base branch that exists only here, even with nothing of its own, is not
	// on origin, so the server's clone could not start from it.
	gitIn(t, clone, "checkout", "main")
	gitIn(t, clone, "branch", "stack-base")
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", BaseBranch: "stack-base"})
	if apiCode(err) != "WORKER_HOST_BRANCH_NOT_PUSHED" || !strings.Contains(apiMessage(err), "Branch stack-base is not on origin") {
		t.Fatalf("a base branch missing from origin must be refused, got %v", err)
	}

	// Main's commits pushed only to another origin branch are still missing from origin/main.
	commitIn(t, clone, "on main, pushed elsewhere")
	gitIn(t, clone, "push", "origin", "main:elsewhere")
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if apiCode(err) != "WORKER_HOST_BRANCH_NOT_PUSHED" || !strings.Contains(apiMessage(err), "Branch main has a commit that is not on origin") {
		t.Fatalf("main ahead of origin/main must be refused, got %v", err)
	}
	assertNothingStarted(t, svc, host)

	// A pushed base, and a worker branch absent here, are clean.
	gitIn(t, clone, "push", "origin", "main")
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Branch: "ao/new-work"}); err != nil {
		t.Fatalf("a pushed base must spawn: %v", err)
	}
}

func TestSpawnRefusesAProjectWithNoOriginBeforeCloningAnything(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if apiCode(err) != "WORKER_HOST_PROJECT_HAS_NO_REMOTE" || !strings.Contains(apiMessage(err), "Project app has no origin repository") {
		t.Fatalf("got %v", err)
	}
	assertNothingStarted(t, svc, host)
}

func TestSpawnRefusesAnUnreachableHostAndAcceptsItOnceBack(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	host.mu.Lock()
	host.identity = "h_someone_else"
	host.mu.Unlock()
	if view, err := svc.Check(ctx, "vm"); err != nil || view.State != domain.WorkerHostStateUnreachable {
		t.Fatalf("check: %+v, %v", view, err)
	}

	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if apiCode(err) != "WORKER_HOST_UNREACHABLE" || !strings.Contains(apiMessage(err), "Server vm cannot be reached") {
		t.Fatalf("got %v", err)
	}
	assertNothingStarted(t, svc, host)

	// Back: the spawn re-checks without waiting for the next health check.
	host.mu.Lock()
	host.identity = ""
	host.mu.Unlock()
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("a host that is back must take the worker: %v", err)
	}
}

func TestSpawnRefusesAHostThatNeedsASignInNamingWhichOne(t *testing.T) {
	ctx := context.Background()
	svc, host, _, _ := pairedWithClone(t)
	cases := []struct {
		github, agent bool
		want          string
	}{
		{github: true, want: "Sign in to GitHub on the server"},
		{agent: true, want: "Sign in to a coding agent on the server"},
		{github: true, agent: true, want: "Sign in to GitHub and a coding agent on the server"},
	}
	for _, tc := range cases {
		host.mu.Lock()
		host.githubSignedOut, host.agentSignedOut = tc.github, tc.agent
		host.mu.Unlock()
		if _, err := svc.Check(ctx, "vm"); err != nil {
			t.Fatal(err)
		}
		_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
		if apiCode(err) != "WORKER_HOST_NEEDS_SIGN_IN" || !strings.Contains(apiMessage(err), tc.want) {
			t.Fatalf("want a refusal naming %q, got %v", tc.want, err)
		}
		assertNothingStarted(t, svc, host)
	}

	// Signed in on the server: the next spawn checks again and goes through.
	host.mu.Lock()
	host.githubSignedOut, host.agentSignedOut = false, false
	host.mu.Unlock()
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("a signed-in host must take the worker: %v", err)
	}
}
