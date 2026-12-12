// Package workerhost lets this daemon (the controller) run worker sessions on
// another AO daemon (a worker host) through that host's authenticated LAN
// listener, tracks each host's health, and relays the workers' reports back to
// the local project's orchestrator.
package workerhost

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// Registry is the durable worker-host state in the daemon's database.
type Registry interface {
	ListWorkerHosts(ctx context.Context) ([]domain.WorkerHost, error)
	GetWorkerHost(ctx context.Context, name string) (domain.WorkerHost, bool, error)
	InsertWorkerHost(ctx context.Context, host domain.WorkerHost) error
	UpdateWorkerHostAddress(ctx context.Context, name, url string) error
	UpdateWorkerHostSettings(ctx context.Context, name string, settings domain.WorkerHostSettings) error
	RecordWorkerHostHealth(ctx context.Context, name string, health domain.WorkerHostHealth) error
	SetWorkerHostAutoUpdate(ctx context.Context, name string, on *bool) error
	RecordWorkerHostUpdated(ctx context.Context, name, version string, at time.Time) error
	WorkerHostAutoUpdateDefault(ctx context.Context) (bool, error)
	SetWorkerHostAutoUpdateDefault(ctx context.Context, on bool) error
	DeleteWorkerHost(ctx context.Context, name string) (bool, error)
	ListWorkerHostProjects(ctx context.Context) ([]domain.WorkerHostProject, error)
	AddWorkerHostProject(ctx context.Context, link domain.WorkerHostProject) error
	ListRemoteWorkers(ctx context.Context) ([]domain.RemoteWorker, error)
	AddRemoteWorker(ctx context.Context, worker domain.RemoteWorker) error
	ListRelayedWorkerHostReports(ctx context.Context, host string) ([]string, error)
	MarkWorkerHostReportRelayed(ctx context.Context, host, reportID string) error
	ForgetWorkerHostRelayedReports(ctx context.Context, host string, reportIDs []string) error
}

// credentials keeps each host's scoped credential, by host name, in one
// owner-only file. The database never holds them.
type credentials struct {
	path string
	mu   sync.Mutex
}

func (c *credentials) load() (map[string]string, error) {
	tokens := map[string]string{}
	raw, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return tokens, nil
	}
	if err != nil {
		return nil, errors.Errorf("read worker host credentials: %w", err)
	}
	if err := json.Unmarshal(raw, &tokens); err != nil {
		return nil, errors.Errorf("read worker host credentials: %w", err)
	}
	return tokens, nil
}

func (c *credentials) get(name string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tokens, err := c.load()
	if err != nil {
		return "", err
	}
	return tokens[name], nil
}

func (c *credentials) put(name, token string) error {
	return c.change(func(tokens map[string]string) { tokens[name] = token })
}

func (c *credentials) remove(name string) error {
	return c.change(func(tokens map[string]string) { delete(tokens, name) })
}

func (c *credentials) change(apply func(map[string]string)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	tokens, err := c.load()
	if err != nil {
		return err
	}
	apply(tokens)
	raw, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	return writeOwnerOnly(c.path, raw)
}

// writeOwnerOnly replaces path atomically with a 0600 file in a 0700 folder.
func writeOwnerOnly(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".worker-host-credentials-*")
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
	return os.Rename(tmp.Name(), path)
}
