package sessionguard

import (
	"context"
	"errors"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type fakeWaker struct {
	handled bool
	err     error
	got     []string
}

func (w *fakeWaker) WakeParkedForNudge(_ context.Context, _ domain.SessionID, msg string) (bool, error) {
	w.got = append(w.got, msg)
	return w.handled, w.err
}

func TestGuard_ParkedSessionIsHandedToTheWaker(t *testing.T) {
	errWake := errors.New("could not resume")
	for _, tc := range []struct {
		name    string
		waker   fakeWaker
		want    Outcome
		wantErr error
		paned   int
	}{
		{name: "woken and delivered", waker: fakeWaker{handled: true}, want: Sent},
		// The woken agent got the message; counting it as sent keeps the
		// caller's retry from delivering it twice.
		{name: "delivery unconfirmed", waker: fakeWaker{handled: true, err: ports.ErrDeliveryUnconfirmed}, want: Sent},
		// A wake started or running in the background: nothing written now,
		// no error, and the caller retries.
		{name: "wake pending", waker: fakeWaker{handled: true, err: ErrWakePending}, want: SuppressedWakePending},
		{name: "wake failed", waker: fakeWaker{handled: true, err: errWake}, want: SuppressedWakeFailed, wantErr: errWake},
		// An unreadable parked state fails closed: nothing is written.
		{name: "parked state unreadable", waker: fakeWaker{err: errWake}, want: SuppressedUnknown, wantErr: errWake},
		// Not parked: the ordinary policy decides, and an exited agent is
		// still refused.
		{name: "exited and not parked", waker: fakeWaker{}, want: SuppressedExited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgr := &fakeMessenger{}
			g := New(&fakeStore{rec: record(domain.ActivityExited, false), ok: true}, msgr, nil)
			// A closed lease proves the hand-off runs before admission: a
			// terminal wake waits for leases to drain.
			handedOff := tc.waker.handled || tc.waker.err != nil
			g.SetInputLease(fixedInputLease(!handedOff))
			waker := tc.waker
			g.SetParkedWaker(&waker)
			got, err := g.Nudge(context.Background(), "s1", "CI failed")
			if got != tc.want || (tc.wantErr == nil) != (err == nil) || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
				t.Fatalf("Nudge = %s, %v; want %s, %v", got, err, tc.want, tc.wantErr)
			}
			if len(waker.got) != 1 || len(msgr.sent) != tc.paned {
				t.Fatalf("waker got %q, pane got %q", waker.got, msgr.sent)
			}
		})
	}
}

func TestGuard_LiveSessionIsWrittenWhenTheWakerDeclines(t *testing.T) {
	msgr := &fakeMessenger{}
	g := New(&fakeStore{rec: record(domain.ActivityIdle, false), ok: true}, msgr, nil)
	g.SetParkedWaker(&fakeWaker{})
	if got, err := g.Nudge(context.Background(), "s1", "CI failed"); err != nil || got != Sent || len(msgr.sent) != 1 {
		t.Fatalf("Nudge = %s, %v; pane got %q", got, err, msgr.sent)
	}
}
