package daemon

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type fakeDelegatedHandoff struct {
	placed map[domain.SessionID]bool
	err    error
}

func (f fakeDelegatedHandoff) DelegatedAccountHandoff(_ context.Context, id domain.SessionID) (on, set bool, err error) {
	on, set = f.placed[id]
	return on, set, f.err
}

func (f fakeDelegatedHandoff) AnyLiveDelegatedAccountHandoff(context.Context) (bool, error) {
	for _, on := range f.placed {
		if on {
			return true, f.err
		}
	}
	return false, f.err
}

// A placed worker follows its controller's setting, on or off; every other
// session follows this server's own. A setting that cannot be read moves
// nothing.
func TestAccountHandoffPolicy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		server bool
		placed map[domain.SessionID]bool
		err    error
		want   bool
		any    bool
	}{
		{name: "server off, not placed", want: false, any: false},
		{name: "server on, not placed", server: true, want: true, any: true},
		{name: "controller off wins over server on", server: true, placed: map[domain.SessionID]bool{"w1": false}, want: false, any: true},
		{name: "controller on, server off", placed: map[domain.SessionID]bool{"w1": true}, want: true, any: true},
		{name: "another session placed with on", placed: map[domain.SessionID]bool{"w2": true}, want: false, any: true},
		{name: "unreadable", server: true, err: errors.New("disk"), want: false, any: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := accountHandoffPolicy{
				global: func(context.Context) bool { return tc.server },
				store:  fakeDelegatedHandoff{placed: tc.placed, err: tc.err},
				log:    slog.New(slog.DiscardHandler),
			}
			ctx := context.Background()
			if got := p.Enabled(ctx, "w1"); got != tc.want {
				t.Fatalf("Enabled = %v, want %v", got, tc.want)
			}
			if got := p.AnyEnabled(ctx); got != tc.any {
				t.Fatalf("AnyEnabled = %v, want %v", got, tc.any)
			}
		})
	}
}
