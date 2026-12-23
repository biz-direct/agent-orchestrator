package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// A remote worker is a session a controller placed on this daemon as its
// worker host (#78, #89). Its PR decides when it is destroyed: merged, or all
// closed without merging, once its agent is quiet. An open PR or no PR keeps
// it alive however long it idles.

// spawnWorker starts a worker with terminate-on-PR-merge on, as a controller
// sends it, and marks it delegated when remote.
func spawnWorker(t *testing.T, st *stack, branch string, remote bool) domain.SessionID {
	t.Helper()
	ctx := context.Background()
	terminate := true
	sess, _, _, err := st.sm.Spawn(ctx, ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, Branch: branch, Prompt: "do it", TerminateOnPRMerge: &terminate})
	if err != nil {
		t.Fatal(err)
	}
	if remote {
		if err := st.store.MarkSessionDelegated(ctx, sess.ID, 0, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	return sess.ID
}

func setActivity(t *testing.T, st *stack, id domain.SessionID, state domain.ActivityState) {
	t.Helper()
	ctx := context.Background()
	rec, ok, err := st.store.GetSession(ctx, id)
	if err != nil || !ok {
		t.Fatalf("get %s: ok=%v err=%v", id, ok, err)
	}
	rec.Activity = domain.Activity{State: state, LastActivityAt: time.Now().UTC()}
	if err := st.store.UpdateSession(ctx, rec); err != nil {
		t.Fatal(err)
	}
}

func observePR(t *testing.T, st *stack, id domain.SessionID, o ports.PRObservation) {
	t.Helper()
	o.Fetched = true
	if err := st.prm.ApplyObservation(context.Background(), id, o); err != nil {
		t.Fatal(err)
	}
}

func terminated(t *testing.T, st *stack, id domain.SessionID) bool {
	t.Helper()
	rec, ok, err := st.store.GetSession(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("get %s: ok=%v err=%v", id, ok, err)
	}
	return rec.IsTerminated
}

func TestRemoteWorkerTerminatedWhenPRMerged(t *testing.T) {
	st := newStack(t)
	id := spawnWorker(t, st, "b", true)
	observePR(t, st, id, ports.PRObservation{URL: "pr1", Number: 1, Merged: true})
	if !terminated(t, st, id) {
		t.Fatal("remote worker with its PR merged was not terminated")
	}
	if st.rt.destroyed != 1 || st.ws.destroyed != 1 {
		t.Fatalf("teardown runtime=%d workspace=%d, want 1/1", st.rt.destroyed, st.ws.destroyed)
	}
}

func TestRemoteWorkerTerminatedWhenAllPRsClosedWithoutMergeOnceQuiet(t *testing.T) {
	st := newStack(t)
	id := spawnWorker(t, st, "b", true)
	observePR(t, st, id, ports.PRObservation{URL: "pr1", Number: 1})
	observePR(t, st, id, ports.PRObservation{URL: "pr2", Number: 2})

	// One closed, one still open: the PR work is not over.
	observePR(t, st, id, ports.PRObservation{URL: "pr1", Number: 1, Closed: true})
	if terminated(t, st, id) {
		t.Fatal("remote worker terminated while one of its PRs is still open")
	}

	// Both closed while the agent is still working: wait for it to be quiet.
	setActivity(t, st, id, domain.ActivityActive)
	observePR(t, st, id, ports.PRObservation{URL: "pr2", Number: 2, Closed: true})
	if terminated(t, st, id) {
		t.Fatal("remote worker terminated while its agent was still working")
	}

	// The observer polls the closed PR again once the agent is idle.
	setActivity(t, st, id, domain.ActivityIdle)
	observePR(t, st, id, ports.PRObservation{URL: "pr2", Number: 2, Closed: true})
	if !terminated(t, st, id) {
		t.Fatal("quiet remote worker with all PRs closed without merge was not terminated")
	}
	if st.rt.destroyed != 1 || st.ws.destroyed != 1 {
		t.Fatalf("teardown runtime=%d workspace=%d, want 1/1", st.rt.destroyed, st.ws.destroyed)
	}
}

func TestRemoteWorkerWithOpenPRIsNotTerminatedHoweverLongItIdles(t *testing.T) {
	st := newStack(t)
	id := spawnWorker(t, st, "b", true)
	observePR(t, st, id, ports.PRObservation{URL: "pr1", Number: 1})
	ctx := context.Background()
	rec, _, _ := st.store.GetSession(ctx, id)
	rec.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now().Add(-30 * 24 * time.Hour)}
	if err := st.store.UpdateSession(ctx, rec); err != nil {
		t.Fatal(err)
	}
	observePR(t, st, id, ports.PRObservation{URL: "pr1", Number: 1})
	if terminated(t, st, id) {
		t.Fatal("remote worker with an open PR was terminated")
	}
	if st.rt.destroyed != 0 || st.ws.destroyed != 0 {
		t.Fatalf("teardown runtime=%d workspace=%d, want 0/0", st.rt.destroyed, st.ws.destroyed)
	}
}

