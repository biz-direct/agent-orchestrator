package controllers

import "testing"

// The hook client is not trusted to say a turn hit a usage limit: only a
// stop-failure carrying one of the agents' own limit texts counts.
func TestActivityUsageLimitKeepsOnlyKnownLimitTextsOnAStopFailure(t *testing.T) {
	for _, tc := range []struct{ event, message, want string }{
		{"stop-failure", "You've hit your limit · resets 4pm (America/Edmonton)", "You've hit your limit · resets 4pm (America/Edmonton)"},
		{"stop-failure", "  Usage limit reached.  ", "Usage limit reached."},
		{"stop-failure", "API Error: 429 rate limited", ""},
		{"stop", "You've hit your limit", ""},
		{"stop-failure", "", ""},
	} {
		if got := activityUsageLimit(tc.event, tc.message); got != tc.want {
			t.Errorf("activityUsageLimit(%q, %q) = %q, want %q", tc.event, tc.message, got, tc.want)
		}
	}
}
