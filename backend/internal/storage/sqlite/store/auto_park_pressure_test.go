package store_test

import (
	"context"
	"testing"
	"time"
)

func TestAutoParkPressureDefaultsOnAndPersists(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	initial, err := s.GetAppSettings(ctx)
	if err != nil || !initial.AutoParkPressure {
		t.Fatalf("initial = %+v, %v; want pressure parking on", initial, err)
	}
	for _, enabled := range []bool{false, true} {
		if err := s.SetAutoParkPressure(ctx, enabled, time.Now()); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetAppSettings(ctx)
		if err != nil || got.AutoParkPressure != enabled || !got.AutoPark {
			t.Fatalf("after set %v: %+v, %v", enabled, got, err)
		}
	}
}
