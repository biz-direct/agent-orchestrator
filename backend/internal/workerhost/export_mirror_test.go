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
	poll, delay, retry, live := mirrorPollInterval, eventSyncDelay, eventRetryInterval, liveReadTimeout
	mirrorPollInterval, eventSyncDelay, eventRetryInterval, liveReadTimeout = time.Hour, 20*time.Millisecond, 50*time.Millisecond, time.Second
	t.Cleanup(func() {
		mirrorPollInterval, eventSyncDelay, eventRetryInterval, liveReadTimeout = poll, delay, retry, live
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
