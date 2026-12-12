package workerhost

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type remoteReport struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	State     string `json:"state"`
	Note      string `json:"note"`
	Message   string `json:"message"`
	Outputs   []struct {
		Kind      string `json:"kind"`
		Reference string `json:"reference"`
		Label     string `json:"label"`
	} `json:"outputs"`
}

// Run checks every paired host's health, keeps opted-in hosts updated, and
// relays worker reports until ctx ends.
func (s *Service) Run(ctx context.Context) {
	// Health, automatic updates and relay run apart, so a stalled report
	// listing or release check cannot hold the health checks back, nor a slow
	// sign-in check the reports. Each loop runs its passes one at a time.
	// Automatic updates start after the first health pass, which learns each
	// host's release.
	var wg sync.WaitGroup
	wg.Add(3)
	checked := make(chan struct{})
	go func() {
		defer wg.Done()
		s.CheckAll(ctx)
		close(checked)
		every(ctx, healthInterval, s.CheckAll)
	}()
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			return
		case <-checked:
		}
		s.AutoUpdateAll(ctx)
		every(ctx, healthInterval, s.AutoUpdateAll)
	}()
	go func() {
		defer wg.Done()
		every(ctx, relayInterval, s.RelayOnce)
	}()
	wg.Wait()
}

// every runs pass each interval until ctx ends. A pass that overruns the
// interval delays the next one instead of overlapping it.
func every(ctx context.Context, interval time.Duration, pass func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pass(ctx)
		}
	}
}

// RelayOnce delivers each not-yet-relayed report, from a worker this daemon
// started, to the live orchestrator of the matching local project. A report
// stays pending while that project has no orchestrator or the host is offline.
func (s *Service) RelayOnce(ctx context.Context) {
	hosts, err := s.registry.ListWorkerHosts(ctx)
	if err != nil {
		s.log.Warn("worker hosts: list hosts", "error", err)
		return
	}
	links, err := s.registry.ListWorkerHostProjects(ctx)
	if err != nil {
		s.log.Warn("worker hosts: list project links", "error", err)
		return
	}
	workers, err := s.registry.ListRemoteWorkers(ctx)
	if err != nil {
		s.log.Warn("worker hosts: list remote workers", "error", err)
		return
	}
	byName := map[string]domain.WorkerHost{}
	for _, h := range hosts {
		byName[h.Name] = h
	}
	owned := map[string]map[string]domain.RemoteWorker{}
	for _, w := range workers {
		if owned[w.Host] == nil {
			owned[w.Host] = map[string]domain.RemoteWorker{}
		}
		owned[w.Host][w.SessionID] = w
	}
	// listed collects, per host, every report id the host returned this pass;
	// a host whose listing failed for any project is left out of pruning.
	listed := map[string]map[string]bool{}
	incomplete := map[string]bool{}
	relayed := map[string]map[string]bool{}
	polledMessages := map[string]bool{}
	for _, link := range relaySources(links, workers) {
		host, ok := byName[link.Host]
		if !ok {
			continue
		}
		if relayed[host.Name] == nil {
			ids, err := s.registry.ListRelayedWorkerHostReports(ctx, host.Name)
			if err != nil {
				s.log.Warn("worker hosts: list relayed reports", "host", host.Name, "error", err)
				incomplete[host.Name] = true
				continue
			}
			relayed[host.Name] = make(map[string]bool, len(ids))
			for _, id := range ids {
				relayed[host.Name][id] = true
			}
		}
		if listed[host.Name] == nil {
			listed[host.Name] = map[string]bool{}
		}
		token, err := s.credentials.get(host.Name)
		if err != nil || token == "" {
			incomplete[host.Name] = true
			continue
		}
		c := s.authed(host, token)
		if !polledMessages[host.Name] {
			polledMessages[host.Name] = true
			s.relayMessages(ctx, c, owned[host.Name])
		}
		path := "/api/v1/reports?projectId=" + url.QueryEscape(link.RemoteProjectID)
		// blocked stops delivery (not reading) after the first undelivered
		// report, so later reports wait behind it and the listing stays whole.
		blocked := false
		err = c.streamReports(ctx, path, func(report remoteReport) error {
			listed[host.Name][report.ID] = true
			if blocked {
				return nil
			}
			worker, isOwned := owned[host.Name][report.SessionID]
			// Two local projects can share one host project (separate clones of
			// the same origin), so each link's listing holds both projects'
			// workers: a report goes only to the project its worker was spawned for.
			if !isOwned || worker.LocalProjectID != link.LocalProjectID || relayed[host.Name][report.ID] {
				return nil
			}
			// A failed delivery or record is logged and blocks this project's
			// later reports; it does not stop reading the listing.
			blocked = !s.relayReport(ctx, link.LocalProjectID, worker, report)
			if !blocked {
				relayed[host.Name][report.ID] = true
			}
			return nil
		})
		if err != nil {
			s.log.Debug("worker hosts: list reports", "host", host.Name, "error", err)
			incomplete[host.Name] = true
		}
	}
	s.pruneRelayed(ctx, relayed, listed, incomplete)
}