func TestRemoteWorkerWithNoPRIsNeverTerminated(t *testing.T) {
	st := newStack(t)
	id := spawnWorker(t, st, "b", true)
	setActivity(t, st, id, domain.ActivityActive)
	setActivity(t, st, id, domain.ActivityIdle)
	// A closed PR that belongs to another worker says nothing about this one.
	other := spawnWorker(t, st, "c", true)
	observePR(t, st, other, ports.PRObservation{URL: "pr9", Number: 9})
	observePR(t, st, other, ports.PRObservation{URL: "pr9", Number: 9, Closed: true})
	if terminated(t, st, id) {
		t.Fatal("remote worker with no PR was terminated")
	}
	if !terminated(t, st, other) {
		t.Fatal("control: the other worker's closed PR did not end it")
	}
}

func TestRemoteWorkerKeepsLivingWhenPolicyIsOff(t *testing.T) {
	st := newStack(t)
	id := spawnWorker(t, st, "b", true)
	if ok, err := st.store.SetSessionTerminateOnPRMerge(context.Background(), id, false, time.Now().UTC()); err != nil || !ok {
		t.Fatalf("turn terminate-on-merge off: ok=%v err=%v", ok, err)
	}
	observePR(t, st, id, ports.PRObservation{URL: "pr1", Number: 1, Closed: true})
	if terminated(t, st, id) {
		t.Fatal("remote worker with terminate-on-PR-merge off was terminated")
	}
}

