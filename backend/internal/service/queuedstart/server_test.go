package queuedstart

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	rules "github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
)

// fakeServer is a server that answers a request id it has seen with the
// worker it made, as a real one does.
type fakeServer struct {
	made map[string]domain.SessionID
	// start decides each fresh start; nil makes the worker and answers.
	start func(q domain.QueuedStart, record func(string, string, []byte) error) (domain.SessionID, error)
	// lookup is nil for a server that cannot be asked.
	lookup    *ServerLookup
	lookupErr error
	resendErr error
	// handling is a request the server holds before its row exists; ended
	// is one whose start failed there after the row was made.
	handling map[string]bool
	ended    map[string]bool
	// hang records the request, then answers only when the call ends.
	hang    bool
	hanging chan struct{}
	starts  int
	resends int
	lookups int
}

type serverStarter struct {
	*fakeStarter
	server *fakeServer
}

func (s serverStarter) StartOnServer(ctx context.Context, q domain.QueuedStart, _ []byte, record func(string, string, []byte) error, _ func() error) (domain.SessionID, error) {
	s.server.starts++
	if s.server.hang {
		if err := record("host-a", "hid-a", []byte(`{}`)); err != nil {
			return "", err
		}
		s.server.hanging <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}
	if s.server.start != nil {
		return s.server.start(q, record)
	}
	if err := record("host-a", "hid-a", []byte(`{"clientRequestId":"`+q.StartRequestID()+`"}`)); err != nil {
		return "", err
	}
	return s.server.make(q.StartRequestID()), nil
}

func (s serverStarter) ResendOnServer(_ context.Context, q domain.QueuedStart, _ []byte) (domain.SessionID, error) {
	s.server.resends++
	if s.server.resendErr != nil {
		return "", s.server.resendErr
	}
	return s.server.make(q.StartRequestID()), nil
}

func (s serverStarter) LookupOnServer(_ context.Context, q domain.QueuedStart) (ServerLookup, error) {
	s.server.lookups++
	if s.server.lookupErr != nil {
		return ServerLookup{}, s.server.lookupErr
	}
	if s.server.lookup == nil {
		return ServerLookup{}, nil
	}
	out := *s.server.lookup
	if id, ok := s.server.made[q.StartRequestID()]; ok {
		out.Exists, out.Committed, out.Session = true, true, id
	}
	if s.server.ended[q.StartRequestID()] {
		out.Exists, out.Ended = true, true
	}
	out.InProgress = s.server.handling[q.StartRequestID()]
	return out, nil
}

func (f *fakeServer) make(requestID string) domain.SessionID {
	if id, ok := f.made[requestID]; ok {
		return id
	}
	id := domain.SessionID("host-a-proj-" + string(rune('1'+len(f.made))))
	f.made[requestID] = id
	return id
}

func newServerHarness(t *testing.T) (*harness, *fakeServer) {
	t.Helper()
	h := newHarness(t)
	server := &fakeServer{made: map[string]domain.SessionID{}}
	h.svc.SetStarter(serverStarter{fakeStarter: h.starter, server: server})
	return h, server
}

func (h *harness) queueOnServer(t *testing.T, server string, named bool, resetsAt *time.Time) domain.QueuedStart {
	t.Helper()
	q, err := h.svc.Queue(context.Background(), QueueInput{
		Start:   domain.QueuedStart{ProjectID: "proj", Kind: domain.QueuedStartSpawn, DisplayName: "fix", Server: server, ServerNamed: named},
		Request: []byte(`{"prompt":"x"}`), ServerUsedUp: true, ResetsAt: resetsAt,
	})
	if err != nil {
		t.Fatalf("Queue: %v", err)
	}
	return q
}

// lostReply makes the worker, then loses the answer on the way back.
func (f *fakeServer) lostReply(q domain.QueuedStart, record func(string, string, []byte) error) (domain.SessionID, error) {
	if err := record("host-a", "hid-a", []byte(`{"clientRequestId":"`+q.StartRequestID()+`"}`)); err != nil {
		return "", err
	}
	f.make(q.StartRequestID())
	return "", &rules.ServerAttemptError{Outcome: rules.ServerUnknown, Server: "host-a", Reason: rules.NoAnswer("host-a"), Err: errors.New("connection reset")}
}

