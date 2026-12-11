package lifecycle

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionguard"
)

const (
	// parkedWakeBackoffBase is the wait after a parked worker's first failed
	// wake; each further failure doubles it, up to parkedWakeBackoffMax.
	parkedWakeBackoffBase = 30 * time.Second
	parkedWakeBackoffMax  = 30 * time.Minute
	// wokenNudgeMemory is how long a nudge a wake delivered is remembered, so
	// the next observation that sends it again records it instead.
	wokenNudgeMemory = time.Hour
)

// parkedWakes wakes parked workers for nudges in the background, one wake per
// session at a time, so an SCM poll or a notice sweep never waits on an agent
// starting. The nudge that starts a wake travels with it. Its caller sees it
// suppressed, not sent, and retries it on its next observation: by then the
// wake has delivered it, and the retry is answered as sent from memory, so it
// is recorded once and never pasted twice. A failed wake (the session shows
// it) is retried no sooner than an exponential backoff allows.
type parkedWakes struct {
	sessions ParkedSessions
	clock    func() time.Time
	wg       sync.WaitGroup

	mu    sync.Mutex
	state map[domain.SessionID]*parkedWakeState
}

type parkedWakeState struct {
	inFlight bool
	failures int
	nextAt   time.Time
	// delivered maps a delivered nudge (text and client id) to when the wake
	// delivered it.
	delivered map[[sha256.Size]byte]time.Time
}

var _ sessionguard.ParkedWaker = (*parkedWakes)(nil)

func newParkedWakes(sessions ParkedSessions, clock func() time.Time) *parkedWakes {
	return &parkedWakes{sessions: sessions, clock: clock, state: map[domain.SessionID]*parkedWakeState{}}
}

type wakeKeyCtx struct{}

// withWakeKey names the nudge ctx carries by an id that stays the same across
// observations, such as a dedup key and signature or a review run's notice
// id. A nudge's text can change between passes (a comment count, a log
// tail), so the memory of what a wake delivered must not key on it.
func withWakeKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, wakeKeyCtx{}, key)
}

func wokenNudgeKey(ctx context.Context, msg string) [sha256.Size]byte {
	if key, _ := ctx.Value(wakeKeyCtx{}).(string); key != "" {
		return sha256.Sum256([]byte("key\x00" + key))
	}
	return sha256.Sum256([]byte("text\x00" + ports.ClientMessageIDFromContext(ctx) + "\x00" + msg))
}

func parkedWakeBackoff(failures int) time.Duration {
	delay := parkedWakeBackoffBase
	for i := 1; i < failures && delay < parkedWakeBackoffMax; i++ {
		delay *= 2
	}
	return min(delay, parkedWakeBackoffMax)
}

func (p *parkedWakes) stateLocked(id domain.SessionID) *parkedWakeState {
	st := p.state[id]
	if st == nil {
		st = &parkedWakeState{delivered: map[[sha256.Size]byte]time.Time{}}
		p.state[id] = st
	}
	return st
}

// takeDelivered reports, and forgets, a nudge a wake already delivered.
func (p *parkedWakes) takeDelivered(id domain.SessionID, key [sha256.Size]byte, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.state[id]
	if st == nil {
		return false
	}
	for k, at := range st.delivered {
		if now.Sub(at) > wokenNudgeMemory {
			delete(st.delivered, k)
		}
	}
	if _, ok := st.delivered[key]; ok {
		delete(st.delivered, key)
		return true
	}
	return false
}

// WakeParkedForNudge answers the session guard: Sent for a nudge an earlier
// wake delivered, sessionguard.ErrWakePending while a wake runs or backs off
// (starting one when none does), and not handled for a session that is not
// parked.
func (p *parkedWakes) WakeParkedForNudge(ctx context.Context, id domain.SessionID, msg string) (bool, error) {
	key := wokenNudgeKey(ctx, msg)
	now := p.clock()
	if p.takeDelivered(id, key, now) {
		return true, nil
	}
	p.mu.Lock()
	inFlight := p.state[id] != nil && p.state[id].inFlight
	p.mu.Unlock()
	if inFlight {
		return true, sessionguard.ErrWakePending
	}
	parked, err := p.sessions.IsParked(ctx, id)
	if err != nil || !parked {
		return false, err
	}
	p.mu.Lock()
	st := p.stateLocked(id)
	if st.inFlight || now.Before(st.nextAt) {
		p.mu.Unlock()
		return true, sessionguard.ErrWakePending
	}
	st.inFlight = true
	p.mu.Unlock()

	// The wake outlives the poll or sweep that asked for it; Session Manager
	// gives it its own budget. The client message id on ctx travels with it.
	wakeCtx := context.WithoutCancel(ctx)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		handled, err := p.sessions.WakeParkedForNudge(wakeCtx, id, msg)
		p.finish(id, key, handled, err)
	}()
	return true, sessionguard.ErrWakePending
}

func (p *parkedWakes) finish(id domain.SessionID, key [sha256.Size]byte, handled bool, err error) {
	now := p.clock()
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.stateLocked(id)
	st.inFlight = false
	switch {
	case !handled:
		// No longer parked (woken another way, or ended): nothing to remember.
		if err != nil {
			slog.Default().Warn("lifecycle: read parked state for a nudge wake", "session", id, "err", err)
		}
	case err == nil || errors.Is(err, ports.ErrDeliveryUnconfirmed):
		// An unconfirmed delivery reached the woken agent: count it as sent.
		st.failures, st.nextAt = 0, time.Time{}
		st.delivered[key] = now
	default:
		st.failures++
		st.nextAt = now.Add(parkedWakeBackoff(st.failures))
		slog.Default().Warn("lifecycle: nudge could not wake a parked worker; retrying after backoff",
			"session", id, "failures", st.failures, "retryAt", st.nextAt, "err", err)
	}
}

// wait blocks until every running wake has finished. Tests use it.
func (p *parkedWakes) wait() { p.wg.Wait() }
