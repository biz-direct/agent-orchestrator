package workerhost

import (
	"slices"
	"testing"
	"time"
)

// Sent returns the messages the fake host's sessions received.
func (f *FakeHost) Sent() []string {
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	return slices.Clone(f.host.sent)
}

// Actions returns the session actions the fake host received, as "id:action".
func (f *FakeHost) Actions() []string {
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	return slices.Clone(f.host.actions)
}

// AddForeignSession adds a live worker this daemon did not start.
func (f *FakeHost) AddForeignSession(id, projectID string) {
	f.host.set(func(h *fakeHost) {
		h.sessions = append(h.sessions, map[string]any{"id": id, "projectId": projectID, "kind": "worker", "status": "working", "isTerminated": false})
	})
}

// SetSessionStatus changes a session's status on the fake host.
func (f *FakeHost) SetSessionStatus(id, status string) {
	f.host.set(func(h *fakeHost) {
		if session := h.session(id); session != nil {
			session["status"] = status
		}
	})
}

// PushEvent sends a change event naming a session on the host's event stream.
func (f *FakeHost) PushEvent(sessionID string) {
	f.host.mu.Lock()
	events := f.host.events
	f.host.mu.Unlock()
	events <- sessionID
}

// ShortenMirrorTimings makes the mirror poll and react quickly for a test.
func ShortenMirrorTimings(t *testing.T) {
	t.Helper()
	poll, delay, retry, live, recheck := mirrorPollInterval, eventSyncDelay, eventRetryInterval, liveReadTimeout, forgetRecheckDelay
	mirrorPollInterval, eventSyncDelay, eventRetryInterval, liveReadTimeout, forgetRecheckDelay = time.Hour, 20*time.Millisecond, 50*time.Millisecond, time.Second, 10*time.Millisecond
	t.Cleanup(func() {
		mirrorPollInterval, eventSyncDelay, eventRetryInterval, liveReadTimeout, forgetRecheckDelay = poll, delay, retry, live, recheck
	})
}

// FailSession makes reads of a session on the fake host answer 500.
func (f *FakeHost) FailSession(id string) {
	f.host.set(func(h *fakeHost) {
		if h.failing == nil {
			h.failing = map[string]bool{}
		}
		h.failing[id] = true
	})
}

// TerminateSession ends a session on the fake host without telling anyone.
func (f *FakeHost) TerminateSession(id string) {
	f.host.set(func(h *fakeHost) {
		if session := h.session(id); session != nil {
			session["isTerminated"], session["status"] = true, "terminated"
		}
	})
}

// HoldSlotClaim leaves a spawn admitted on the host until release is called,
// as one still waiting for the host to answer.
func (s *Service) HoldSlotClaim(host string) (release func()) {
	claims := s.slots.of(host)
	claim := &slotClaim{seen: map[string]bool{}}
	claims.mu.Lock()
	claims.pending = append(claims.pending, claim)
	claims.mu.Unlock()
	return func() {
		claims.mu.Lock()
		defer claims.mu.Unlock()
		for i, pending := range claims.pending {
			if pending == claim {
				claims.pending = append(claims.pending[:i], claims.pending[i+1:]...)
				return
			}
		}
	}
}
