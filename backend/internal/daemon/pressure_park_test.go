package daemon

import (
	"testing"

	settingssvc "github.com/aoagents/agent-orchestrator/backend/internal/service/settings"
)

func TestPressureParkingFollowsTheAutomaticParkingSwitch(t *testing.T) {
	for _, tc := range []struct {
		autoPark, pressure, want bool
	}{
		{autoPark: true, pressure: true, want: true},
		{autoPark: false, pressure: true, want: false},
		{autoPark: true, pressure: false, want: false},
		{autoPark: false, pressure: false, want: false},
	} {
		if got := pressureParkingOn(settingssvc.Snapshot{AutoPark: tc.autoPark, AutoParkPressure: tc.pressure}); got != tc.want {
			t.Fatalf("autoPark=%v pressure=%v: on=%v, want %v", tc.autoPark, tc.pressure, got, tc.want)
		}
	}
}
