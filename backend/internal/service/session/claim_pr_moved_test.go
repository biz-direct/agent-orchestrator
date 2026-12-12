package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestPRMovedAwayNotifiesSource(t *testing.T) {
	st := newFakeStore()
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Metadata: domain.SessionMetadata{WorkspacePath: "/ws"}}
	st.projects["mer"] = domain.ProjectRecord{ID: "mer", RepoOriginURL: "https://github.com/acme/repo"}
	st.pr["mer-1"] = domain.PRFacts{URL: "https://github.com/acme/repo/pull/7", Number: 7, CI: domain.CIPassing}
	obs := ports.SCMObservation{Fetched: true, Provider: "github", Host: "github.com", Repo: "acme/repo", PR: ports.SCMPRObservation{URL: "https://github.com/acme/repo/pull/7", Number: 7}}
	type moved struct {
		from, to domain.SessionID
		number   int
	}
	var got []moved
	notify := func(_ context.Context, from, to domain.SessionID, pr domain.PullRequest) {
		got = append(got, moved{from, to, pr.Number})
	}

	svc := NewWithDeps(Deps{Store: st, PRClaimer: &fakePRClaimer{out: errorFreeClaimOutcome{ports.ClaimOutcome{PreviousOwner: "mer-2"}}}, SCM: fakeSCM{obs: obs}})
	svc.SetPRMovedNotifier(notify)
	if _, err := svc.ClaimPR(context.Background(), "mer-1", "7", ClaimPROptions{AllowTakeover: true}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (moved{"mer-2", "mer-1", 7}) {
		t.Fatalf("notified = %+v", got)
	}

	// A terminated previous owner has nobody to tell.
	got = nil
	svc = NewWithDeps(Deps{Store: st, PRClaimer: &fakePRClaimer{out: errorFreeClaimOutcome{ports.ClaimOutcome{PreviousOwner: "mer-2", OwnerTerminated: true}}}, SCM: fakeSCM{obs: obs}})
	svc.SetPRMovedNotifier(notify)
	if _, err := svc.ClaimPR(context.Background(), "mer-1", "7", ClaimPROptions{AllowTakeover: true}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("notified a terminated owner: %+v", got)
	}
}

type failingPRListStore struct{ *fakeStore }

func (failingPRListStore) ListPRsBySession(context.Context, domain.SessionID) ([]domain.PullRequest, error) {
	return nil, errors.New("read failed")
}

// The PR has changed hands once the claim succeeds, so the previous owner is
// told even if reading the result back afterwards fails.
func TestPRMovedNoticeIsSentEvenIfTheResultCantBeRead(t *testing.T) {
	st := newFakeStore()
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Metadata: domain.SessionMetadata{WorkspacePath: "/ws"}}
	st.projects["mer"] = domain.ProjectRecord{ID: "mer", RepoOriginURL: "https://github.com/acme/repo"}
	obs := ports.SCMObservation{Fetched: true, Provider: "github", Host: "github.com", Repo: "acme/repo", PR: ports.SCMPRObservation{URL: "https://github.com/acme/repo/pull/7", Number: 7}}
	var told []domain.SessionID
	svc := NewWithDeps(Deps{Store: failingPRListStore{st}, PRClaimer: &fakePRClaimer{out: errorFreeClaimOutcome{ports.ClaimOutcome{PreviousOwner: "mer-2"}}}, SCM: fakeSCM{obs: obs}})
	svc.SetPRMovedNotifier(func(_ context.Context, from, _ domain.SessionID, _ domain.PullRequest) { told = append(told, from) })
	if _, err := svc.ClaimPR(context.Background(), "mer-1", "7", ClaimPROptions{AllowTakeover: true}); err == nil {
		t.Fatal("want the read error")
	}
	if len(told) != 1 || told[0] != "mer-2" {
		t.Fatalf("told = %v, want the previous owner", told)
	}
}

// createdAtSCM reports a provider creation time and author for chosen PR numbers.
type createdAtSCM struct {
	claimTargetSCM
	createdAt map[int]time.Time
	author    map[int]string
}

