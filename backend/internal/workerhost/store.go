// Package workerhost lets this daemon run worker sessions on another AO
// daemon (a worker host) through that host's authenticated listener, and
// relays the workers' reports back to the local project's orchestrator.
package workerhost

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Host is one paired worker host. Token is the scoped credential the host
// issued at pairing; it never leaves this daemon.
type Host struct {
	Name    string    `json:"name"`
	URL     string    `json:"url"`
	HostID  string    `json:"hostId"`
	Token   string    `json:"token"`
	AddedAt time.Time `json:"addedAt"`
}

// ProjectLink maps a local project to its clone on a worker host.
type ProjectLink struct {
	Host            string `json:"host"`
	LocalProjectID  string `json:"localProjectId"`
	RemoteProjectID string `json:"remoteProjectId"`
}

// RemoteSession records a worker this daemon spawned on a worker host.
type RemoteSession struct {
	Host            string    `json:"host"`
	SessionID       string    `json:"sessionId"`
	RemoteProjectID string    `json:"remoteProjectId"`
	LocalProjectID  string    `json:"localProjectId"`
	DisplayName     string    `json:"displayName,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
}

type state struct {
	Hosts    []Host          `json:"hosts"`
	Projects []ProjectLink   `json:"projects"`
	Sessions []RemoteSession `json:"sessions"`
	// RelayedReports holds, per host name, the remote report ids already
	// delivered to a local orchestrator.
	RelayedReports map[string][]string `json:"relayedReports,omitempty"`
}

// maxRelayedReports bounds the per-host delivered-report memory.
const maxRelayedReports = 2000

// store persists worker-host state in one owner-only JSON file.
type store struct {
	path string
	mu   sync.Mutex
}

func newStore(path string) *store { return &store{path: path} }

func (s *store) load() (state, error) {
	var st state
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	return st, nil
}

// update loads the state, applies change, and writes it back atomically. A
// change that returns an error leaves the file untouched.
func (s *store) update(change func(*state) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return err
	}
	if err := change(&st); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".worker-hosts-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

func (s *store) read() (state, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (st state) host(name string) (Host, bool) {
	for _, h := range st.Hosts {
		if h.Name == name {
			return h, true
		}
	}
	return Host{}, false
}

func (st state) projectLink(host, localProjectID string) (ProjectLink, bool) {
	for _, p := range st.Projects {
		if p.Host == host && p.LocalProjectID == localProjectID {
			return p, true
		}
	}
	return ProjectLink{}, false
}

func (st state) session(host, sessionID string) (RemoteSession, bool) {
	for _, s := range st.Sessions {
		if s.Host == host && s.SessionID == sessionID {
			return s, true
		}
	}
	return RemoteSession{}, false
}

func (st state) relayed(host, reportID string) bool {
	for _, id := range st.RelayedReports[host] {
		if id == reportID {
			return true
		}
	}
	return false
}

func (st *state) markRelayed(host, reportID string) {
	if st.RelayedReports == nil {
		st.RelayedReports = map[string][]string{}
	}
	st.RelayedReports[host] = append(st.RelayedReports[host], reportID)
	if extra := len(st.RelayedReports[host]) - maxRelayedReports; extra > 0 {
		st.RelayedReports[host] = st.RelayedReports[host][extra:]
	}
}
