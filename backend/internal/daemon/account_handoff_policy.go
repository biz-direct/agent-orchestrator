package daemon

import (
	"context"
	"log/slog"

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
}

// Enabled implements chatsvc.AccountHandoffSetting. A setting that cannot be
// read does not move the session.
func (p accountHandoffPolicy) Enabled(ctx context.Context, id domain.SessionID) bool {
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

// AnyEnabled implements chatsvc.AccountHandoffSetting.
func (p accountHandoffPolicy) AnyEnabled(ctx context.Context) bool {
	if p.global(ctx) {
		return true
	}
	on, err := p.store.AnyLiveDelegatedAccountHandoff(ctx)
	if err != nil {
		p.log.Warn("account handoff: could not read the placing computers' settings", "err", err)
	}
	return on
}
