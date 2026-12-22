package session

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A queued start's own attempts, and starts that failed, are no worker on
// its issue: a retry after a crash mid-provisioning goes ahead. Another live
// worker on the issue still stops it, also one whose request id merely
// begins with the queued start's.
func TestQueuedStartFactsCountsOnlyOtherLiveWorkersOnTheIssue(t *testing.T) {
	q := domain.QueuedStart{ID: "qs-1", ProjectID: "mer", IssueID: "42"}
	worker := func(id, request string, state domain.SessionProvisionState) domain.SessionRecord {
		return domain.SessionRecord{ID: domain.SessionID(id), ProjectID: "mer", Kind: domain.KindWorker, IssueID: "42", ClientRequestID: request, ProvisionState: state}
	}
	for _, tc := range []struct {
		name     string
		sessions []domain.SessionRecord
		want     domain.SessionID
	}{
		{name: "its first attempt, left failed by a restart", sessions: []domain.SessionRecord{worker("w-1", "queued:qs-1", domain.SessionProvisionFailed)}},
		{name: "its second attempt", sessions: []domain.SessionRecord{worker("w-2", "queued:qs-1:2", domain.SessionProvisionProvisioning)}},
		{name: "another worker whose start failed", sessions: []domain.SessionRecord{worker("w-3", "", domain.SessionProvisionFailed)}},
		{name: "an ended worker", sessions: []domain.SessionRecord{{ID: "w-4", ProjectID: "mer", Kind: domain.KindWorker, IssueID: "42", IsTerminated: true}}},
		{name: "another live worker", sessions: []domain.SessionRecord{worker("w-1", "queued:qs-1", domain.SessionProvisionFailed), worker("w-5", "", "")}, want: "w-5"},
		{name: "another queued start's worker", sessions: []domain.SessionRecord{worker("w-6", "queued:qs-10", domain.SessionProvisionReady)}, want: "w-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newFakeStore()
			st.projects["mer"] = domain.ProjectRecord{ID: "mer"}
			for _, rec := range tc.sessions {
				st.sessions[rec.ID] = rec
			}
			facts, err := (&Service{store: st}).QueuedStartFacts(context.Background(), q)
			if err != nil {
				t.Fatal(err)
			}
			if facts.IssueWorker != tc.want {
				t.Fatalf("IssueWorker = %q, want %q", facts.IssueWorker, tc.want)
			}
		})
	}
}

// An earlier attempt left as a failed start is ended when the next one
// starts, unless its worktree has work in it; a session that is not a failed
// start is never ended.
func TestEndDeadQueuedAttemptEndsOnlyAFailedStartWithoutWork(t *testing.T) {
	clean := func(t *testing.T) string {
		t.Helper()
		repo := newPushableRepo(t)
		worktree := filepath.Join(t.TempDir(), "wt")
		runGit(t, repo, "worktree", "add", "-b", "ao/w-1/root", worktree)
		return worktree
	}
	for _, tc := range []struct {
		name  string
		rec   func(t *testing.T) domain.SessionRecord
		kept  bool
		ended bool
	}{
		{name: "a failed start with no worktree", rec: func(*testing.T) domain.SessionRecord {
			return domain.SessionRecord{ProvisionState: domain.SessionProvisionFailed}
		}, ended: true},
		{name: "a failed start with a clean worktree", rec: func(t *testing.T) domain.SessionRecord {
			return domain.SessionRecord{ProvisionState: domain.SessionProvisionFailed, Metadata: domain.SessionMetadata{
				Branch: "ao/w-1/root", WorkspacePath: clean(t), DiffBaseRef: "refs/remotes/origin/main",
			}}
		}, ended: true},
		{name: "a failed start with uncommitted files", rec: func(t *testing.T) domain.SessionRecord {
			worktree := clean(t)
			writeWorkspaceFile(t, worktree, "notes.md", "draft\n")
			return domain.SessionRecord{ProvisionState: domain.SessionProvisionFailed, Metadata: domain.SessionMetadata{
				Branch: "ao/w-1/root", WorkspacePath: worktree, DiffBaseRef: "refs/remotes/origin/main",
			}}
		}, kept: true},
		{name: "a failed start with a commit", rec: func(t *testing.T) domain.SessionRecord {
			worktree := clean(t)
			commitFile(t, worktree, "a.go")
			return domain.SessionRecord{ProvisionState: domain.SessionProvisionFailed, Metadata: domain.SessionMetadata{
				Branch: "ao/w-1/root", WorkspacePath: worktree, DiffBaseRef: "refs/remotes/origin/main",
			}}
		}, kept: true},
		{name: "a session that is running", rec: func(*testing.T) domain.SessionRecord {
			return domain.SessionRecord{ProvisionState: domain.SessionProvisionReady}
		}, kept: true},
		{name: "a session that already ended", rec: func(*testing.T) domain.SessionRecord {
			return domain.SessionRecord{ProvisionState: domain.SessionProvisionFailed, IsTerminated: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &branchStateStore{fakeStore: newFakeStore()}
			rec := tc.rec(t)
			rec.ID, rec.ProjectID, rec.Kind = "w-1", "mer", domain.KindWorker
			st.sessions["w-1"] = rec
			fc := &fakeCommander{}
			kept, err := (&Service{manager: fc, store: st}).EndDeadQueuedAttempt(context.Background(), "w-1")
			if err != nil {
				t.Fatal(err)
			}
			if kept != tc.kept || slices.Contains(fc.killed, "w-1") != tc.ended {
				t.Fatalf("kept = %v, killed = %v", kept, fc.killed)
			}
		})
	}
}
