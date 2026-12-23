// Package accountusage decides which subscription account a session start
// should run on, and refuses a start on an account with no usage left in a
// window that applies to its model. It scores accounts exactly as Smart
// Routing's balanced routing does (smartrouting.AccountScore), for accounts
// on this computer and on a worker server alike. It reads no login or token:
// only the usage readings the accounts' CLIs already report.
package accountusage

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

const (
	// Code is the stable error code of a start refused for an account with
	// no usage left.
	Code = "AGENT_ACCOUNT_USAGE_EXHAUSTED"
	// OverrideField is the API body field that starts anyway.
	OverrideField = "allowExhaustedAccount"
	// OverrideFlag is the CLI flag that starts anyway.
	OverrideFlag = "--allow-exhausted-account"
)

// Candidate is an account a start could run on.
type Candidate struct {
	ID      string
	Name    string
	Default bool
	// Limits is the account's latest usage reading; nil or stale is unknown.
	Limits *domain.AgentAccountLimits
	// LiveWorkers counts the workers already running on the account, plus
	// starts whose usage reading has not caught up.
	LiveWorkers int
	// Plan is the plan name the provider reports ("pro", "max"); empty when
	// unknown. A larger plan weighs more.
	Plan string
}

// Option is a scored candidate.
type Option struct {
	AccountID        string     `json:"accountId"`
	AccountName      string     `json:"accountName,omitempty"`
	Default          bool       `json:"default,omitempty"`
	Window           string     `json:"window,omitempty"`
	ResetsAt         *time.Time `json:"resetsAt,omitempty"`
	RemainingPercent *float64   `json:"remainingPercent,omitempty"`
	LiveWorkers      int        `json:"liveWorkers"`
	Weight           float64    `json:"-"`
	// Reserve marks an account with usage left whose tightest window is
	// nearly empty: it is picked only when no other has more room.
	Reserve bool `json:"-"`
}

// Exhausted reports an option with no usage left for the model. Unknown usage
// is never exhausted.
func (o Option) Exhausted() bool { return o.Weight <= 0 }

// Label names the account for people: its name, else its id.
func (o Option) Label() string {
	if strings.TrimSpace(o.AccountName) != "" {
		return o.AccountName
	}
	return o.AccountID
}

// Rank scores candidates and orders them best first, as Smart Routing orders
// local accounts (smartrouting.CompareUsage): every account with more room
// before one held in reserve, then the higher weight; then the default, then
// the order given. An exhausted account stays in the list, last.
func Rank(harness domain.AgentHarness, model string, candidates []Candidate, now time.Time) []Option {
	out := make([]Option, 0, len(candidates))
	for _, c := range candidates {
		usage := smartrouting.AccountScore(harness, model, smartrouting.RoutingAccount{
			ID: c.ID, Name: c.Name, Limits: c.Limits, LiveWorkers: c.LiveWorkers, Plan: c.Plan,
		}, now)
		out = append(out, Option{
			AccountID: c.ID, AccountName: c.Name, Default: c.Default, Window: usage.Window,
			ResetsAt: usage.ResetsAt, RemainingPercent: usage.RemainingPercent, LiveWorkers: c.LiveWorkers, Weight: usage.Weight,
			Reserve: usage.Reserve,
		})
	}
	slices.SortStableFunc(out, func(a, b Option) int {
		// Used up last; then Smart Routing's own order (an account held in
		// reserve after every one with more room, then the higher weight).
		switch {
		case a.Exhausted() && !b.Exhausted():
			return 1
		case b.Exhausted() && !a.Exhausted():
			return -1
		}
		if c := smartrouting.CompareUsage(
			domain.RouteCandidateUsage{Weight: a.Weight, Reserve: a.Reserve},
			domain.RouteCandidateUsage{Weight: b.Weight, Reserve: b.Reserve},
		); c != 0 {
			return c
		}
		switch {
		case a.Default && !b.Default:
			return -1
		case b.Default && !a.Default:
			return 1
		}
		return 0
	})
	return out
}

// Best is the account a start with none chosen runs on: the best ranked one
// with usage left. ok is false when every candidate is used up, or there is
// none.
func Best(ranked []Option) (Option, bool) {
	if len(ranked) == 0 || ranked[0].Exhausted() {
		return Option{}, false
	}
	return ranked[0], true
}

// Exhausted is a start on an account with no usage left in a window that
// applies to the model.
type Exhausted struct {
	Harness domain.AgentHarness
	Model   string
	// Server is the worker server the accounts are on; empty for this
	// computer.
	Server  string
	Account Option
	// Alternatives have usage left (or unknown usage), best first.
	Alternatives []Option
	// AllExhausted is set when no account of the agent has usage left.
	AllExhausted bool
	// EarliestReset is the used-up account that resets first, when any
	// reports when.
	EarliestReset *Option
}