func (f *createdAtSCM) FetchPullRequests(ctx context.Context, refs []ports.SCMPRRef) ([]ports.SCMObservation, error) {
	batch, err := f.claimTargetSCM.FetchPullRequests(ctx, refs)
	batch[0].PR.CreatedAtProvider = f.createdAt[refs[0].Number]
	batch[0].PR.Author = f.author[refs[0].Number]
	return batch, err
}

// The PRs a session opened are attached in one pass, whatever branch they are
// on and beside the PR it already had. A PR another active session owns stays
// with that session, a PR older than the session, authored by another account
// or in another repository is refused, and the session's recorded branch is
// left alone.
func TestClaimCreatedPRsAttachesEachWithoutTakingOver(t *testing.T) {
	st := sqlitetest.MustOpen(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Path: "/tmp/mer", RepoOriginURL: "https://github.com/acme/repo", RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	newWorker := func(branch string) domain.SessionID {
		t.Helper()
		rec, err := st.CreateSession(ctx, domain.SessionRecord{
			ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
			Metadata:  domain.SessionMetadata{Branch: branch, WorkspacePath: "/ws"},
			CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		return rec.ID
	}
	pr := func(number int) string { return fmt.Sprintf("https://github.com/acme/repo/pull/%d", number) }
	owned := func(id domain.SessionID) []string {
		t.Helper()
		prs, err := st.ListPRsBySession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var urls []string
		for _, pr := range prs {
			urls = append(urls, pr.URL)
		}
		slices.Sort(urls)
		return urls
	}
	worker, other := newWorker("orchestrator/mer-1/root"), newWorker("orchestrator/mer-2/root")
	for number, owner := range map[int]domain.SessionID{1: worker, 4: other} {
		if err := st.WriteSCMObservation(ctx, domain.PullRequest{URL: pr(number), SessionID: owner, Number: number, UpdatedAt: now, ObservedAt: now}, nil, nil, nil, nil, ports.ReviewWritePreserve); err != nil {
			t.Fatal(err)
		}
	}

	scm := &createdAtSCM{
		createdAt: map[int]time.Time{2: now.Add(time.Minute), 5: now.Add(-time.Hour)},
		author:    map[int]string{2: "Operator", 6: "someone-else"},
	}
	svc := NewWithDeps(Deps{Store: st, SCM: scm, GithubIdentity: &signedIn{identity: ports.SCMIdentity{Login: "operator", Human: true}}})
	svc.runBackground = runInline
	// perf/* branches are outside the session namespace, so only the command's
	// own output ties these PRs to the session.
	svc.ClaimCreatedPRs(worker, []string{pr(2), pr(3), pr(5), pr(6), pr(1), "https://github.com/other/repo/pull/9", pr(4)})

	if got, want := owned(worker), []string{pr(1), pr(2), pr(3)}; !slices.Equal(got, want) {
		t.Fatalf("worker PRs = %v, want %v", got, want)
	}
	if got, want := owned(other), []string{pr(4)}; !slices.Equal(got, want) {
		t.Fatalf("other session's PRs = %v, want %v: an active owner's PR was taken", got, want)
	}
	if len(scm.refs) != 1 || scm.refs[0].URL != pr(4) {
		t.Fatalf("last provider read = %+v, want the refused %s: an owned or foreign PR must not be fetched", scm.refs, pr(4))
	}
	rec, _, err := st.GetSession(ctx, worker)
	if err != nil || rec.Metadata.Branch != "orchestrator/mer-1/root" {
		t.Fatalf("session branch = %q, err=%v, want it unchanged", rec.Metadata.Branch, err)
	}
}

func claimErrorCode(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

// A worker on a server claims a PR under the same rules as a session here: a
// live owner here keeps it under --no-takeover, and a takeover releases it
// here and tells that owner. A PR another server's worker owns is refused.
func TestRemoteClaimFollowsThisComputersOwnershipRules(t *testing.T) {
	st := sqlitetest.MustOpen(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Path: "/tmp/mer", RepoOriginURL: "https://github.com/acme/repo", RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	owner, err := st.CreateSession(ctx, domain.SessionRecord{ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Metadata: domain.SessionMetadata{WorkspacePath: "/ws"}, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	pr7 := "https://github.com/acme/repo/pull/7"
	if err := st.WriteSCMObservation(ctx, domain.PullRequest{URL: pr7, SessionID: owner.ID, Number: 7, UpdatedAt: now, ObservedAt: now}, nil, nil, nil, nil, ports.ReviewWritePreserve); err != nil {
		t.Fatal(err)
	}
	var moved []string
	svc := NewWithDeps(Deps{Store: st, SCM: &claimTargetSCM{}})
	svc.SetPRMovedNotifier(func(_ context.Context, from, to domain.SessionID, pr domain.PullRequest) {
		moved = append(moved, fmt.Sprintf("%s->%s #%d", from, to, pr.Number))
	})
	svc.SetRemotePROwner(func(_ context.Context, prURL string) (domain.SessionID, bool) {
		return "vm2-mer-3", prURL == "https://github.com/acme/repo/pull/9"
	})

	var claimed ports.PRClaimedByActiveSessionError
	if _, err := svc.PrepareRemotePRClaim(ctx, "mer", "vm-mer-1", "7", false); !errors.As(err, &claimed) || claimed.Owner != owner.ID {
		t.Fatalf("--no-takeover of a PR a live session here owns: err = %v", err)
	}
	if _, found, _ := st.GetPR(ctx, pr7); !found {
		t.Fatal("a refused claim must leave the PR with its owner")
	}

	claim, err := svc.PrepareRemotePRClaim(ctx, "mer", "vm-mer-1", "7", true)
	if err != nil || claim.URL != pr7 || claim.LocalOwner != owner.ID || !claim.OwnerActive {
		t.Fatalf("takeover claim = %+v, %v", claim, err)
	}
	svc.CompleteRemotePRClaim(ctx, claim, "vm-mer-1")
	if _, found, _ := st.GetPR(ctx, pr7); found {
		t.Fatal("a PR the server's worker took over must leave its owner here")
	}
	if want := []string{string(owner.ID) + "->vm-mer-1 #7"}; !slices.Equal(moved, want) {
		t.Fatalf("moved notices = %v, want %v", moved, want)
	}

	free, err := svc.PrepareRemotePRClaim(ctx, "mer", "vm-mer-1", "8", false)
	if err != nil || free.URL != "https://github.com/acme/repo/pull/8" || free.LocalOwner != "" {
		t.Fatalf("an unowned PR = %+v, %v", free, err)
	}
	for _, takeover := range []bool{false, true} {
		if _, err := svc.PrepareRemotePRClaim(ctx, "mer", "vm-mer-1", "9", takeover); claimErrorCode(err) != "PR_CLAIMED_BY_REMOTE_WORKER" {
			t.Fatalf("takeover=%t of another server's worker's PR: err = %v", takeover, err)
		}
	}
	if _, err := svc.PrepareRemotePRClaim(ctx, "mer", "vm2-mer-3", "9", false); err != nil {
		t.Fatalf("the owning worker may claim its own PR again: %v", err)
	}
}

// A session here cannot claim a PR a live worker on a server owns, with or
// without takeover: the server cannot hand it over, so it would have two
// owners. This also covers the automatic claims, which never take over.
func TestLocalClaimRefusesAPRAWorkerOnAServerOwns(t *testing.T) {
	st := newFakeStore()
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Metadata: domain.SessionMetadata{WorkspacePath: "/ws"}}
	st.projects["mer"] = domain.ProjectRecord{ID: "mer", RepoOriginURL: "https://github.com/acme/repo"}
	scm := &claimTargetSCM{}
	svc := NewWithDeps(Deps{Store: st, PRClaimer: &fakePRClaimer{}, SCM: scm})
	svc.SetRemotePROwner(func(_ context.Context, prURL string) (domain.SessionID, bool) {
		return "vm-mer-1", prURL == "https://github.com/acme/repo/pull/9"
	})
	for _, takeover := range []bool{false, true} {
		if _, err := svc.ClaimPR(context.Background(), "mer-1", "9", ClaimPROptions{AllowTakeover: takeover}); claimErrorCode(err) != "PR_CLAIMED_BY_REMOTE_WORKER" {
			t.Fatalf("takeover=%t: err = %v, want PR_CLAIMED_BY_REMOTE_WORKER", takeover, err)
		}
	}
	if len(scm.refs) != 0 {
		t.Fatalf("a refused claim must not read the provider: %+v", scm.refs)
	}
}
