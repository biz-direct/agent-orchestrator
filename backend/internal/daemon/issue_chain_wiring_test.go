package daemon

import (
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestIssueChainReportIsDurableAndDeduplicated(t *testing.T) {
	st := sqlitetest.MustOpen(t)
	ctx := t.Context()
	now := time.Now().UTC()
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "repo", Path: t.TempDir(), RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	worker, err := st.CreateSession(ctx, domain.SessionRecord{ProjectID: "repo", Kind: domain.KindWorker, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	chain := domain.IssueChain{ID: worker.ID, ProjectID: worker.ProjectID, Sequence: 1,
		Notice: &domain.IssueChainNotice{WorkerID: worker.ID, Note: "advanced #1 → #2"},
	}
	wakes := 0
	for range 2 {
		if err := issueChainReporter(st, func() { wakes++ })(ctx, chain); err != nil {
			t.Fatal(err)
		}
	}
	reports, err := st.ListReportsByProject(ctx, worker.ProjectID)
	if err != nil || len(reports) != 1 || wakes != 1 {
		t.Fatalf("reports = %+v; wakes=%d; error=%v", reports, wakes, err)
	}
	if reports[0].DeliveryState != domain.ReportPending || reports[0].AvailableAt.After(time.Now()) {
		t.Fatalf("report not ready for the orchestrator: %+v", reports[0])
	}
}
