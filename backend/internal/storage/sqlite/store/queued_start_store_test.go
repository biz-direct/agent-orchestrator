package store_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestQueuedStartCompareAndSetAndRequestLifetime(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	q := domain.QueuedStart{
		ID: "qs-1", ProjectID: "mer", Kind: domain.QueuedStartDelegate, ClientRequestID: "req-1",
		ClientRequestHash: "hash-1", CallerSessionID: "orch-1", StartTries: 1, LookFailures: 2,
		State: domain.QueuedStartQueued, ResetsAt: &reset, NextCheckAt: reset, ExpiresAt: now.Add(48 * time.Hour), CreatedAt: now, UpdatedAt: now,
	}
	if ok, err := s.InsertQueuedStart(ctx, q, []byte(`{"brief":"x"}`), 20); err != nil || !ok {
		t.Fatal(ok, err)
	}
	got, found, err := s.GetQueuedStart(ctx, "qs-1")
	if err != nil || !found || got.Revision != 1 || !got.ResetsAt.Equal(reset) ||
		got.ClientRequestHash != "hash-1" || got.CallerSessionID != "orch-1" || got.StartTries != 1 || got.LookFailures != 2 {
		t.Fatalf("got = %+v, %v, %v", got, found, err)
	}
	if byReq, found, _ := s.GetQueuedStartByClientRequest(ctx, "req-1"); !found || byReq.ID != "qs-1" {
		t.Fatalf("by client request = %+v, %v", byReq, found)
	}
	if n, _ := s.CountActiveQueuedStarts(ctx, "mer"); n != 1 {
		t.Fatalf("active count = %d", n)
	}

	// A write at the revision read applies once; a second at the same,
	// now old, revision is refused.
	claimed := got
	claimed.State = domain.QueuedStartStarting
	if ok, err := s.UpdateQueuedStart(ctx, claimed, got.Revision); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	cancelled := got
	cancelled.State, cancelled.Reason = domain.QueuedStartCancelled, domain.QueuedStartCancelledByPerson
	if ok, err := s.UpdateQueuedStart(ctx, cancelled, got.Revision); err != nil || ok {
		t.Fatalf("stale write = %v, %v", ok, err)
	}
	if req, _ := s.GetQueuedStartRequest(ctx, "qs-1"); string(req) != `{"brief":"x"}` {
		t.Fatalf("request while starting = %q", req)
	}
	if visible, _ := s.ListVisibleQueuedStarts(ctx); len(visible) != 1 {
		t.Fatalf("visible = %+v", visible)
	}

	// Ending it drops the stored request and, once started, the row from
	// the visible list.
	started := claimed
	started.State, started.SessionID = domain.QueuedStartStarted, "w-1"
	if ok, err := s.UpdateQueuedStart(ctx, started, got.Revision+1); err != nil || !ok {
		t.Fatalf("start = %v, %v", ok, err)
	}
	if req, _ := s.GetQueuedStartRequest(ctx, "qs-1"); len(req) != 0 {
		t.Fatalf("request kept after the start: %q", req)
	}
	if active, _ := s.ListActiveQueuedStarts(ctx); len(active) != 0 {
		t.Fatalf("active = %+v", active)
	}
	if visible, _ := s.ListVisibleQueuedStarts(ctx); len(visible) != 0 {
		t.Fatalf("visible after the start = %+v", visible)
	}
}

func TestQueuedStartFailedStaysVisibleUntilDismissed(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	q := domain.QueuedStart{ID: "qs-2", ProjectID: "mer", State: domain.QueuedStartQueued, NextCheckAt: now, ExpiresAt: now, CreatedAt: now, UpdatedAt: now}
	if ok, err := s.InsertQueuedStart(ctx, q, []byte(`{}`), 20); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, _ := s.DismissQueuedStart(ctx, "qs-2"); ok {
		t.Fatal("dismissed a start that still waits")
	}
	failed := q
	failed.State, failed.Reason = domain.QueuedStartFailed, "its project was removed"
	if ok, err := s.UpdateQueuedStart(ctx, failed, 1); err != nil || !ok {
		t.Fatalf("fail = %v, %v", ok, err)
	}
	if visible, _ := s.ListVisibleQueuedStarts(ctx); len(visible) != 1 || visible[0].Reason != "its project was removed" {
		t.Fatalf("visible = %+v", visible)
	}
	if ok, err := s.DismissQueuedStart(ctx, "qs-2"); err != nil || !ok {
		t.Fatalf("dismiss = %v, %v", ok, err)
	}
	if visible, _ := s.ListVisibleQueuedStarts(ctx); len(visible) != 0 {
		t.Fatalf("visible after dismiss = %+v", visible)
	}
}

// The cap is checked in the insert itself: starts queued at once for one
// project never pass it, and another project keeps its own room.
func TestQueuedStartInsertHoldsTheCapUnderConcurrency(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	const limit = 5
	var wg sync.WaitGroup
	var inserted atomic.Int32
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := domain.QueuedStart{ID: fmt.Sprintf("qs-%d", i), ProjectID: "mer", Kind: domain.QueuedStartDelegate, State: domain.QueuedStartQueued, CreatedAt: now, UpdatedAt: now}
			ok, err := s.InsertQueuedStart(ctx, q, []byte(`{}`), limit)
			if err != nil {
				t.Errorf("insert %s: %v", q.ID, err)
			}
			if ok {
				inserted.Add(1)
			}
		}()
	}
	wg.Wait()
	if n, _ := s.CountActiveQueuedStarts(ctx, "mer"); inserted.Load() != limit || n != limit {
		t.Fatalf("inserted %d, active %d; want %d", inserted.Load(), n, limit)
	}
	other := domain.QueuedStart{ID: "qs-other", ProjectID: "other", Kind: domain.QueuedStartDelegate, State: domain.QueuedStartQueued, CreatedAt: now, UpdatedAt: now}
	if ok, err := s.InsertQueuedStart(ctx, other, []byte(`{}`), limit); err != nil || !ok {
		t.Fatalf("another project: %v, %v", ok, err)
	}
}
