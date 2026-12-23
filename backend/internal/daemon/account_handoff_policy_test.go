package daemon

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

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
			p := newAccountHandoffPolicy(func(context.Context) bool { return tc.server }, fakeDelegatedHandoff{placed: tc.placed, err: tc.err}, slog.New(slog.DiscardHandler))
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

type countingDelegatedHandoff struct {
	fakeDelegatedHandoff
	anyReads int
}

func (c *countingDelegatedHandoff) AnyLiveDelegatedAccountHandoff(ctx context.Context) (bool, error) {
	c.anyReads++
	return c.fakeDelegatedHandoff.AnyLiveDelegatedAccountHandoff(ctx)
}

// AnyEnabled, asked every second, reads the placed workers' settings at most
// every few seconds and again after a setting is stored. A session's own
// check is never cached, so a controller's off takes effect at once.
func TestAnyEnabledIsCachedButAnOffTakesEffectAtOnce(t *testing.T) {
	store := &countingDelegatedHandoff{fakeDelegatedHandoff: fakeDelegatedHandoff{placed: map[domain.SessionID]bool{"w1": true}}}
	p := newAccountHandoffPolicy(func(context.Context) bool { return false }, store, slog.New(slog.DiscardHandler))
	now := time.Unix(0, 0)
	p.now = func() time.Time { return now }
	ctx := context.Background()
	for range 3 {
		if !p.AnyEnabled(ctx) {
			t.Fatal("AnyEnabled = false with a placed worker on")
		}
	}
	if store.anyReads != 1 {
		t.Fatalf("reads = %d, want one within the cache time", store.anyReads)
	}

	store.placed["w1"] = false
	if p.Enabled(ctx, "w1") {
		t.Fatal("the session's own off did not take effect at once")
	}
	p.Invalidate()
	if p.AnyEnabled(ctx) || store.anyReads != 2 {
		t.Fatalf("after a stored setting: reads %d; want a fresh read showing none on", store.anyReads)
	}
	store.placed["w1"] = true
	now = now.Add(anyEnabledFor)
	if !p.AnyEnabled(ctx) || store.anyReads != 3 {
		t.Fatalf("after the cache time: reads %d; want a fresh read", store.anyReads)
	}
}
