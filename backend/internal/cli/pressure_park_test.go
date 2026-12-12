package cli

import (
	"slices"
	"testing"
	"time"
)

func TestPressureLinesSayWhatASpawnParked(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   *spawnPressureView
		want []string
	}{
		{name: "no pressure"},
		{name: "parked", in: &spawnPressureView{Parked: []string{"ao-2", "ao-3"}}, want: []string{"memory pressure is critical: parked ao-2, ao-3 first"}},
		{name: "nothing to park", in: &spawnPressureView{Parked: []string{}, Warning: "no idle worker could be parked"}, want: []string{"warning: no idle worker could be parked"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pressureLines(tc.in); !slices.Equal(got, tc.want) {
				t.Fatalf("lines = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSessionListShowsWhyAWorkerWasParked(t *testing.T) {
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	for reason, want := range map[string]string{
		"manual":   "parked",
		"idle":     "parked (idle)",
		"done":     "parked (done)",
		"pressure": "parked (pressure)",
	} {
		sess := sessionDTO{ID: "ao-1", Status: "parked", Parked: &sessionParkedDTO{ParkedAt: at, Reason: reason}}
		if got := sessionActivityLabel(sess); got != want {
			t.Fatalf("reason %s: label %q, want %q", reason, got, want)
		}
	}
}
