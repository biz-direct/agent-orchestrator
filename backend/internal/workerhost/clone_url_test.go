package workerhost

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestCloneURLsPreferHTTPSForAnSSHOriginOnAKnownForge(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		origin string
		want   []string
	}{
		{"git@github.com:acme/app.git", []string{"https://github.com/acme/app.git", "git@github.com:acme/app.git"}},
		{"git@github.com:acme/app", []string{"https://github.com/acme/app.git", "git@github.com:acme/app"}},
		{"git@GitHub.com:acme/app.git/", []string{"https://github.com/acme/app.git", "git@GitHub.com:acme/app.git/"}},
		{"ssh://git@github.com/acme/app.git", []string{"https://github.com/acme/app.git", "ssh://git@github.com/acme/app.git"}},
		{"ssh://git@github.com:22/acme/app.git", []string{"https://github.com/acme/app.git", "ssh://git@github.com:22/acme/app.git"}},
		{"git@gitlab.com:group/sub/app.git", []string{"https://gitlab.com/group/sub/app.git", "git@gitlab.com:group/sub/app.git"}},
		{"git@bitbucket.org:team/app.git", []string{"https://bitbucket.org/team/app.git", "git@bitbucket.org:team/app.git"}},
		{"  https://github.com/acme/app.git\n", []string{"https://github.com/acme/app.git"}},
		// Not a known forge, another SSH user or port, or no owner: cloned as it is.
		{"git@git.example.com:acme/app.git", []string{"git@git.example.com:acme/app.git"}},
		{"deploy@github.com:acme/app.git", []string{"deploy@github.com:acme/app.git"}},
		{"ssh://git@github.com:2222/acme/app.git", []string{"ssh://git@github.com:2222/acme/app.git"}},
		{"ssh://github.com/acme/app.git", []string{"ssh://github.com/acme/app.git"}},
		{"git@github.com:app.git", []string{"git@github.com:app.git"}},
		{"git@github.com:acme/../app.git", []string{"git@github.com:acme/../app.git"}},
		{"/srv/git/app.git", []string{"/srv/git/app.git"}},
		// A plain user name is dropped: the host's credential helper logs in.
		{"https://octo@bitbucket.org/team/app.git", []string{"https://bitbucket.org/team/app.git"}},
		{"https://org@dev.azure.com/org/proj/_git/app", []string{"https://dev.azure.com/org/proj/_git/app"}},
	} {
		if got := cloneURLs(tt.origin); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("cloneURLs(%q) = %q, want %q", tt.origin, got, tt.want)
		}
	}
}

func TestOriginHasCredentials(t *testing.T) {
	t.Parallel()
	for origin, want := range map[string]bool{
		"https://x-access-token:ghp_secret@github.com/acme/app.git": true,
		"https://ghp_abcdefghijklmnop@github.com/acme/app.git":      true,
		"https://glpat-abcdefghijklmnop@gitlab.com/acme/app.git":    true,
		"https://oauth2:secret@gitlab.com/acme/app.git":             true,
		"https://octo@bitbucket.org/team/app.git":                   false,
		"https://org@dev.azure.com/org/proj/_git/app":               false,
		"https://github.com/acme/app.git":                           false,
		"git@github.com:acme/app.git":                               false,
		"ssh://git@github.com/acme/app.git":                         false,
	} {
		if got := originHasCredentials(origin); got != want {
			t.Errorf("originHasCredentials(%q) = %v, want %v", origin, got, want)
		}
	}
}

// pairedWithOrigin pairs fake host "vm" with project "app" whose checkout's
// origin is origin, while the URL stored at registration is stale.
func pairedWithOrigin(t *testing.T, origin string) (*Service, *fakeHost, string) {
	t.Helper()
	svc, host, clone, _ := pairedWithClone(t)
	svc.projects = fakeProjects{repo: "https://github.com/acme/registered.git", path: clone, defaultBranch: "main"}
	gitIn(t, clone, "remote", "set-url", "origin", origin)
	return svc, host, clone
}

func TestSpawnClonesTheCurrentOriginNotTheURLStoredAtRegistration(t *testing.T) {
	ctx := context.Background()
	svc, host, _ := pairedWithOrigin(t, "https://github.com/acme/app.git")
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"https://github.com/acme/app.git"}; !reflect.DeepEqual(host.cloneAttempts, want) {
		t.Fatalf("clone attempts = %q, want %q", host.cloneAttempts, want)
	}
}

