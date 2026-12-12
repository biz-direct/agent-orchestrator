//go:build !windows

package project_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
)

func cloneTestGit(t *testing.T, cloneScript string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	count := filepath.Join(dir, "attempts")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	script := "#!/bin/sh\nif [ \"$1\" = clone ]; then\n" +
		"n=0; if [ -f " + quote(count) + " ]; then n=$(cat " + quote(count) + "); fi\n" +
		"n=$((n+1)); echo \"$n\" > " + quote(count) + "\n" + cloneScript + "\nfi\nexec " + quote(realGit) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return count
}

func TestCloneRetriesTemporaryFailureWithoutChangingDestination(t *testing.T) {
	m := newManager(t)
	source := gitRepo(t)
	count := cloneTestGit(t, "if [ \"$n\" -lt 3 ]; then echo 'fatal: connection reset' >&2; exit 128; fi")
	parent := t.TempDir()
	result, err := m.PrepareClone(t.Context(), projectsvc.CloneInput{RemoteURL: (&url.URL{Scheme: "file", Path: source}).String(), DestinationParent: parent})
	if err != nil {
		t.Fatal(err)
	}
	if result.Path != filepath.Join(parent, filepath.Base(source)) {
		t.Fatalf("unexpected destination: %s", result.Path)
	}
	if data, _ := os.ReadFile(count); strings.TrimSpace(string(data)) != "3" {
		t.Fatalf("attempts = %s, want 3", data)
	}
	if temporary, _ := filepath.Glob(filepath.Join(parent, ".ao-clone-*")); len(temporary) != 0 {
		t.Fatalf("left temporary checkouts: %v", temporary)
	}
}

