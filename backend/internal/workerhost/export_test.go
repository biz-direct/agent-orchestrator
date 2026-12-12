package workerhost

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Exported for the API tests in package workerhost_test.
const (
	TestPassword = testPassword
	TestToken    = testToken
	TestHostID   = testHostID
)

// NoRefreshCooldown lets every refresh in the test check the server, for
// tests that change the server between refreshes.
func NoRefreshCooldown(t *testing.T) {
	old := refreshCooldown
	refreshCooldown = 0
	t.Cleanup(func() { refreshCooldown = old })
}

// FakeHost is a running fake worker host the API tests can change.
type FakeHost struct {
	host   *fakeHost
	server *httptest.Server
	URL    string
	Client *http.Client
}

// StartFakeHost starts a fake worker host for the length of the test.
func StartFakeHost(t *testing.T) *FakeHost {
	t.Helper()
	host := &fakeHost{}
	server := httptest.NewServer(host.handler(t))
	t.Cleanup(server.Close)
	return &FakeHost{host: host, server: server, URL: server.URL, Client: server.Client()}
}

func (f *FakeHost) SetGitHubSignedOut(v bool) {
	f.host.set(func(h *fakeHost) { h.githubSignedOut = v })
}
func (f *FakeHost) SetAgentSignedOut(v bool) { f.host.set(func(h *fakeHost) { h.agentSignedOut = v }) }
func (f *FakeHost) SetRevoked(v bool)        { f.host.set(func(h *fakeHost) { h.revoked = v }) }
func (f *FakeHost) SetIdentity(id string)    { f.host.set(func(h *fakeHost) { h.identity = id }) }
func (f *FakeHost) SetProtocol(v int) {
	f.host.set(func(h *fakeHost) { h.protocol, h.legacy = &v, false })
}
func (f *FakeHost) SetLegacy() { f.host.set(func(h *fakeHost) { h.protocol, h.legacy = nil, true }) }
func (f *FakeHost) Stop()      { f.server.Close() }

// Spawned returns the spawn requests the host received.
func (f *FakeHost) Spawned() []map[string]any {
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	return append([]map[string]any(nil), f.host.spawned...)
}

// ClearSessions empties the host of workers.
func (f *FakeHost) ClearSessions() { f.host.set(func(h *fakeHost) { h.sessions = nil }) }
