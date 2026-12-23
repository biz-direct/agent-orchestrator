package store_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// The handoff setting a placing controller sent is kept per session. A later
// mark that sends none (an older controller's restore) keeps it, and only a
// live session with it on counts for AnyLiveDelegatedAccountHandoff.
func TestDelegatedAccountHandoffIsKeptPerSession(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedProject(t, s, "rmt")
	rec := sampleRecord("rmt")
	rec.ClientRequestID, rec.ClientRequestHash = "req-1", "hash-1"
	rec.DelegatedAutoParkIdleMinutes = new(0)
	rec.DelegatedAccountHandoff = new(false)
	placed, fresh, err := s.CreateClientRequestSession(ctx, rec)
	if err != nil || !fresh {
		t.Fatalf("create placed session: %v %v", fresh, err)
	}
	other, err := s.CreateSession(ctx, sampleRecord("rmt"))
	if err != nil {
		t.Fatal(err)
	}

	check := func(id domain.SessionID, wantOn, wantSet bool) {
		t.Helper()
		on, set, err := s.DelegatedAccountHandoff(ctx, id)
		if err != nil || on != wantOn || set != wantSet {
			t.Fatalf("%s: on %v set %v err %v, want on %v set %v", id, on, set, err, wantOn, wantSet)
		}
	}
	check(placed.ID, false, true)
	check(other.ID, false, false)
	if live, err := s.AnyLiveDelegatedAccountHandoff(ctx); err != nil || live {
		t.Fatalf("any live on = %v, %v; want none", live, err)
	}

	if err := s.MarkSessionDelegated(ctx, placed.ID, 0, "", new(true)); err != nil {
		t.Fatal(err)
	}
	check(placed.ID, true, true)
	if err := s.MarkSessionDelegated(ctx, placed.ID, 0, "", nil); err != nil {
		t.Fatal(err)
	}
	check(placed.ID, true, true)
	if live, err := s.AnyLiveDelegatedAccountHandoff(ctx); err != nil || !live {
		t.Fatalf("any live on = %v, %v; want the placed session", live, err)
	}

	if err := s.MarkSessionDelegated(ctx, other.ID, 0, "", nil); err != nil {
		t.Fatal(err)
	}
	check(other.ID, false, false)
}

// A controller's setting reaches every live session it placed, also one
// placed before it sent a setting, and no session another controller placed.
func TestSetControllerAccountHandoffReachesOnlyThatControllersLiveSessions(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedProject(t, s, "rmt")
	place := func(key, controller string, handoff *bool) domain.SessionID {
		t.Helper()
		rec := sampleRecord("rmt")
		rec.ClientRequestID, rec.ClientRequestHash = key, key
		rec.DelegatedAutoParkIdleMinutes = new(0)
		rec.DelegatedControllerAccount, rec.DelegatedAccountHandoff = controller, handoff
		created, _, err := s.CreateClientRequestSession(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	before := place("before", "mac", nil)
	with := place("with", "mac", new(true))
	other := place("other", "laptop", new(true))

	n, err := s.SetControllerAccountHandoff(ctx, "mac", false)
	if err != nil || n != 2 {
		t.Fatalf("changed %d, %v; want the two sessions mac placed", n, err)
	}
	for id, want := range map[domain.SessionID]bool{before: false, with: false, other: true} {
		on, set, err := s.DelegatedAccountHandoff(ctx, id)
		if err != nil || !set || on != want {
			t.Fatalf("%s: on %v set %v err %v, want %v", id, on, set, err, want)
		}
	}
}
