package workerhost

import (
	"context"
	"reflect"
	"strings"
	"testing"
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
		"https://octo@github.com/acme/app.git":                      true,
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
