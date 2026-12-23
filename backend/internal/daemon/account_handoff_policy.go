package daemon

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// delegatedHandoffStore reads the handoff setting a placing controller sent.
type delegatedHandoffStore interface {
	DelegatedAccountHandoff(context.Context, domain.SessionID) (on, set bool, err error)
	AnyLiveDelegatedAccountHandoff(context.Context) (bool, error)
}

// accountHandoffPolicy is the usage-limit handoff setting per session: a
// worker another computer placed here follows that computer's setting, on or
// off, and every other session follows this computer's own.
type accountHandoffPolicy struct {
	global func(context.Context) bool
	store  delegatedHandoffStore
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	anyAt   time.Time
	anyOn   bool
	anyRead bool
}

// anyEnabledFor is how long AnyEnabled reuses its read of the placed workers'
// settings, which the handoff loop asks every second.
const anyEnabledFor = 5 * time.Second

func newAccountHandoffPolicy(global func(context.Context) bool, store delegatedHandoffStore, log *slog.Logger) *accountHandoffPolicy {
	return &accountHandoffPolicy{global: global, store: store, log: log, now: time.Now}
}

// Invalidate makes the next AnyEnabled read the stored settings again.
func (p *accountHandoffPolicy) Invalidate() {
	p.mu.Lock()
	p.anyRead = false
	p.mu.Unlock()
}

// Enabled implements chatsvc.AccountHandoffSetting. A setting that cannot be
// read does not move the session.
func (p *accountHandoffPolicy) Enabled(ctx context.Context, id domain.SessionID) bool {
	on, set, err := p.store.DelegatedAccountHandoff(ctx, id)
	if err != nil {
		p.log.Warn("account handoff: could not read the placing computer's setting", "session", id, "err", err)
		return false
	}
	if set {
		return on
	}
	return p.global(ctx)
}

// AnyEnabled implements chatsvc.AccountHandoffSetting. The placed workers'
// settings are read at most every anyEnabledFor, and again after Invalidate;
// Enabled still reads each session's own, so an off takes effect at once.
func (p *accountHandoffPolicy) AnyEnabled(ctx context.Context) bool {
	if p.global(ctx) {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if p.anyRead && now.Sub(p.anyAt) < anyEnabledFor {
		return p.anyOn
	}
	on, err := p.store.AnyLiveDelegatedAccountHandoff(ctx)
	if err != nil {
		p.log.Warn("account handoff: could not read the placing computers' settings", "err", err)
		return on
	}
	p.anyOn, p.anyAt, p.anyRead = on, now, true
	return on
}