func TestSpawnClonesAGitHubSSHOriginOverHTTPSFirst(t *testing.T) {
	ctx := context.Background()
	svc, host, _ := pairedWithOrigin(t, "git@github.com:acme/app.git")
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"https://github.com/acme/app.git"}; !reflect.DeepEqual(host.cloneAttempts, want) {
		t.Fatalf("clone attempts = %q, want %q", host.cloneAttempts, want)
	}
	if host.projects[0]["repo"] != "https://github.com/acme/app.git" {
		t.Fatalf("host project: %+v", host.projects[0])
	}
}

func TestSpawnFallsBackToTheSSHOriginWhenHTTPSIsRefused(t *testing.T) {
	ctx := context.Background()
	svc, host, _ := pairedWithOrigin(t, "git@github.com:acme/app.git")
	host.set(func(f *fakeHost) {
		f.cloneRefusals = map[string]string{"https://github.com/acme/app.git": "Could not clone this repository: could not read Username for 'https://github.com': terminal prompts disabled."}
	})
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"https://github.com/acme/app.git", "git@github.com:acme/app.git"}; !reflect.DeepEqual(host.cloneAttempts, want) {
		t.Fatalf("clone attempts = %q, want %q", host.cloneAttempts, want)
	}
}

func TestSpawnNamesGitsReasonWhenEveryCloneIsRefusedAndStaysRetryable(t *testing.T) {
	ctx := context.Background()
	svc, host, _ := pairedWithOrigin(t, "git@github.com:acme/app.git")
	host.set(func(f *fakeHost) {
		f.cloneRefusals = map[string]string{
			"https://github.com/acme/app.git": "Could not clone this repository: could not read Username for 'https://github.com': terminal prompts disabled.",
			// An older host gives no reason.
			"git@github.com:acme/app.git": "Could not clone this repository. Check the URL, your Git credentials, and your network connection.",
		}
	})
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	msg := apiMessage(err)
	if apiCode(err) != "WORKER_HOST_PROJECT_FAILED" {
		t.Fatalf("got %v", err)
	}
	for _, want := range []string{
		"https://github.com/acme/app.git: Could not clone this repository: could not read Username",
		"git@github.com:acme/app.git: Could not clone",
		"gh auth setup-git",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q lacks %q", msg, want)
		}
	}
	links, err := svc.registry.ListWorkerHostProjects(ctx)
	if err != nil || len(links) != 0 {
		t.Fatalf("a failed clone must link no project: %+v, %v", links, err)
	}
	assertNothingStarted(t, svc, host)

	// Once the host has credentials, the same spawn works.
	host.set(func(f *fakeHost) { f.cloneRefusals = nil })
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("a retry must clone: %v", err)
	}
}

func TestSpawnHintsAtAMissingSSHKeyForAnOriginItCannotRewrite(t *testing.T) {
	ctx := context.Background()
	svc, host, _ := pairedWithOrigin(t, "git@git.example.com:acme/app.git")
	host.set(func(f *fakeHost) {
		f.cloneRefusals = map[string]string{"git@git.example.com:acme/app.git": "Could not clone this repository. Check the URL, your Git credentials, and your network connection."}
	})
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if msg := apiMessage(err); !strings.Contains(msg, "Server vm usually has no SSH key for this origin") {
		t.Fatalf("got %v", err)
	}
	if len(host.cloneAttempts) != 1 {
		t.Fatalf("clone attempts = %q", host.cloneAttempts)
	}
}

func TestSpawnRefusesAnOriginWithCredentialsBeforeCloningAnything(t *testing.T) {
	ctx := context.Background()
	svc, host, _ := pairedWithOrigin(t, "https://x-access-token:ghp_secret@github.com/acme/app.git")
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if apiCode(err) != "WORKER_HOST_ORIGIN_HAS_CREDENTIALS" || strings.Contains(apiMessage(err), "ghp_secret") {
		t.Fatalf("got %v", err)
	}
	if len(host.cloneAttempts) != 0 {
		t.Fatalf("clone attempts = %q", host.cloneAttempts)
	}
	assertNothingStarted(t, svc, host)
}

