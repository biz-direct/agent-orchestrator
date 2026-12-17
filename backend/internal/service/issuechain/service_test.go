package issuechain_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/issuechain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

const repo = "owner/repo"
const prURL = "https://github.com/" + repo + "/pull/10"

type tickets map[int]domain.ChainIssue

func (m tickets) IssueChainTicket(_ context.Context, _ string, n int) (domain.ChainIssue, error) {
	ticket, found := m[n]
	if !found {
		return ticket, fmt.Errorf("unexpected ticket %d", n)
	}
	return ticket, nil
}

type workers struct {
	wakeErr, sendErr error
	sends            int
	accepted         bool
	last             string
	spawned          map[string]domain.SessionID
	spawnErr         error
}

func (*workers) Validate(context.Context, domain.SessionRecord, bool) error { return nil }
func (w *workers) Ready(context.Context, domain.SessionRecord) error        { return w.wakeErr }
func (*workers) ContextWarning(context.Context, domain.SessionRecord) (string, error) {
	return "; context has been compacted", nil
}
func (w *workers) Send(_ context.Context, _ domain.SessionID, text, _ string) (bool, error) {
	w.sends++
	w.last = text
	return false, w.sendErr
}
func (w *workers) Accepted(_ context.Context, _ domain.SessionID, launch, id string) (bool, error) {
	return w.accepted && launch == "launch" && strings.HasSuffix(id, ":3"), nil
}
func (w *workers) Spawn(_ context.Context, _ domain.SessionRecord, _ int, key string) (domain.SessionID, error) {
	if w.spawned == nil {
		w.spawned = make(map[string]domain.SessionID)
	}
	w.spawned[key] = "proj-2"
	return w.spawned[key], w.spawnErr
}