// The stream reports git's steps, and a retry, as phases only: none of git's
// text (which can hold a credentialed URL) reaches the caller.
func TestCloneWithProgressReportsGitPhasesAndRetries(t *testing.T) {
	m := newManager(t)
	source := gitRepo(t)
	count := cloneTestGit(t, `case " $* " in *" --progress "*) ;; *) echo 'fatal: missing --progress' >&2; exit 2;; esac
printf 'remote: Counting objects: 100%% (3/3), done.\nReceiving objects:  50%% (1/2)\r' >&2
if [ "$n" -lt 2 ]; then echo 'fatal: connection reset' >&2; exit 128; fi
printf 'Receiving objects: 100%% (2/2), done.\nwarning: redirecting to https://user:secret@example.test/\nResolving deltas: 100%% (1/1), done.\n' >&2
exec 2>/dev/null`)
	var got []projectsvc.CloneProgress
	_, err := m.PrepareCloneWithProgress(t.Context(), projectsvc.CloneInput{RemoteURL: (&url.URL{Scheme: "file", Path: source}).String(), DestinationParent: t.TempDir()}, func(progress projectsvc.CloneProgress) {
		got = append(got, progress)
	})
	if err != nil {
		t.Fatal(err)
	}
	percent := func(value int) *int { return &value }
	want := []projectsvc.CloneProgress{
		{Phase: projectsvc.ClonePhaseCountingObjects, Attempt: 1, Percent: percent(100)},
		{Phase: projectsvc.ClonePhaseReceivingObjects, Attempt: 1, Percent: percent(50)},
		{Phase: projectsvc.ClonePhaseRetrying, Attempt: 2},
		{Phase: projectsvc.ClonePhaseCountingObjects, Attempt: 2, Percent: percent(100)},
		{Phase: projectsvc.ClonePhaseReceivingObjects, Attempt: 2, Percent: percent(50)},
		{Phase: projectsvc.ClonePhaseReceivingObjects, Attempt: 2, Percent: percent(100)},
		{Phase: projectsvc.ClonePhaseResolvingDeltas, Attempt: 2, Percent: percent(100)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("progress = %+v, want %+v", got, want)
	}
	if data, _ := os.ReadFile(count); strings.TrimSpace(string(data)) != "2" {
		t.Fatalf("attempts = %s, want 2", data)
	}
}

func TestCloneDoesNotRetryAuthenticationFailure(t *testing.T) {
	m := newManager(t)
	source := gitRepo(t)
	count := cloneTestGit(t, "echo 'fatal: Authentication failed for https://user:secret@example.test' >&2; exit 128")
	_, err := m.PrepareClone(t.Context(), projectsvc.CloneInput{RemoteURL: (&url.URL{Scheme: "file", Path: source}).String(), DestinationParent: t.TempDir()})
	wantCode(t, err, "GIT_CLONE_FAILED")
	if strings.Contains(err.Error(), "secret") {
		t.Fatal("Git output leaked into error")
	}
	if !strings.Contains(err.Error(), "Authentication failed for https://***@example.test") {
		t.Fatalf("the error must name git's sanitized reason: %v", err)
	}
	if data, _ := os.ReadFile(count); strings.TrimSpace(string(data)) != "1" {
		t.Fatalf("attempts = %s, want 1", data)
	}
}

func TestCloneStopsAfterThreeNetworkFailures(t *testing.T) {
	m := newManager(t)
	source := gitRepo(t)
	count := cloneTestGit(t, "echo 'fatal: The requested URL returned error: 503' >&2; exit 128")
	parent := t.TempDir()
	_, err := m.PrepareClone(t.Context(), projectsvc.CloneInput{RemoteURL: (&url.URL{Scheme: "file", Path: source}).String(), DestinationParent: parent})
	wantCode(t, err, "GIT_CLONE_NETWORK_FAILED")
	if data, _ := os.ReadFile(count); strings.TrimSpace(string(data)) != "3" {
		t.Fatalf("attempts = %s, want 3", data)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Fatalf("failed clone left files: %v", entries)
	}
}

func TestCloneCancellationStopsRetryAndRemovesStaging(t *testing.T) {
	m := newManager(t)
	source := gitRepo(t)
	count := cloneTestGit(t, "echo 'fatal: connection reset' >&2; exit 128")
	parent := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := m.PrepareClone(ctx, projectsvc.CloneInput{RemoteURL: (&url.URL{Scheme: "file", Path: source}).String(), DestinationParent: parent})
		done <- err
	}()
	deadline := time.After(5 * time.Second)
	for {
		if _, err := os.Stat(count); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("clone did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		wantCode(t, err, "GIT_CLONE_CANCELLED")
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not stop cloning")
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Fatalf("cancel left files: %v", entries)
	}
}

func TestFailedCloneRemovesTheFolderItCreatedAndStaysRetryable(t *testing.T) {
	m := newManager(t)
	source := gitRepo(t)
	count := cloneTestGit(t, "if [ \"$n\" -lt 2 ]; then echo 'git@github.com: Permission denied (publickey).' >&2; exit 128; fi")
	root := t.TempDir()
	parent := filepath.Join(root, "ao-projects", "vm-app")
	in := projectsvc.CloneInput{RemoteURL: (&url.URL{Scheme: "file", Path: source}).String(), DestinationParent: parent}
	_, err := m.Clone(t.Context(), in)
	wantCode(t, err, "GIT_CLONE_FAILED")
	if !strings.Contains(err.Error(), "Permission denied (publickey)") || !strings.Contains(err.Error(), "no SSH key") {
		t.Fatalf("the error must name git's reason and a hint: %v", err)
	}
	if _, statErr := os.Lstat(parent); !os.IsNotExist(statErr) {
		t.Fatalf("a failed clone must remove the folder it created: %v", statErr)
	}
	if _, err := m.Clone(t.Context(), in); err != nil {
		t.Fatalf("a retry must clone: %v", err)
	}
	if data, _ := os.ReadFile(count); strings.TrimSpace(string(data)) != "2" {
		t.Fatalf("attempts = %s, want 2", data)
	}
}

func TestFailedCloneKeepsADestinationFolderThatExisted(t *testing.T) {
	m := newManager(t)
	source := gitRepo(t)
	cloneTestGit(t, "echo 'fatal: repository not found' >&2; exit 128")
	parent := t.TempDir()
	_, err := m.Clone(t.Context(), projectsvc.CloneInput{RemoteURL: (&url.URL{Scheme: "file", Path: source}).String(), DestinationParent: parent})
	wantCode(t, err, "GIT_CLONE_FAILED")
	entries, statErr := os.ReadDir(parent)
	if statErr != nil || len(entries) != 0 {
		t.Fatalf("an existing destination must stay, empty: %v, %v", entries, statErr)
	}
}

// A controller's reset removes only the clone it made on this host: the
// project and its folder go, a project registered elsewhere is refused, and
// the id clones again into the same folder.
func TestRemoveCloneRemovesOnlyAHostClone(t *testing.T) {
	ctx := t.Context()
	m := newManager(t).(*projectsvc.Service)
	source := gitRepo(t)
	root := t.TempDir()
	folder := filepath.Join(root, "vm-app")
	id := "vm-app"
	clone := func() {
		t.Helper()
		if _, err := m.Clone(ctx, projectsvc.CloneInput{RemoteURL: (&url.URL{Scheme: "file", Path: source}).String(), DestinationParent: folder, ProjectID: &id}); err != nil {
			t.Fatal(err)
		}
	}
	clone()

	otherID, other := "vm-real", gitRepo(t)
	if _, err := m.Add(ctx, projectsvc.AddInput{Path: other, ProjectID: &otherID}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RemoveClone(ctx, "vm-real", filepath.Join(root, "vm-real")); apiErrorCode(err) != "HOST_PROJECT_NOT_MANAGED" {
		t.Fatalf("a project outside the folder must be refused: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("the refused project's repository must stay: %v", err)
	}
	if _, err := m.RemoveClone(ctx, "vm-app", filepath.Dir(other)); apiErrorCode(err) != "HOST_PROJECT_FOLDER_IN_USE" {
		t.Fatalf("a folder holding another project must be refused: %v", err)
	}

	result, err := m.RemoveClone(ctx, "vm-app", folder)
	if err != nil || !result.Unregistered || !result.RemovedFolder {
		t.Fatalf("RemoveClone = %+v, %v", result, err)
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatalf("the clone folder must be gone: %v", err)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("the origin must stay: %v", err)
	}
	if result, err := m.RemoveClone(ctx, "vm-app", folder); err != nil || result.Unregistered || result.RemovedFolder {
		t.Fatalf("a second reset has nothing to do: %+v, %v", result, err)
	}
	clone()
}

func apiErrorCode(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}