func TestSpawnClonesABitbucketOriginWithAUserNameWithoutIt(t *testing.T) {
	ctx := context.Background()
	svc, host, _ := pairedWithOrigin(t, "https://octo@bitbucket.org/team/app.git")
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("a user name is not a credential: %v", err)
	}
	if want := []string{"https://bitbucket.org/team/app.git"}; !reflect.DeepEqual(host.cloneAttempts, want) {
		t.Fatalf("clone attempts = %q, want %q", host.cloneAttempts, want)
	}
}

// linkedThenMoved spawns once so the host project vm-app is linked from
// acme/app, then moves the checkout's origin to moved.
func linkedThenMoved(t *testing.T, moved string, repoIDs map[string]int64) (*Service, *fakeHost) {
	t.Helper()
	ctx := context.Background()
	svc, host, clone := pairedWithOrigin(t, "https://github.com/acme/app.git")
	if _, err := svc.UpdateSettings(ctx, "vm", SettingsChange{WorkerLimit: roomy()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	host.set(func(f *fakeHost) { f.projects[0]["canonicalRepoId"] = "42" })
	svc.projects = fakeProjects{repo: "https://github.com/acme/registered.git", path: clone, defaultBranch: "main", repoIDs: repoIDs}
	gitIn(t, clone, "remote", "set-url", "origin", moved)
	return svc, host
}

func TestSpawnKeepsTheHostProjectWhenOriginMovedToTheSameGitHubRepository(t *testing.T) {
	ctx := context.Background()
	// A rename keeps GitHub's repository id.
	svc, host := linkedThenMoved(t, "git@github.com:acme/renamed.git", map[string]int64{"git@github.com:acme/renamed.git": 42})
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("a renamed repository must keep its host project: %v", err)
	}
	if len(host.cloneAttempts) != 1 || len(host.spawned) != 2 {
		t.Fatalf("no second clone, two workers: %q, %d", host.cloneAttempts, len(host.spawned))
	}
}

func TestSpawnRefusesAnOriginMovedToAnotherRepositoryNamingBothAndHowToRecover(t *testing.T) {
	ctx := context.Background()
	// A fork has an id of its own; an unresolvable origin has none.
	for _, ids := range []map[string]int64{{"https://github.com/fork/app.git": 7}, nil} {
		svc, host := linkedThenMoved(t, "https://github.com/fork/app.git", ids)
		_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
		if apiCode(err) != "WORKER_HOST_PROJECT_MISMATCH" {
			t.Fatalf("got %v", err)
		}
		msg := apiMessage(err)
		for _, want := range []string{
			"cloned from https://github.com/acme/app.git", "origin is now https://github.com/fork/app.git",
			"git remote set-url origin https://github.com/acme/app.git", "ao worker-host project reset vm --project app",
		} {
			if !strings.Contains(msg, want) {
				t.Fatalf("message %q lacks %q", msg, want)
			}
		}
		if len(host.spawned) != 1 {
			t.Fatalf("a refused spawn starts nothing: %d", len(host.spawned))
		}

		if view, err := svc.Get(ctx, "vm"); err != nil || !reflect.DeepEqual(view.Projects, []string{"app"}) {
			t.Fatalf("the host lists the project it has a copy of: %+v, %v", view.Projects, err)
		}
		// The recovery from this computer: refused while the first worker
		// runs, then the server's copy goes and the next spawn clones the new origin.
		if _, err := svc.ResetProject(ctx, "vm", "app"); apiCode(err) != "WORKER_HOST_PROJECT_HAS_LIVE_WORKERS" || !strings.Contains(apiMessage(err), "vm-app-1") {
			t.Fatalf("a reset under a live worker must be refused naming it: %v", err)
		}
		if len(host.resets) != 0 {
			t.Fatalf("a refused reset must not reach the server: %q", host.resets)
		}
		host.set(func(f *fakeHost) {
			for _, session := range f.sessions {
				if session["projectId"] == "vm-app" {
					session["isTerminated"], session["status"] = true, "terminated"
				}
			}
		})
		// The ended worker's branch is on no remote: the server refuses and nothing changes.
		host.set(func(f *fakeHost) {
			f.unpushed = []map[string]any{{"branch": "feat/x", "reason": "1 commits on no remote", "sessions": []string{"vm-app-1"}}}
		})
		if _, err := svc.ResetProject(ctx, "vm", "app"); apiCode(err) != "WORKER_HOST_PROJECT_HAS_UNPUSHED_BRANCHES" || !strings.Contains(apiMessage(err), "feat/x (vm-app-1)") {
			t.Fatalf("an unpushed branch must refuse the reset naming it: %v", err)
		}
		if len(host.projects) != 1 {
			t.Fatalf("a refused reset keeps the server's copy: %v", host.projects)
		}
		host.set(func(f *fakeHost) { f.unpushed = nil })
		// A worker in the old un-prefixed host project of a legacy link is not in the reset copy.
		legacy := domain.RemoteWorker{Host: "vm", SessionID: "app-7", RemoteProjectID: "app", LocalProjectID: "app", CreatedAt: time.Now()}
		if err := svc.registry.AddRemoteWorker(ctx, legacy); err != nil {
			t.Fatal(err)
		}
		host.set(func(f *fakeHost) {
			f.sessions = append(f.sessions, map[string]any{"id": "app-7", "projectId": "app", "kind": "worker", "status": "terminated", "isTerminated": true})
		})
		reset, err := svc.ResetProject(ctx, "vm", "app")
		if err != nil || !reset.Unregistered || reset.HostProjectID != "vm-app" || len(host.projects) != 0 || !reflect.DeepEqual(reset.EndedWorkers, []string{"vm-app-1"}) {
			t.Fatalf("reset = %+v, %v; host projects %v", reset, err, host.projects)
		}
		// Its ended worker went with the clone: gone, saying why, even though the server still lists it.
		if _, _, err := svc.RestoreRemoteSession(ctx, "vm-app-1", RestoreInput{}); apiCode(err) != "WORKER_HOST_SESSION_GONE" || !strings.Contains(apiMessage(err), "copy of project vm-app, with its branches, was reset") {
			t.Fatalf("a worker of the reset copy must not restore: %v", err)
		}
		if _, err := svc.GetRemoteSession(ctx, "vm-app-1"); !strings.Contains(apiMessage(err), "was reset") {
			t.Fatalf("reading it says why it is gone: %v", err)
		}
		if _, _, err := svc.RestoreRemoteSession(ctx, "vm-app-1", RestoreInput{}); apiCode(err) != "WORKER_HOST_SESSION_GONE" {
			t.Fatalf("a read must not bring it back: %v", err)
		}
		if kept, found, err := svc.registry.(MirrorStore).GetMirroredRemoteWorker(ctx, "app-7"); err != nil || !found || kept.Mirror.Gone || kept.Mirror.GoneReason != "" {
			t.Fatalf("the legacy worker must stay restorable: %+v, %v, %v", kept.Mirror, found, err)
		}
		if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
			t.Fatalf("after removing the server's copy the spawn must clone: %v", err)
		}
		if got := host.cloneAttempts[len(host.cloneAttempts)-1]; got != "https://github.com/fork/app.git" {
			t.Fatalf("re-cloned %q", got)
		}
	}
}