// Local workers keep the merged-only bar: closing a PR on this computer
// never ends its worker.
func TestLocalWorkerNotTerminatedWhenPRClosedWithoutMerge(t *testing.T) {
	st := newStack(t)
	id := spawnWorker(t, st, "b", false)
	observePR(t, st, id, ports.PRObservation{URL: "pr1", Number: 1, Closed: true})
	if terminated(t, st, id) {
		t.Fatal("local worker was terminated when its PR closed without merge")
	}
	observePR(t, st, id, ports.PRObservation{URL: "pr2", Number: 2, Merged: true})
	if !terminated(t, st, id) {
		t.Fatal("local worker with one PR merged and none open was not terminated")
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A destroyed remote worker is deleted with its local branch once the
// retention period a controller asks for has passed since its destruction,
// whether its PR ended it or it was killed by hand. A pruned branch can be
// deleted at its merged PR head. Extra local commits keep the branch.
func TestExpireDelegatedDeletesRemoteWorkersPastRetentionWithTheirBranch(t *testing.T) {
	st := newStack(t)
	ctx := context.Background()
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	gitIn(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init")
	origin := t.TempDir()
	gitIn(t, origin, "init", "-q", "--bare")
	gitIn(t, repo, "remote", "add", "origin", origin)
	gitIn(t, repo, "push", "-q", "origin", "main")
	project, _, err := st.store.GetProject(ctx, "mer")
	if err != nil {
		t.Fatal(err)
	}
	project.Path = repo
	if err := st.store.UpsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	merged := spawnWorker(t, st, "merged", true)
	ahead := spawnWorker(t, st, "ahead", true)
	stacked := spawnWorker(t, st, "stacked", true)
	killed := spawnWorker(t, st, "killed", true)
	unpushed := spawnWorker(t, st, "unpushed", true)
	unchecked := spawnWorker(t, st, "unchecked", true)
	local := spawnWorker(t, st, "local", false)
	for _, branch := range []string{"killed", "unpushed", "local"} {
		gitIn(t, repo, "branch", branch)
	}
	gitIn(t, repo, "switch", "-qc", "merged")
	if err := os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "feature.txt")
	gitIn(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "feature")
	mergedHead := gitIn(t, repo, "rev-parse", "HEAD")
	gitIn(t, repo, "branch", "ahead")
	gitIn(t, repo, "push", "-q", "origin", "merged", "ahead")
	gitIn(t, repo, "switch", "-q", "main")
	gitIn(t, repo, "merge", "--squash", "merged")
	gitIn(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "squash merge")
	mergeCommit := gitIn(t, repo, "rev-parse", "HEAD")
	gitIn(t, repo, "push", "-q", "origin", "main")
	gitIn(t, repo, "push", "-q", "origin", "--delete", "merged", "ahead")
	if got := gitIn(t, repo, "rev-list", "--count", "refs/heads/merged", "--not", "--remotes"); got != "1" {
		t.Fatalf("squash-merged commit must be absent from remote-tracking history, got %s", got)
	}
	gitIn(t, repo, "switch", "-qc", "stacked")
	if err := os.WriteFile(filepath.Join(repo, "stacked.txt"), []byte("stacked change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "stacked.txt")
	gitIn(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "stacked change")
	stackedHead := gitIn(t, repo, "rev-parse", "HEAD")
	gitIn(t, repo, "switch", "-qc", "stack-base", "main")
	gitIn(t, repo, "merge", "--squash", "stacked")
	gitIn(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "squash into stack base")
	stackedMerge := gitIn(t, repo, "rev-parse", "HEAD")
	gitIn(t, repo, "push", "-q", "origin", "stacked", "stack-base")
	gitIn(t, repo, "push", "-q", "origin", "--delete", "stacked")
	gitIn(t, origin, "update-ref", "-d", "refs/heads/stack-base", stackedMerge)
	if got := gitIn(t, repo, "rev-parse", "refs/remotes/origin/stack-base"); got != stackedMerge {
		t.Fatalf("expected a stale remote-tracking ref to the stacked merge, got %s", got)
	}
	gitIn(t, repo, "switch", "-q", "ahead")
	gitIn(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "work after merge")
	gitIn(t, repo, "switch", "-q", "unpushed")
	gitIn(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "work on no remote")
	gitIn(t, repo, "switch", "-q", "main")
	for _, pr := range []domain.PullRequest{
		{URL: "pr1", Number: 1, SessionID: merged, Merged: true, SourceBranch: "merged", HeadSHA: mergedHead, TargetBranch: "main", MergeCommitSHA: mergeCommit},
		{URL: "pr2", Number: 2, SessionID: ahead, Merged: true, SourceBranch: "ahead", HeadSHA: mergedHead, TargetBranch: "main", MergeCommitSHA: mergeCommit},
		{URL: "pr3", Number: 3, SessionID: stacked, Merged: true, SourceBranch: "stacked", HeadSHA: stackedHead, TargetBranch: "stack-base", MergeCommitSHA: stackedMerge},
	} {
		if err := st.store.WriteSCMObservation(ctx, pr, nil, nil, nil, nil, ports.ReviewWritePreserve); err != nil {
			t.Fatal(err)
		}
		if err := st.lcm.ApplyPRObservation(ctx, pr.SessionID, ports.PRObservation{Fetched: true, URL: pr.URL, Number: pr.Number, Merged: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []domain.SessionID{killed, unpushed, local} {
		if _, err := st.sm.Kill(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if !terminated(t, st, merged) {
		t.Fatal("the merged worker was not destroyed")
	}

	if expired, err := st.sm.ExpireDelegated(ctx, time.Hour); err != nil || len(expired) != 0 {
		t.Fatalf("within retention nothing expires: %+v, %v", expired, err)
	}
	time.Sleep(10 * time.Millisecond)
	expired, err := st.sm.ExpireDelegated(ctx, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	deleted, reasons := map[domain.SessionID]bool{}, map[domain.SessionID]string{}
	for _, e := range expired {
		deleted[e.ID], reasons[e.ID] = e.Deleted, e.Reason
	}
	if len(expired) != 5 || !deleted[merged] || !deleted[ahead] || !deleted[stacked] || !deleted[killed] || !deleted[unpushed] {
		t.Fatalf("every destroyed remote worker expires: %+v", expired)
	}
	if reasons[merged] != "" || reasons[killed] != "" || !strings.Contains(reasons[ahead], "branch ahead kept") ||
		!strings.Contains(reasons[stacked], "branch stacked kept") || !strings.Contains(reasons[unpushed], "commits that are on no remote") {
		t.Fatalf("branches without verified remote copies are kept, and say why: %+v", expired)
	}
	// A ref to a missing object: it resolves, but its commits cannot be listed.
	brokenRef := filepath.Join(repo, ".git", "refs", "heads", "unchecked")
	if err := os.WriteFile(brokenRef, []byte("0123456789abcdef0123456789abcdef01234567\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.sm.Kill(ctx, unchecked); err != nil {
		t.Fatal(err)
	}
	expired, err = st.sm.ExpireDelegated(ctx, time.Nanosecond)
	if err != nil || len(expired) != 1 || expired[0].ID != unchecked || !expired[0].Deleted || !strings.Contains(expired[0].Reason, "could not check") {
		t.Fatalf("the unchecked worker expires and reports why its branch was kept: %+v, %v", expired, err)
	}
	if _, err := os.Stat(brokenRef); err != nil {
		t.Fatalf("a branch whose check fails is kept: %v", err)
	}
	for _, id := range []domain.SessionID{merged, ahead, stacked, killed, unpushed, unchecked} {
		if _, ok, _ := st.store.GetSession(ctx, id); ok {
			t.Fatalf("%s is still on the host", id)
		}
	}
	if _, ok, _ := st.store.GetSession(ctx, local); !ok {
		t.Fatal("a local worker is never expired")
	}
	if got := gitIn(t, repo, "branch", "--format=%(refname:short)"); got != "ahead\nlocal\nmain\nstack-base\nstacked\nunchecked\nunpushed" {
		t.Fatalf("branches left = %q, want ahead, local, main, stack-base, stacked, unchecked and unpushed", got)
	}
}