func TestAServerStartIsQueuedWithTheResetItsServerNamed(t *testing.T) {
	h, _ := newServerHarness(t)
	reset := h.now.Add(3 * time.Hour)
	q := h.queueOnServer(t, "host-a", true, &reset)
	if q.Server != "host-a" || !q.ServerNamed || q.ResetsAt == nil || !q.ResetsAt.Equal(reset) || q.State != domain.QueuedStartQueued {
		t.Fatalf("queued = %+v", q)
	}
	if _, err := h.svc.Queue(context.Background(), QueueInput{Start: domain.QueuedStart{ProjectID: "proj", Server: "host-a"}, Request: []byte(`{}`)}); apiCode(err) != "QUEUED_START_NOT_USED_UP" {
		t.Fatalf("a start not refused as used up = %v", err)
	}
}

// P1: a reply lost after the server made the worker keeps the same request
// id and server until that server says; no second server is tried, even with
// a pool that has another free one, and the try is not counted.
func TestALostReplyStaysOnItsServerUntilItAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lookup *ServerLookup
	}{
		{name: "a server that can be asked is asked", lookup: &ServerLookup{Supported: true}},
		{name: "an older server is sent the same request again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, server := newServerHarness(t)
			server.start = server.lostReply
			q := h.queueOnServer(t, workerhostPool, false, nil)
			h.sweepAt(t, q.NextCheckAt)
			waiting := h.store.row(t, q.ID)
			if waiting.State != domain.QueuedStartQueued || waiting.SentTo == nil || waiting.SentTo.Host != "host-a" || waiting.StartTries != 0 {
				t.Fatalf("after a lost reply = %+v", waiting)
			}
			server.lookup = tc.lookup
			h.sweepAt(t, waiting.NextCheckAt)
			done := h.store.row(t, q.ID)
			if done.State != domain.QueuedStartStarted || done.SessionID != server.made[q.StartRequestID()] {
				t.Fatalf("after the server came back = %+v (made %v)", done, server.made)
			}
			if server.starts != 1 || len(server.made) != 1 {
				t.Fatalf("starts %d, workers %d: want one start and one worker", server.starts, len(server.made))
			}
			if tc.lookup == nil && server.resends != 1 {
				t.Fatalf("an older server is sent the request again once: %d", server.resends)
			}
			if tc.lookup != nil && server.resends != 0 {
				t.Fatalf("a server that can be asked is not sent it again: %d", server.resends)
			}
		})
	}
}

// P2 and Q5: an unreachable or full server waits without counting a try;
// only a real refusal counts.
func TestAServerThatCannotTakeTheStartNowDoesNotUseUpTries(t *testing.T) {
	h, server := newServerHarness(t)
	server.start = func(domain.QueuedStart, func(string, string, []byte) error) (domain.SessionID, error) {
		return "", &rules.ServerAttemptError{Outcome: rules.ServerWait, Server: "host-a", Reason: "it waits for server host-a: it cannot be reached right now"}
	}
	q := h.queueOnServer(t, "host-a", true, nil)
	at := q.NextCheckAt
	for range 5 {
		h.sweepAt(t, at)
		at = h.store.row(t, q.ID).NextCheckAt
	}
	waiting := h.store.row(t, q.ID)
	if waiting.State != domain.QueuedStartQueued || waiting.StartTries != 0 || waiting.SentTo != nil || !strings.Contains(waiting.Reason, "cannot be reached") {
		t.Fatalf("after five unreachable looks = %+v", waiting)
	}
	server.start = func(domain.QueuedStart, func(string, string, []byte) error) (domain.SessionID, error) {
		return "", &rules.ServerAttemptError{Outcome: rules.ServerRefused, Server: "host-a", Reason: "the branch is not pushed"}
	}
	h.sweepAt(t, at)
	if failed := h.store.row(t, q.ID); failed.State != domain.QueuedStartFailed || failed.Reason != "the branch is not pushed" {
		t.Fatalf("a real refusal ends it = %+v", failed)
	}
}

// Q1: a server that holds another or an unfinished start under the id is
// held as uncertain, never answered with a new id.
func TestAnUncertainAnswerIsHeldUnderTheSameRequest(t *testing.T) {
	h, server := newServerHarness(t)
	server.start = func(q domain.QueuedStart, record func(string, string, []byte) error) (domain.SessionID, error) {
		_ = record("host-a", "hid-a", []byte(`{}`))
		return "", &rules.ServerAttemptError{Outcome: rules.ServerUncertain, Server: "host-a", Reason: rules.MayBeRunning("host-a")}
	}
	q := h.queueOnServer(t, "host-a", true, nil)
	h.sweepAt(t, q.NextCheckAt)
	held := h.store.row(t, q.ID)
	if held.State != domain.QueuedStartQueued || held.SentTo == nil || held.StartTries != 0 || held.StartRequestID() != q.StartRequestID() || !strings.Contains(held.Reason, "may already be running") {
		t.Fatalf("held = %+v", held)
	}
}

