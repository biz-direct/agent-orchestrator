package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestLimitWaitRoundTripsAndListsOnlyActive(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedProject(t, s, "mer")
	waitingRec, err := s.CreateSession(ctx, sampleRecord("mer"))
	if err != nil {
		t.Fatal(err)
	}
	continuedRec, err := s.CreateSession(ctx, sampleRecord("mer"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	waiting := domain.LimitWait{SessionID: waitingRec.ID, Harness: domain.HarnessCodex, FailedAt: now, ResetsAt: &reset, Phase: domain.LimitWaitWaiting, ResumeAt: &reset, UpdatedAt: now}
	if err := s.PutLimitWait(ctx, waiting); err != nil {
		t.Fatal(err)
	}
	if err := s.PutLimitWait(ctx, domain.LimitWait{SessionID: continuedRec.ID, Phase: domain.LimitWaitWaiting, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	// Replacing a row updates whether it is active.
	if err := s.PutLimitWait(ctx, domain.LimitWait{SessionID: continuedRec.ID, Phase: domain.LimitWaitContinued, Continues: []time.Time{now}, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	active, err := s.ListActiveLimitWaits(ctx)
	if err != nil || len(active) != 1 || active[0].SessionID != waitingRec.ID || !active[0].ResumeAt.Equal(reset) {
		t.Fatalf("active = %+v, %v", active, err)
	}
	got, found, err := s.GetLimitWait(ctx, continuedRec.ID)
	if err != nil || !found || got.Phase != domain.LimitWaitContinued || len(got.Continues) != 1 {
		t.Fatalf("continued = %+v, %v, %v", got, found, err)
	}
	if _, found, err := s.GetLimitWait(ctx, "none"); err != nil || found {
		t.Fatalf("missing wait = %v, %v", found, err)
	}
	if all, err := s.ListLimitWaits(ctx); err != nil || len(all) != 2 {
		t.Fatalf("all = %+v, %v", all, err)
	}
}

// The sweep writes only the row it read: a limit recorded meanwhile wins.
func TestLimitWaitUpdateWritesOnlyTheRevisionItRead(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedProject(t, s, "mer")
	rec, err := s.CreateSession(ctx, sampleRecord("mer"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	if err := s.PutLimitWait(ctx, domain.LimitWait{SessionID: rec.ID, Phase: domain.LimitWaitPending, FailedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	read, _, err := s.GetLimitWait(ctx, rec.ID)
	if err != nil || read.Revision != 1 {
		t.Fatalf("read = %+v, %v; want revision 1", read, err)
	}
	waiting := read
	waiting.Phase = domain.LimitWaitWaiting
	if ok, err := s.UpdateLimitWait(ctx, waiting, read.Revision); err != nil || !ok {
		t.Fatalf("update at the read revision = %v, %v", ok, err)
	}
	// A new limit lands; the sweep's next write of its stale copy is refused.
	later := now.Add(time.Hour)
	if err := s.PutLimitWait(ctx, domain.LimitWait{SessionID: rec.ID, Phase: domain.LimitWaitPending, FailedAt: later, UpdatedAt: later}); err != nil {
		t.Fatal(err)
	}
	stale := waiting
	stale.Phase = domain.LimitWaitContinued
	if ok, err := s.UpdateLimitWait(ctx, stale, read.Revision+1); err != nil || ok {
		t.Fatalf("stale update = %v, %v; want refused", ok, err)
	}
	got, _, err := s.GetLimitWait(ctx, rec.ID)
	if err != nil || got.Phase != domain.LimitWaitPending || !got.FailedAt.Equal(later) || got.Revision != 3 {
		t.Fatalf("after the refused write: %+v, %v; want the new limit at revision 3", got, err)
	}
}
