package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestSessionParkingIsKeptPerLaunch(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedProject(t, s, "mer")
	rec, err := s.CreateSession(ctx, sampleRecord("mer"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 11, 16, 0, 0, 0, time.UTC)
	fact := domain.SessionParking{ParkedAt: at, Reason: domain.ParkReasonManual, Note: "waiting on CI", Launch: "launch-1"}
	if ok, err := s.ParkSession(ctx, rec.ID, fact); err != nil || !ok {
		t.Fatalf("park = %v %v", ok, err)
	}
	if ok, err := s.ParkSession(ctx, rec.ID, fact); err != nil || ok {
		t.Fatalf("parking the same launch again = %v %v, want false", ok, err)
	}

	if err := s.SetSessionParkingWakeFailed(ctx, rec.ID, at.Add(time.Minute), "native history missing", "launch-2"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionParkingPendingMessages(ctx, rec.ID, []string{"first", "second"}); err != nil {
		t.Fatal(err)
	}
	wakeAt := at.Add(30 * time.Minute)
	if err := s.SetSessionParkingWakeAt(ctx, rec.ID, &wakeAt, "check CI"); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.GetSessionParking(ctx, rec.ID)
	if err != nil || !found {
		t.Fatalf("get = %v %v", found, err)
	}
	if got.Note != "check CI" || got.WakeAt == nil || !got.WakeAt.Equal(wakeAt) || got.Launch != "launch-2" || got.WakeFailedAt == nil ||
		got.WakeError != "native history missing" || len(got.PendingMessages) != 2 || got.PendingMessages[1] != "second" {
		t.Fatalf("parked fact = %+v", got)
	}

	// A later launch replaces the fact and drops what the old one kept.
	if ok, err := s.ParkSession(ctx, rec.ID, domain.SessionParking{ParkedAt: at.Add(time.Hour), Reason: domain.ParkReasonManual, Launch: "launch-3"}); err != nil || !ok {
		t.Fatalf("park a later launch = %v %v", ok, err)
	}
	all, err := s.ListSessionParkings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if replaced := all[rec.ID]; replaced.Launch != "launch-3" || replaced.WakeFailedAt != nil || replaced.WakeAt != nil || len(replaced.PendingMessages) != 0 {
		t.Fatalf("replaced fact = %+v", replaced)
	}

	if err := s.SetSessionParkingWakeAt(ctx, rec.ID, nil, ""); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSessionParking(ctx, rec.ID); got.WakeAt != nil {
		t.Fatalf("cleared wake time = %v", got.WakeAt)
	}
	if err := s.ClearSessionParking(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetSessionParking(ctx, rec.ID); err != nil || found {
		t.Fatalf("after clear: found=%v err=%v", found, err)
	}
}