// Check reports the start of harness and model on chosenID as exhausted, or
// nil when the account has usage left, its usage is unknown or stale, or it is
// not among candidates.
func Check(harness domain.AgentHarness, model, server, chosenID string, candidates []Candidate, now time.Time) *Exhausted {
	ranked := Rank(harness, model, candidates, now)
	return CheckRanked(harness, model, server, chosenID, ranked)
}

// CheckRanked is Check on options Rank already ordered.
func CheckRanked(harness domain.AgentHarness, model, server, chosenID string, ranked []Option) *Exhausted {
	i := slices.IndexFunc(ranked, func(o Option) bool { return o.AccountID == chosenID })
	if i < 0 || !ranked[i].Exhausted() {
		return nil
	}
	out := &Exhausted{Harness: harness, Model: strings.TrimSpace(model), Server: server, Account: ranked[i]}
	for _, o := range ranked {
		if o.AccountID == chosenID {
			continue
		}
		if !o.Exhausted() {
			out.Alternatives = append(out.Alternatives, o)
		}
	}
	out.AllExhausted = len(out.Alternatives) == 0
	for _, o := range ranked {
		if !o.Exhausted() || o.ResetsAt == nil {
			continue
		}
		if out.EarliestReset == nil || o.ResetsAt.Before(*out.EarliestReset.ResetsAt) {
			earliest := o
			out.EarliestReset = &earliest
		}
	}
	return out
}

// resetTime is a reset as people read it: this computer's local time with
// its zone, as Smart Routing prints resets. Details keep the exact UTC time.
func resetTime(t time.Time) string {
	return t.Local().Format("Mon Jan 2 15:04 MST")
}

// AgentLabel names an agent's accounts for people ("Codex", "Claude Code").
func AgentLabel(harness domain.AgentHarness) string {
	switch harness {
	case domain.HarnessCodex:
		return "Codex"
	case domain.HarnessClaudeCode:
		return "Claude Code"
	case domain.HarnessUnreal:
		return "Unreal Agent"
	}
	if s := strings.TrimSpace(string(harness)); s != "" {
		return strings.ToUpper(s[:1]) + s[1:]
	}
	return "agent"
}

// Message is the refusal people and agents read. It names the account, when
// it resets, and what to do instead.
func (e *Exhausted) Message() string {
	where := ""
	if e.Server != "" {
		where = " on server " + e.Server
	}
	if e.AllExhausted {
		msg := "Every " + AgentLabel(e.Harness) + " account" + where + " is out of usage"
		if e.Model != "" {
			msg += " for " + e.Model
		}
		if r := e.EarliestReset; r != nil {
			msg += fmt.Sprintf("; the earliest reset is %s (%s)", resetTime(*r.ResetsAt), r.Label())
		}
		return msg + ". Start anyway with " + OverrideFlag + ", or wait for the reset."
	}
	msg := "Account " + e.Account.Label() + where + " has no usage left"
	if e.Account.Window != "" {
		msg += " in its " + e.Account.Window
	}
	if e.Account.ResetsAt != nil {
		msg += " (resets " + resetTime(*e.Account.ResetsAt) + ")"
	}
	alt := e.Alternatives[0]
	room := "usage unknown"
	if alt.RemainingPercent != nil {
		room = fmt.Sprintf("%.0f%% left", *alt.RemainingPercent)
	}
	return msg + fmt.Sprintf(". Start on another account with --account %s (%s, %s), or start anyway with %s.", alt.AccountID, alt.Label(), room, OverrideFlag)
}

// Details are the error's machine-readable fields.
func (e *Exhausted) Details() map[string]any {
	details := map[string]any{
		"harness":      e.Harness,
		"agent":        AgentLabel(e.Harness),
		"account":      e.Account,
		"alternatives": append([]Option{}, e.Alternatives...),
		"allExhausted": e.AllExhausted,
		"override":     OverrideField,
		"overrideFlag": OverrideFlag,
	}
	if e.Model != "" {
		details["model"] = e.Model
	}
	if e.Server != "" {
		details["server"] = e.Server
	}
	if r := e.EarliestReset; r != nil {
		details["earliestResetAt"] = r.ResetsAt.UTC()
		details["earliestResetAccount"] = r
	}
	return details
}

// Error is the refusal of the start, before anything starts.
func (e *Exhausted) Error() error {
	return apierr.Conflict(Code, e.Message(), e.Details())
}