type fixture struct {
	t       *testing.T
	store   *sqlite.Store
	ctx     context.Context
	session domain.SessionID
	tracker tickets
	workers *workers
	reports []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, store: sqlitetest.MustOpen(t), ctx: t.Context(), workers: &workers{}}
	if err := f.store.UpsertProject(f.ctx, domain.ProjectRecord{ID: "proj", Path: t.TempDir(), RepoOriginURL: "https://github.com/" + repo, RegisteredAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f.session = f.newWorker("1")
	f.tracker = tickets{
		1: {Closed: true, ClosingPR: prURL, Dependents: []domain.ChainIssueLink{{Number: 2, Repository: repo}, {Number: 3, Repository: repo}}},
		2: {BlockedBy: []domain.ChainIssueLink{{Number: 4, Repository: repo}}},
		3: {BlockedBy: []domain.ChainIssueLink{{Number: 1, Repository: repo, Closed: true}}},
	}
	return f
}

func (f *fixture) newWorker(issue domain.IssueID) domain.SessionID {
	f.t.Helper()
	now := time.Now().UTC()
	rec, err := f.store.CreateSession(f.ctx, domain.SessionRecord{
		ProjectID: "proj", IssueID: issue, Kind: domain.KindWorker, Harness: domain.HarnessPi, Mode: domain.SessionModeTUI,
		Metadata:  domain.SessionMetadata{RuntimeLaunchID: "launch"},
		CreatedAt: now, UpdatedAt: now, Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: now},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return rec.ID
}

func (f *fixture) pr(merged bool) {
	f.t.Helper()
	f.prFor(f.session, 10, merged)
}

func (f *fixture) prFor(id domain.SessionID, n int, merged bool) {
	f.t.Helper()
	err := f.store.WriteSCMObservation(f.ctx, domain.PullRequest{
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, n), SessionID: id, Provider: "github", Host: "github.com", Repo: repo, Number: n, Merged: merged, Closed: true, UpdatedAt: time.Now(),
	}, nil, nil, nil, nil, ports.ReviewWritePreserve)
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) service() *issuechain.Service {
	return issuechain.New(f.store, f.tracker, f.workers, func(_ context.Context, c domain.IssueChain) error {
		f.reports = append(f.reports, c.Notice.Note)
		return nil
	})
}

func (f *fixture) start(in issuechain.StartInput) {
	f.t.Helper()
	if _, err := f.service().Start(f.ctx, f.session, in); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) reconcile() issuechain.Status {
	f.t.Helper()
	s := f.service()
	if err := s.Reconcile(f.ctx, f.session); err != nil {
		f.t.Fatal(err)
	}
	out, err := s.Get(f.ctx, f.session)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func TestIssueChainAdvanceSelectsUnblockedAndPersistsOwnership(t *testing.T) {
	f := newFixture(t)
	f.pr(true)
	if pending, err := f.store.ListPendingIssueChains(f.ctx); err != nil || len(pending) != 0 {
		t.Fatalf("merge without opt-in should not schedule work: %v %v", pending, err)
	}
	f.start(issuechain.StartInput{})
	out := f.reconcile()
	f.tracker[3] = domain.ChainIssue{}
	if out.Issue != 3 || out.WorkerID != f.session || len(out.Remaining) != 1 || out.Remaining[0] != 2 {
		t.Fatalf("expected ready #3 and blocked #2: %+v", out)
	}
	if len(f.reports) != 1 || !strings.Contains(f.reports[0], "advanced #1 → #3") || !strings.Contains(f.reports[0], "compacted") {
		t.Fatalf("advance reports = %v", f.reports)
	}
	rec, _, err := f.store.GetSession(f.ctx, f.session)
	if err != nil || rec.IssueID != "3" || !strings.Contains(f.workers.last, "rebase") {
		t.Fatalf("handoff not applied: issue=%s prompt=%q err=%v", rec.IssueID, f.workers.last, err)
	}
	f.reconcile()
	if f.workers.sends != 1 {
		t.Fatalf("prior PR was replayed: %d", f.workers.sends)
	}
}

func TestIssueChainDoesNotStartOwnedOrUnmergedOrPaused(t *testing.T) {
	tests := []struct {
		name     string
		arrange  func(*fixture)
		reason   string
		finished bool
		unmerged bool
	}{
		{"owned", func(f *fixture) { f.newWorker("owner/repo#3") }, "already owned", false, false},
		{"closed PR", func(f *fixture) { f.tracker[1] = domain.ChainIssue{} }, "closed without merging", true, true},
		{"manual issue close", func(f *fixture) { f.tracker[1] = domain.ChainIssue{Closed: true} }, "without a verified PR merge", true, false},
		{"paused", func(f *fixture) {
			if _, err := f.service().Control(f.ctx, f.session, issuechain.ControlInput{Paused: true}); err != nil {
				f.t.Fatal(err)
			}
		}, "waiting", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.pr(!tt.unmerged)
			f.start(issuechain.StartInput{Next: []int{3}})
			tt.arrange(f)
			out := f.reconcile()
			if f.workers.sends != 0 || out.Issue != 1 || !strings.Contains(out.Reason, tt.reason) || out.Finished != tt.finished {
				t.Fatalf("unexpected handoff: %+v sends=%d", out, f.workers.sends)
			}
		})
	}
}

func TestIssueChainWakeFailureAndUncertainDeliveryAcrossRestart(t *testing.T) {
	f := newFixture(t)
	f.pr(true)
	f.start(issuechain.StartInput{Next: []int{3}})
	f.workers.wakeErr = errors.New("wake failed")
	if err := f.service().Reconcile(f.ctx, f.session); !errors.Is(err, f.workers.wakeErr) {
		t.Fatalf("wake result: %v", err)
	}
	if len(f.reports) != 1 || !strings.Contains(f.reports[0], "woken") || f.workers.sends != 0 {
		t.Fatalf("wake failure must report without writing: %v sends=%d", f.reports, f.workers.sends)
	}
	f.workers.wakeErr = nil
	f.workers.sendErr = errors.New("confirmation timed out")
	if err := f.service().Reconcile(f.ctx, f.session); !errors.Is(err, f.workers.sendErr) {
		t.Fatalf("send result: %v", err)
	}
	if out := f.reconcile(); out.PendingIssue != 3 || out.Issue != 1 || f.workers.sends != 1 {
		t.Fatalf("an uncertain write must not be retried: %+v sends=%d", out, f.workers.sends)
	}
	f.workers.accepted = true
	if out := f.reconcile(); out.Issue != 3 || out.PendingIssue != 0 || f.workers.sends != 1 {
		t.Fatalf("late receipt did not settle the original handoff: %+v sends=%d", out, f.workers.sends)
	}
}

func TestIssueChainFreshWorkerReusesIdempotencyKeyAfterAmbiguousSpawn(t *testing.T) {
	f := newFixture(t)
	f.pr(true)
	f.start(issuechain.StartInput{Next: []int{3}, FreshWorker: true})
	f.workers.spawnErr = errors.New("disconnected after provisioning")
	if err := f.service().Reconcile(f.ctx, f.session); !errors.Is(err, f.workers.spawnErr) {
		t.Fatalf("spawn result: %v", err)
	}
	f.workers.spawnErr = nil
	if out := f.reconcile(); out.Issue != 3 || out.WorkerID != "proj-2" || len(f.workers.spawned) != 1 {
		t.Fatalf("fresh worker did not recover by original key: %+v keys=%v", out, f.workers.spawned)
	}
}

func TestIssueChainUncertainDeliveryKeepsTicketReservedWhilePaused(t *testing.T) {
	f := newFixture(t)
	f.pr(true)
	f.start(issuechain.StartInput{Next: []int{3}})
	f.workers.sendErr = errors.New("acceptance unconfirmed")
	if err := f.service().Reconcile(f.ctx, f.session); !errors.Is(err, f.workers.sendErr) {
		t.Fatalf("send result: %v", err)
	}
	svc := f.service()
	if _, err := svc.Control(f.ctx, f.session, issuechain.ControlInput{Paused: true}); err != nil {
		t.Fatal(err)
	}
	other := f.newWorker("6")
	f.prFor(other, 11, true)
	f.tracker[6] = domain.ChainIssue{Closed: true, ClosingPR: "https://github.com/" + repo + "/pull/11"}
	if _, err := svc.Start(f.ctx, other, issuechain.StartInput{Next: []int{3}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Reconcile(f.ctx, other); err != nil {
		t.Fatal(err)
	}
	out, err := svc.Get(f.ctx, other)
	if err != nil || !strings.Contains(out.Reason, "reserved") || f.workers.sends != 1 {
		t.Fatalf("competing chain was not blocked: %+v sends=%d err=%v", out, f.workers.sends, err)
	}
}