// relaySources returns each host project whose reports are relayed: every
// linked project, and every project that still holds workers this daemon
// placed, such as the project a link pointed at before it was replaced.
func relaySources(links []domain.WorkerHostProject, workers []domain.RemoteWorker) []domain.WorkerHostProject {
	seen := map[domain.WorkerHostProject]bool{}
	out := make([]domain.WorkerHostProject, 0, len(links))
	add := func(link domain.WorkerHostProject) {
		if !seen[link] {
			seen[link] = true
			out = append(out, link)
		}
	}
	for _, link := range links {
		add(link)
	}
	for _, w := range workers {
		add(domain.WorkerHostProject{Host: w.Host, LocalProjectID: w.LocalProjectID, RemoteProjectID: w.RemoteProjectID})
	}
	return out
}

// relayReport delivers one report to the local orchestrator and records it as
// relayed. It reports whether both succeeded.
func (s *Service) relayReport(ctx context.Context, localProjectID string, worker domain.RemoteWorker, report remoteReport) bool {
	delivered, err := s.orchestrators.DeliverToOrchestrator(ctx, localProjectID, formatReport(worker, report))
	if err != nil {
		s.log.Warn("worker hosts: deliver report", "host", worker.Host, "report", report.ID, "error", err)
		return false
	}
	if !delivered {
		return false
	}
	if err := s.registry.MarkWorkerHostReportRelayed(ctx, worker.Host, report.ID); err != nil {
		s.log.Warn("worker hosts: record relayed report", "host", worker.Host, "report", report.ID, "error", err)
		return false
	}
	return true
}

// pruneRelayed keeps a host's delivered-report memory equal to what the host
// still lists, so it stays bounded without ever forgetting a report the host
// can return again. A host whose listing failed this pass is left as is.
func (s *Service) pruneRelayed(ctx context.Context, relayed, listed map[string]map[string]bool, incomplete map[string]bool) {
	for host, ids := range relayed {
		if incomplete[host] {
			continue
		}
		var gone []string
		for id := range ids {
			if !listed[host][id] {
				gone = append(gone, id)
			}
		}
		if err := s.registry.ForgetWorkerHostRelayedReports(ctx, host, gone); err != nil {
			s.log.Warn("worker hosts: prune relayed reports", "host", host, "error", err)
		}
	}
}

func formatReport(session domain.RemoteWorker, report remoteReport) string {
	var b strings.Builder
	name := session.SessionID
	if session.DisplayName != "" {
		name = fmt.Sprintf("%s (%s)", session.SessionID, session.DisplayName)
	}
	fmt.Fprintf(&b, "[Report from remote worker %s on worker host %s] state: %s", name, session.Host, report.State)
	for _, text := range []string{report.Note, report.Message} {
		if strings.TrimSpace(text) != "" {
			b.WriteString("\n" + strings.TrimSpace(text))
		}
	}
	for _, output := range report.Outputs {
		fmt.Fprintf(&b, "\nOutput (%s): %s", output.Kind, output.Reference)
	}
	fmt.Fprintf(&b, "\nReply with: ao send --session %s --message \"...\"", session.SessionID)
	return b.String()
}