// A server that can be asked and made nothing under the request is sent the
// same request again, there and only there: the start is not placed again.
func TestAServerThatMadeNothingIsSentTheSameRequestAgain(t *testing.T) {
	h, server := newServerHarness(t)
	server.start = func(q domain.QueuedStart, record func(string, string, []byte) error) (domain.SessionID, error) {
		_ = record("host-a", "hid-a", []byte(`{}`))
		return "", &rules.ServerAttemptError{Outcome: rules.ServerUnknown, Server: "host-a", Reason: rules.NoAnswer("host-a")}
	}
	q := h.queueOnServer(t, workerhostPool, false, nil)
	h.sweepAt(t, q.NextCheckAt)
	server.lookup = &ServerLookup{Supported: true}
	server.start = nil
	h.sweepAt(t, h.store.row(t, q.ID).NextCheckAt)
	if done := h.store.row(t, q.ID); done.State != domain.QueuedStartStarted || server.starts != 1 || server.resends != 1 || len(server.made) != 1 {
		t.Fatalf("after the server said it made nothing = %+v, starts %d, resends %d, workers %d", done, server.starts, server.resends, len(server.made))
	}
}

// Q4: a request may be taken as never made, or sent again, only while the
// server must still remember its id.
func TestASentRequestIsNotTrustedPastWhatItsServerRemembers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lookup *ServerLookup
		after  time.Duration
	}{
		{name: "an older server past a day", after: 25 * time.Hour},
		{name: "a server keeping ended sessions two days, past them", lookup: &ServerLookup{Supported: true, RetentionDays: 2}, after: 49 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, server := newServerHarness(t)
			server.start = func(q domain.QueuedStart, record func(string, string, []byte) error) (domain.SessionID, error) {
				_ = record("host-a", "hid-a", []byte(`{}`))
				return "", &rules.ServerAttemptError{Outcome: rules.ServerUnknown, Server: "host-a", Reason: rules.NoAnswer("host-a")}
			}
			server.resendErr = &rules.ServerAttemptError{Outcome: rules.ServerUnknown, Server: "host-a", Reason: rules.NoAnswer("host-a")}
			q := h.queueOnServer(t, "host-a", true, nil)
			sentAt := q.NextCheckAt
			h.sweepAt(t, sentAt)
			server.lookup = tc.lookup
			h.sweepAt(t, sentAt.Add(tc.after))
			if done := h.store.row(t, q.ID); done.State != domain.QueuedStartFailed || !strings.Contains(done.Reason, "may already be running on server host-a") {
				t.Fatalf("past the window = %+v", done)
			}
			if server.starts != 1 {
				t.Fatalf("starts %d, want one", server.starts)
			}
		})
	}
}

