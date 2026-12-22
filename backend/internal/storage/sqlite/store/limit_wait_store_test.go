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
