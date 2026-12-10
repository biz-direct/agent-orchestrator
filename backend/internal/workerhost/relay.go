package workerhost

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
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

// Run relays worker reports from every paired host until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(relayInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.RelayOnce(ctx)
		}
	}
}

// RelayOnce delivers each not-yet-relayed report, from a worker this daemon
// started, to the live orchestrator of the matching local project. A report
// stays pending while that project has no orchestrator or the host is offline.
func (s *Service) RelayOnce(ctx context.Context) {
	st, err := s.store.read()
	if err != nil {
		s.log.Warn("worker hosts: read state", "error", err)
		return
	}
	// listed collects, per host, every report id the host returned this pass;
	// a host whose listing failed for any project is left out of pruning.
	listed := map[string]map[string]bool{}
	incomplete := map[string]bool{}
	for _, link := range st.Projects {
		host, ok := st.host(link.Host)
		if !ok {
			continue
		}
		c := &client{http: s.http, base: host.URL, bearer: host.Token, hostID: host.HostID}
		var page struct {
			Reports []remoteReport `json:"reports"`
		}
		path := "/api/v1/reports?projectId=" + url.QueryEscape(link.RemoteProjectID)
		if err := c.do(ctx, http.MethodGet, path, nil, nil, &page); err != nil {
			s.log.Debug("worker hosts: list reports", "host", host.Name, "error", err)
			incomplete[host.Name] = true
			continue
		}
		if listed[host.Name] == nil {
			listed[host.Name] = map[string]bool{}
		}
		for _, report := range page.Reports {
			listed[host.Name][report.ID] = true
		}
		for _, report := range page.Reports {
			session, owned := st.session(host.Name, report.SessionID)
			if !owned || st.relayed(host.Name, report.ID) {
				continue
			}
			delivered, err := s.orchestrators.DeliverToOrchestrator(ctx, link.LocalProjectID, formatReport(session, report))
			if err != nil {
				s.log.Warn("worker hosts: deliver report", "host", host.Name, "report", report.ID, "error", err)
			}
			if err != nil || !delivered {
				// Keep order: later reports wait behind the first undelivered one.
				break
			}
			if err := s.store.update(func(next *state) error {
				next.markRelayed(host.Name, report.ID)
				return nil
			}); err != nil {
				s.log.Warn("worker hosts: record relayed report", "host", host.Name, "report", report.ID, "error", err)
				break
			}
		}
	}
	s.pruneRelayed(listed, incomplete)
}

// pruneRelayed keeps a host's delivered-report memory equal to what the host
// still lists, so it stays bounded without ever forgetting a report the host
// can return again. Memory for removed hosts is dropped; a host whose listing
// failed this pass is left as is.
func (s *Service) pruneRelayed(listed map[string]map[string]bool, incomplete map[string]bool) {
	stale := func(st state) bool {
		for name, ids := range st.RelayedReports {
			if _, ok := st.host(name); !ok {
				return true
			}
			if incomplete[name] {
				continue
			}
			for _, id := range ids {
				if !listed[name][id] {
					return true
				}
			}
		}
		return false
	}
	if st, err := s.store.read(); err != nil || !stale(st) {
		return
	}
	if err := s.store.update(func(next *state) error {
		for name, ids := range next.RelayedReports {
			if _, ok := next.host(name); !ok {
				delete(next.RelayedReports, name)
				continue
			}
			if incomplete[name] {
				continue
			}
			kept := ids[:0]
			for _, id := range ids {
				if listed[name][id] {
					kept = append(kept, id)
				}
			}
			if len(kept) == 0 {
				delete(next.RelayedReports, name)
			} else {
				next.RelayedReports[name] = kept
			}
		}
		return nil
	}); err != nil {
		s.log.Warn("worker hosts: prune relayed reports", "error", err)
	}
}

func formatReport(session RemoteSession, report remoteReport) string {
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
	fmt.Fprintf(&b, "\nReply with: ao worker-host send %s %s --message \"...\"", session.Host, session.SessionID)
	return b.String()
}