// Q3: cancelling a start that may have reached its server stops re-sending,
// then asks the server.
func TestCancellingASentStartAsksItsServer(t *testing.T) {
	for _, tc := range []struct {
		name      string
		made      bool
		lookup    *ServerLookup
		lookupErr error
		age       time.Duration
		handling  bool
		ended     bool
		state     domain.QueuedStartState
		reason    string
	}{
		{name: "a worker that exists is adopted", made: true, lookup: &ServerLookup{Supported: true}, state: domain.QueuedStartStarted, reason: "it had already started on server host-a before it was cancelled"},
		{name: "a server that made nothing gives a clean cancel", lookup: &ServerLookup{Supported: true}, age: rules.MinCancelAge, state: domain.QueuedStartCancelled, reason: domain.QueuedStartCancelledByPerson},
		{name: "too soon after sending it may still be on its way", lookup: &ServerLookup{Supported: true}, age: time.Second, state: domain.QueuedStartCancelled, reason: "cancelled, but it may already be running on server host-a"},
		{name: "one the server still handles may still start", lookup: &ServerLookup{Supported: true}, handling: true, age: rules.MinCancelAge, state: domain.QueuedStartCancelled, reason: "cancelled, but it may already be running on server host-a"},
		{name: "one whose start failed there gives a clean cancel", lookup: &ServerLookup{Supported: true}, ended: true, state: domain.QueuedStartCancelled, reason: domain.QueuedStartCancelledByPerson},
		{name: "an unreachable server may still run it", lookupErr: &rules.ServerAttemptError{Outcome: rules.ServerWait, Server: "host-a", Reason: "unreachable"}, state: domain.QueuedStartCancelled, reason: "cancelled, but it may already be running on server host-a"},
		{name: "an older server may still run it", state: domain.QueuedStartCancelled, reason: "cancelled, but it may already be running on server host-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, server := newServerHarness(t)
			server.start = server.lostReply
			q := h.queueOnServer(t, "host-a", true, nil)
			h.sweepAt(t, q.NextCheckAt)
			if !tc.made {
				server.made = map[string]domain.SessionID{}
			}
			server.lookup, server.lookupErr = tc.lookup, tc.lookupErr
			server.handling = map[string]bool{q.StartRequestID(): tc.handling}
			server.ended = map[string]bool{q.StartRequestID(): tc.ended}
			h.now = h.now.Add(tc.age)
			got, err := h.svc.Cancel(context.Background(), q.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.State != tc.state || !strings.HasPrefix(got.Reason, tc.reason) {
				t.Fatalf("cancel = %s %q, want %s %q", got.State, got.Reason, tc.state, tc.reason)
			}
			h.sweepAt(t, h.now.Add(time.Hour))
			if server.starts != 1 || server.resends != 0 {
				t.Fatalf("after cancel: starts %d, resends %d", server.starts, server.resends)
			}
		})
	}
}

// Q6: a start sent to a server that is removed or paired again ends, and so
// does one a person named a removed server for; neither moves.
func TestAStartOfAServerRemovedOrPairedAgainEnds(t *testing.T) {
	h, server := newServerHarness(t)
	server.start = server.lostReply
	sent := h.queueOnServer(t, "host-a", false, nil)
	h.sweepAt(t, sent.NextCheckAt)
	named := h.queueOnServer(t, "host-a", true, nil)
	other := h.queueOnServer(t, "host-b", true, nil)

	h.svc.HostReset(context.Background(), "host-a", false)
	if got := h.store.row(t, sent.ID); got.State != domain.QueuedStartFailed || !strings.Contains(got.Reason, "paired again") || !strings.Contains(got.Reason, "may already be running") {
		t.Fatalf("sent start after a re-pair = %+v", got)
	}
	if got := h.store.row(t, named.ID); got.State != domain.QueuedStartQueued {
		t.Fatalf("a named start that was never sent waits through a re-pair: %+v", got)
	}
	h.svc.HostReset(context.Background(), "host-a", true)
	if got := h.store.row(t, named.ID); got.State != domain.QueuedStartFailed || !strings.Contains(got.Reason, "was removed") {
		t.Fatalf("named start after removal = %+v", got)
	}
	if got := h.store.row(t, other.ID); got.State != domain.QueuedStartQueued {
		t.Fatalf("another server's start = %+v", got)
	}
}

// Q7: expiry with an unknown outcome says it may be running there.
func TestASentStartThatExpiresSaysItMayBeRunning(t *testing.T) {
	h, server := newServerHarness(t)
	server.start = server.lostReply
	server.lookupErr = &rules.ServerAttemptError{Outcome: rules.ServerWait, Server: "host-a", Reason: "unreachable"}
	q := h.queueOnServer(t, "host-a", true, nil)
	h.sweepAt(t, q.NextCheckAt)
	h.sweepAt(t, q.ExpiresAt)
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartExpired || got.Reason != rules.ExpiredReason(got) || !strings.Contains(got.Reason, "may already be running on server host-a") {
		t.Fatalf("expired = %+v", got)
	}
}

// A restart in the middle of a server start asks the server on the next pass
// instead of starting again.
func TestARestartDuringAServerStartAsksTheServerNext(t *testing.T) {
	h, server := newServerHarness(t)
	q := h.queueOnServer(t, "host-a", true, nil)
	claimed := rules.Sent(rules.Claim(h.store.row(t, q.ID), h.now), "host-a", "hid-a", []byte(`{}`), h.now)
	if ok, _ := h.store.UpdateQueuedStart(context.Background(), claimed, claimed.Revision); !ok {
		t.Fatal("claim")
	}
	server.made[q.StartRequestID()] = "host-a-proj-1"
	server.lookup = &ServerLookup{Supported: true}
	h.sweepAt(t, h.now)
	h.sweepAt(t, h.now)
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartStarted || got.SessionID != "host-a-proj-1" || server.starts != 0 {
		t.Fatalf("after the restart = %+v, starts %d", got, server.starts)
	}
}