func TestResetProjectNeedsAnUpdatedServerAndReportsItsRefusal(t *testing.T) {
	ctx := context.Background()
	svc, host := linkedThenMoved(t, "https://github.com/fork/app.git", nil)

	host.set(func(f *fakeHost) { f.protocol = intPtr(ProtocolVersion - 1) })
	_, err := svc.ResetProject(ctx, "vm", "app")
	if apiCode(err) != "WORKER_HOST_NEEDS_UPDATE" || !strings.Contains(apiMessage(err), "ao worker-host update vm") || len(host.resets) != 0 {
		t.Fatalf("an older server must be told to update, untouched: %v, %q", err, host.resets)
	}

	// A session of the project this computer does not track, still live on the server.
	host.set(func(f *fakeHost) {
		f.protocol = nil
		for _, session := range f.sessions {
			if session["projectId"] == "vm-app" {
				session["isTerminated"], session["status"] = true, "terminated"
			}
		}
		f.sessions = append(f.sessions, map[string]any{"id": "vm-app-9", "projectId": "vm-app", "kind": "worker", "status": "working", "isTerminated": false})
	})
	_, err = svc.ResetProject(ctx, "vm", "app")
	if apiCode(err) != "WORKER_HOST_PROJECT_HAS_LIVE_WORKERS" || !strings.Contains(apiMessage(err), "vm-app-9") || len(host.projects) != 1 {
		t.Fatalf("the server's own refusal must name its session and keep the project: %v", err)
	}
	if _, err := svc.ResetProject(ctx, "vm", " "); apiCode(err) != "WORKER_HOST_PROJECT_REQUIRED" {
		t.Fatalf("a reset names its project: %v", err)
	}
}
