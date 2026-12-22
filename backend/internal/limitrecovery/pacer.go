package limitrecovery

import (
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Pacer spaces automatic starts on one account by Stagger: the continues of
// workers resumed after a usage limit and the queued starts that waited for
// an account with room share it, so they never all land on an account at its
// reset. Resumed workers go first: the recovery holds an account it still has
// a due worker for, and a queued start waits while it is held. Safe for
// concurrent use.
type Pacer struct {
	mu   sync.Mutex
	last map[string]time.Time
	held map[string]time.Time
}

// NewPacer builds an empty pacer.
func NewPacer() *Pacer {
	return &Pacer{last: map[string]time.Time{}, held: map[string]time.Time{}}
}

// NextFor is when account may take its next automatic start; at or before
// now means at once. held says a resumed worker keeps it until then.
func (p *Pacer) NextFor(account string, resumed bool, now time.Time) time.Time {
	if p == nil || account == "" {
		return now
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	next := now
	if last, ok := p.last[account]; ok && now.Sub(last) < Stagger {
		next = last.Add(Stagger)
	}
	if !resumed {
		if until, ok := p.held[account]; ok && now.Before(until) && until.After(next) {
			next = until
		}
	}
	return next
}

// Started records an automatic start on account at now.
func (p *Pacer) Started(account string, now time.Time) {
	if p == nil || account == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last[account] = now
	if until, ok := p.held[account]; ok && !now.Before(until) {
		delete(p.held, account)
	}
}

// Hold keeps account for resumed workers until until: queued starts wait.
func (p *Pacer) Hold(account string, until time.Time) {
	if p == nil || account == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if until.After(p.held[account]) {
		p.held[account] = until
	}
}

// ContinueAccount is the account w's session continues on: its move's target
// once it moved, else its own.
func ContinueAccount(w domain.LimitWait) string {
	if w.MovedAt != nil && w.TargetAccountID != "" {
		return w.TargetAccountID
	}
	return w.AccountID
}

// ResumeDue reports a wait whose continue is due now: it waits and its
// resume time has come.
func ResumeDue(w domain.LimitWait, now time.Time) bool {
	return w.Phase == domain.LimitWaitWaiting && w.ResumeAt != nil && !now.Before(*w.ResumeAt)
}