// Every account on the server used up again waits for the new reset.
func TestAServerStillUsedUpWaitsForItsNewReset(t *testing.T) {
	h, server := newServerHarness(t)
	reset := h.now.Add(5 * time.Hour)
	server.start = func(domain.QueuedStart, func(string, string, []byte) error) (domain.SessionID, error) {
		return "", &rules.ServerAttemptError{Outcome: rules.ServerUsedUp, Server: "host-a", ResetsAt: &reset}
	}
	q := h.queueOnServer(t, "host-a", true, nil)
	h.sweepAt(t, q.NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartQueued || got.ResetsAt == nil || !got.ResetsAt.Equal(reset) || got.StartTries != 0 {
		t.Fatalf("still used up = %+v", got)
	}
}

// K1: a request the server still handles before its row exists is waited
// for there; a free second server is never tried, and only one worker runs.
func TestARequestTheServerStillHandlesIsWaitedForThere(t *testing.T) {
	h, server := newServerHarness(t)
	server.start = func(q domain.QueuedStart, record func(string, string, []byte) error) (domain.SessionID, error) {
		_ = record("host-a", "hid-a", []byte(`{}`))
		server.handling = map[string]bool{q.StartRequestID(): true}
		return "", &rules.ServerAttemptError{Outcome: rules.ServerUnknown, Server: "host-a", Reason: rules.NoAnswer("host-a")}
	}
	server.lookup = &ServerLookup{Supported: true}
	q := h.queueOnServer(t, workerhostPool, false, nil)
	h.sweepAt(t, q.NextCheckAt)
	for range 3 {
		h.sweepAt(t, h.store.row(t, q.ID).NextCheckAt)
	}
	waiting := h.store.row(t, q.ID)
	if waiting.State != domain.QueuedStartQueued || waiting.SentTo == nil || waiting.StartTries != 0 || !strings.Contains(waiting.Reason, "still handling") {
		t.Fatalf("while the server handles it = %+v", waiting)
	}
	if server.starts != 1 || server.resends != 0 {
		t.Fatalf("starts %d, resends %d while the server handles it", server.starts, server.resends)
	}
	server.handling = nil
	server.made[q.StartRequestID()] = "host-a-proj-1"
	h.sweepAt(t, waiting.NextCheckAt)
	if done := h.store.row(t, q.ID); done.State != domain.QueuedStartStarted || done.SessionID != "host-a-proj-1" || server.starts != 1 {
		t.Fatalf("once it made it = %+v, starts %d", done, server.starts)
	}
}

// K2: a refusal that proves no worker forgets the send, on a first send to a
// named server as on a re-send, so a later wait is not read as "may run".
func TestAProvenRefusalForgetsTheSend(t *testing.T) {
	h, server := newServerHarness(t)
	server.start = server.lostReply
	q := h.queueOnServer(t, "host-a", true, nil)
	h.sweepAt(t, q.NextCheckAt)
	server.made = map[string]domain.SessionID{}
	server.resendErr = &rules.ServerAttemptError{Outcome: rules.ServerWait, Server: "host-a", Reason: "it waits for server host-a: full", NoWorker: true}
	h.sweepAt(t, h.store.row(t, q.ID).NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.SentTo != nil || got.State != domain.QueuedStartQueued || got.StartTries != 0 {
		t.Fatalf("after a proven refusal of the re-send = %+v", got)
	}
	server.start = nil
	h.sweepAt(t, got.NextCheckAt)
	if done := h.store.row(t, q.ID); done.State != domain.QueuedStartStarted || server.starts != 2 {
		t.Fatalf("after it = %+v, starts %d", done, server.starts)
	}
}

// A start that failed on the server after its row was made is a failed try,
// made again under a new request id, not held until it expires.
func TestAStartThatFailedOnTheServerIsTriedAgainUnderANewID(t *testing.T) {
	h, server := newServerHarness(t)
	server.start = server.lostReply
	server.lookup = &ServerLookup{Supported: true}
	q := h.queueOnServer(t, "host-a", true, nil)
	h.sweepAt(t, q.NextCheckAt)
	first := q.StartRequestID()
	delete(server.made, first)
	server.ended = map[string]bool{first: true}
	h.sweepAt(t, h.store.row(t, q.ID).NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartQueued || got.SentTo != nil || got.StartTries != 1 || got.StartRequestID() == first {
		t.Fatalf("after it failed there = %+v", got)
	}
}

// K3: a server that does not answer holds up no other start: a start here
// in the same pass is made at once.
func TestAStuckServerDoesNotHoldUpOtherStarts(t *testing.T) {
	h, server := newServerHarness(t)
	release := make(chan struct{})
	server.start = func(domain.QueuedStart, func(string, string, []byte) error) (domain.SessionID, error) {
		<-release
		return "", &rules.ServerAttemptError{Outcome: rules.ServerWait, Server: "host-a", Reason: "down"}
	}
	onServer := h.queueOnServer(t, "host-a", true, nil)
	here := h.queue(t, domain.QueuedStart{Kind: domain.QueuedStartSpawn}, nil)
	h.now = here.NextCheckAt
	if onServer.NextCheckAt.After(h.now) {
		h.now = onServer.NextCheckAt
	}
	done := make(chan error, 1)
	go func() { done <- h.svc.Sweep(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the pass waited for a stuck server")
	}
	if got := h.store.row(t, here.ID); got.State != domain.QueuedStartStarted {
		t.Fatalf("the start here = %+v", got)
	}
	if err := h.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(release)
	h.svc.serverSteps.Wait()
	if server.starts != 1 {
		t.Fatalf("a start whose step still ran was stepped again: %d", server.starts)
	}
	if got := h.store.row(t, onServer.ID); got.State != domain.QueuedStartQueued || got.Reason == "" {
		t.Fatalf("the server start once it answered = %+v", got)
	}
}

// K5: a start on a server that expires says the last reason it waited.
func TestAServerStartThatExpiresSaysWhyItWaited(t *testing.T) {
	h, server := newServerHarness(t)
	server.start = func(domain.QueuedStart, func(string, string, []byte) error) (domain.SessionID, error) {
		return "", &rules.ServerAttemptError{Outcome: rules.ServerWait, Server: "host-a", Reason: "it waits for server host-a: it cannot be reached"}
	}
	q := h.queueOnServer(t, "host-a", true, nil)
	h.sweepAt(t, q.NextCheckAt)
	h.sweepAt(t, q.ExpiresAt)
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartExpired || !strings.Contains(got.Reason, "cannot be reached") {
		t.Fatalf("expired = %+v", got)
	}
}

// K7: a server step that runs past its deadline is an unknown outcome on
// that server, not a start stuck in "starting".
func TestAServerStepPastItsDeadlineIsAnUnknownOutcome(t *testing.T) {
	h, server := newServerHarness(t)
	h.svc.cfg.ServerStepDeadline = 50 * time.Millisecond
	server.hang, server.hanging = true, make(chan struct{}, 1)
	q := h.queueOnServer(t, "host-a", true, nil)
	h.sweepAt(t, q.NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartQueued || got.SentTo == nil || got.StartTries != 0 || got.Reason != rules.NoAnswer("host-a") {
		t.Fatalf("after the deadline = %+v", got)
	}
}

// K7: a cancel while a server step runs stops it and answers as for an
// unknown outcome: it may already be running there.
func TestCancelStopsARunningServerStep(t *testing.T) {
	h, server := newServerHarness(t)
	server.hang, server.hanging = true, make(chan struct{}, 1)
	q := h.queueOnServer(t, "host-a", true, nil)
	h.now = q.NextCheckAt
	if err := h.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-server.hanging
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartStarting {
		t.Fatalf("while the call runs = %+v", got)
	}
	got, err := h.svc.Cancel(context.Background(), q.ID)
	if err != nil {
		t.Fatalf("cancel during a running step: %v", err)
	}
	if got.State != domain.QueuedStartCancelled || !strings.Contains(got.Reason, "may already be running on server host-a") {
		t.Fatalf("cancelled = %+v", got)
	}
	h.svc.serverSteps.Wait()
	if row := h.store.row(t, q.ID); row.State != domain.QueuedStartCancelled {
		t.Fatalf("row after the step ended = %+v", row)
	}
}

const workerhostPool = "pool"
