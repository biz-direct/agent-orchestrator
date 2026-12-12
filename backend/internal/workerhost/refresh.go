package workerhost

import (
	"context"
	"sync"
	"time"
)

// refreshCooldown is how soon after a server's last refresh finished another
// one probes it again. A refresh inside it returns the server's stored state,
// which that refresh just wrote, so a button-mash cannot hammer the server. A
// variable so tests can shorten it.
var refreshCooldown = 5 * time.Second

// refreshCall is one refresh of a server under way; every refresh that
// arrives meanwhile waits for it and shares its result.
type refreshCall struct {
	done chan struct{}
	view HostView
	err  error
}

// Refresh re-runs a server's full health check now instead of waiting for the
// next poll: reachability, identity and protocol, release and update
// capability, slot usage and sign-ins. It records and returns the result.
// Concurrent refreshes of a server share one check, and a refresh within
// refreshCooldown of the last one returns its stored state without a check.
func (s *Service) Refresh(ctx context.Context, name string) (HostView, error) {
	s.refreshMu.Lock()
	call, running := s.refreshing[name]
	if !running {
		if at, ok := s.refreshedAt[name]; ok && s.now().Sub(at) < refreshCooldown {
			s.refreshMu.Unlock()
			return s.Get(ctx, name)
		}
		call = &refreshCall{done: make(chan struct{})}
		if s.refreshing == nil {
			s.refreshing = map[string]*refreshCall{}
		}
		s.refreshing[name] = call
		// The check outlives a caller that gives up, so the others waiting on
		// it still get its result; its own calls are bounded by timeouts.
		go s.runRefresh(context.WithoutCancel(ctx), name, call)
	}
	s.refreshMu.Unlock()
	select {
	case <-call.done:
		return call.view, call.err
	case <-ctx.Done():
		return HostView{}, ctx.Err()
	}
}

func (s *Service) runRefresh(ctx context.Context, name string, call *refreshCall) {
	view, err := s.Check(ctx, name)
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	delete(s.refreshing, name)
	if err == nil {
		if s.refreshedAt == nil {
			s.refreshedAt = map[string]time.Time{}
		}
		s.refreshedAt[name] = s.now()
	}
	call.view, call.err = view, err
	close(call.done)
}

// RefreshAll refreshes every paired server at once, each as Refresh does, and
// returns them in the registry's order. A server whose refresh fails is
// returned with its stored state; one removed meanwhile is left out.
func (s *Service) RefreshAll(ctx context.Context) ([]HostView, error) {
	hosts, err := s.registry.ListWorkerHosts(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]*HostView, len(hosts))
	var wg sync.WaitGroup
	for i, host := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			view, err := s.Refresh(ctx, host.Name)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				s.log.Warn("worker hosts: refresh", "host", host.Name, "error", err)
				if view, err = s.Get(ctx, host.Name); err != nil {
					return
				}
			}
			views[i] = &view
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]HostView, 0, len(views))
	for _, view := range views {
		if view != nil {
			out = append(out, *view)
		}
	}
	return out, nil
}

// forgetRefresh drops a removed server's refresh cooldown, so one paired
// again under its name is checked at once.
func (s *Service) forgetRefresh(name string) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	delete(s.refreshedAt, name)
}
