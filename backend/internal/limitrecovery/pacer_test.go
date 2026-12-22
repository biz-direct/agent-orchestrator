package limitrecovery

import (
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestPacerSpacesStartsOnOneAccount(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	p := NewPacer()
	if got := p.NextFor("acct-a", false, now); !got.Equal(now) {
		t.Fatalf("first start waits until %v", got)
	}
	p.Started("acct-a", now)
	if got := p.NextFor("acct-a", false, now.Add(5*time.Second)); !got.Equal(now.Add(Stagger)) {
		t.Fatalf("second start on the same account = %v, want %v", got, now.Add(Stagger))
	}
	if got := p.NextFor("acct-a", true, now.Add(5*time.Second)); !got.Equal(now.Add(Stagger)) {
		t.Fatalf("a resumed worker is spaced too = %v", got)
	}
	if got := p.NextFor("acct-b", false, now.Add(5*time.Second)); !got.Equal(now.Add(5 * time.Second)) {
		t.Fatalf("another account is not held back = %v", got)
	}
	if got := p.NextFor("acct-a", false, now.Add(Stagger)); !got.Equal(now.Add(Stagger)) {
		t.Fatalf("after the stagger = %v", got)
	}
}

// Resumed workers go first: a held account makes queued starts wait, never
// the resumed worker.
func TestPacerHoldPutsResumedWorkersFirst(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	p := NewPacer()
	p.Hold("acct-a", now.Add(Stagger))
	if got := p.NextFor("acct-a", false, now); !got.Equal(now.Add(Stagger)) {
		t.Fatalf("queued start on a held account = %v, want %v", got, now.Add(Stagger))
	}
	if got := p.NextFor("acct-a", true, now); !got.Equal(now) {
		t.Fatalf("resumed worker on its held account = %v, want now", got)
	}
	p.Started("acct-a", now)
	// The worker's own start spaces the queued one after it.
	if got := p.NextFor("acct-a", false, now.Add(time.Second)); !got.Equal(now.Add(Stagger)) {
		t.Fatalf("queued start after the resumed one = %v", got)
	}
	// A hold that ended no longer counts.
	if got := p.NextFor("acct-a", false, now.Add(2*Stagger)); !got.Equal(now.Add(2 * Stagger)) {
		t.Fatalf("after the hold = %v", got)
	}
}

func TestPacerConcurrentUse(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	p := NewPacer()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.Hold("acct-a", now.Add(time.Duration(i)*time.Second))
			p.Started("acct-a", now)
			_ = p.NextFor("acct-a", i%2 == 0, now)
		}()
	}
	wg.Wait()
}

func TestContinueAccountAndResumeDue(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	moved := now.Add(-time.Minute)
	w := domain.LimitWait{AccountID: "old", TargetAccountID: "new"}
	if got := ContinueAccount(w); got != "old" {
		t.Fatalf("not moved yet = %q", got)
	}
	w.MovedAt = &moved
	if got := ContinueAccount(w); got != "new" {
		t.Fatalf("moved = %q", got)
	}
	due := now
	w.Phase, w.ResumeAt = domain.LimitWaitWaiting, &due
	if !ResumeDue(w, now) || ResumeDue(w, now.Add(-time.Second)) {
		t.Fatal("ResumeDue must wait for ResumeAt")
	}
	w.Phase = domain.LimitWaitStopped
	if ResumeDue(w, now) {
		t.Fatal("a stopped wait is not due")
	}
}
