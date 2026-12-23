package workerhost

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// spikeState is the JSON file the CLI-only spike kept worker hosts in.
type spikeState struct {
	Hosts []struct {
		Name    string    `json:"name"`
		URL     string    `json:"url"`
		HostID  string    `json:"hostId"`
		Token   string    `json:"token"`
		AddedAt time.Time `json:"addedAt"`
	} `json:"hosts"`
	Projects []struct {
		Host            string `json:"host"`
		LocalProjectID  string `json:"localProjectId"`
		RemoteProjectID string `json:"remoteProjectId"`
	} `json:"projects"`
	Sessions []struct {
		Host            string    `json:"host"`
		SessionID       string    `json:"sessionId"`
		RemoteProjectID string    `json:"remoteProjectId"`
		LocalProjectID  string    `json:"localProjectId"`
		DisplayName     string    `json:"displayName"`
		CreatedAt       time.Time `json:"createdAt"`
	} `json:"sessions"`
	RelayedReports map[string][]string `json:"relayedReports"`
}

// ImportSpikeState carries hosts paired with the spike, their project links,
// workers and relayed reports into the registry, then deletes the spike's
// file, which held the credentials in clear. Hosts already in the registry are
// kept as they are, so a run interrupted half way can simply run again.
func (s *Service) ImportSpikeState(ctx context.Context, path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.Errorf("read spike worker hosts: %w", err)
	}
	var spike spikeState
	if err := json.Unmarshal(raw, &spike); err != nil {
		return errors.Errorf("read spike worker hosts: %w", err)
	}
	imported := map[string]bool{}
	for _, h := range spike.Hosts {
		if !hostNamePattern.MatchString(h.Name) || h.HostID == "" || !tokenPattern.MatchString(h.Token) {
			s.log.Warn("worker hosts: skip unusable spike host", "host", h.Name)
			continue
		}
		existing, ok, err := s.registry.GetWorkerHost(ctx, h.Name)
		if err != nil {
			return err
		}
		if ok && existing.HostID != h.HostID {
			s.log.Warn("worker hosts: spike host name already used by another host", "host", h.Name)
			continue
		}
		if err := s.credentials.put(h.Name, h.Token); err != nil {
			return err
		}
		s.handoffs.forget(h.Name)
		if !ok {
			addedAt := h.AddedAt
			if addedAt.IsZero() {
				addedAt = s.now().UTC()
			}
			host := domain.WorkerHost{
				Name: h.Name, URL: h.URL, HostID: h.HostID, AddedAt: addedAt.UTC(),
				Settings: domain.DefaultWorkerHostSettings(),
			}
			if err := s.registry.InsertWorkerHost(ctx, host); err != nil {
				return err
			}
		}
		imported[h.Name] = true
	}
	for _, p := range spike.Projects {
		if !imported[p.Host] {
			continue
		}
		if err := s.registry.AddWorkerHostProject(ctx, domain.WorkerHostProject{Host: p.Host, LocalProjectID: p.LocalProjectID, RemoteProjectID: p.RemoteProjectID}); err != nil {
			return err
		}
	}
	for _, w := range spike.Sessions {
		if !imported[w.Host] {
			continue
		}
		worker := domain.RemoteWorker{
			Host: w.Host, SessionID: w.SessionID, RemoteProjectID: w.RemoteProjectID,
			LocalProjectID: w.LocalProjectID, DisplayName: w.DisplayName, CreatedAt: w.CreatedAt.UTC(),
		}
		if err := s.registry.AddRemoteWorker(ctx, worker); err != nil {
			return err
		}
	}
	for host, ids := range spike.RelayedReports {
		if !imported[host] {
			continue
		}
		for _, id := range ids {
			if err := s.registry.MarkWorkerHostReportRelayed(ctx, host, id); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(path); err != nil {
		return errors.Errorf("remove spike worker hosts file: %w", err)
	}
	s.log.Info("worker hosts: imported spike state", "hosts", len(imported))
	return nil
}
