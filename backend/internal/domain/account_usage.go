package domain

// AccountUsagePolicy says what a session start does when the account it would
// run on has no usage left in a window that applies to its model.
type AccountUsagePolicy string

const (
	// AccountUsageAuto is for starts nobody waits on, such as automations and
	// the daemon's own restores. A start with no account pinned moves to an
	// account with usage left; a pinned one starts and raises a notification
	// that names the account and when it resets.
	AccountUsageAuto AccountUsagePolicy = ""
	// AccountUsageGuard refuses the start with AGENT_ACCOUNT_USAGE_EXHAUSTED
	// before anything starts, for people and agents.
	AccountUsageGuard AccountUsagePolicy = "guard"
	// AccountUsageAllow starts anyway: the caller saw the alert and chose to.
	AccountUsageAllow AccountUsagePolicy = "allow"
)

// AccountUsagePolicyFor is the policy of a start a person or agent asked for:
// guarded unless they chose to start anyway.
func AccountUsagePolicyFor(allowExhausted bool) AccountUsagePolicy {
	if allowExhausted {
		return AccountUsageAllow
	}
	return AccountUsageGuard
}
