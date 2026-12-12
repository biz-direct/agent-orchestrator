package workerhost

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

const (
	defaultLiveDialTimeout = 5 * time.Second
	// Applies only to plain reads (see liveHeaderTimed): writes such as resume-agent may run for minutes.
	defaultLiveResponseHeaderTimeout = 30 * time.Second
)

// Drops a pooled connection to a host that vanished without closing it within about 30s.
var liveKeepAlive = net.KeepAliveConfig{Enable: true, Idle: 15 * time.Second, Interval: 5 * time.Second, Count: 3}

// LiveTimeouts bounds live-view connections to a host; zero fields take the defaults.
type LiveTimeouts struct {
	Dial           time.Duration
	ResponseHeader time.Duration
}

func (t LiveTimeouts) withDefaults() LiveTimeouts {
	if t.Dial <= 0 {
		t.Dial = defaultLiveDialTimeout
	}
	if t.ResponseHeader <= 0 {
		t.ResponseHeader = defaultLiveResponseHeaderTimeout
	}
	return t
}

func newLiveTransport(base http.RoundTripper, timeouts LiveTimeouts) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	std, ok := base.(*http.Transport)
	if !ok {
		return base
	}
	timeouts = timeouts.withDefaults()
	untimed := std.Clone()
	untimed.DialContext = (&net.Dialer{Timeout: timeouts.Dial, KeepAliveConfig: liveKeepAlive}).DialContext
	timed := untimed.Clone()
	timed.ResponseHeaderTimeout = timeouts.ResponseHeader
	return liveRoundTripper{reads: timed, rest: untimed}
}

type liveRoundTripper struct {
	reads, rest http.RoundTripper
}

func (t liveRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if liveHeaderTimed(req) {
		return t.reads.RoundTrip(req)
	}
	return t.rest.RoundTrip(req)
}

func liveHeaderTimed(req *http.Request) bool {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return false
	}
	if req.Header.Get("Upgrade") != "" || strings.Contains(req.Header.Get("Accept"), "text/event-stream") {
		return false
	}
	return true
}

var errLiveHostRemoved = errors.New("worker host removed")

// A cut bumps the host's epoch, so a view that looked the host up before the cut cannot register after it.
type liveViews struct {
	mu     sync.Mutex
	next   uint64
	epochs map[string]uint64
	open   map[string]map[uint64]context.CancelCauseFunc
}

func (l *liveViews) epoch(name string) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.epochs[name]
}

func (l *liveViews) track(name string, epoch uint64, cancel context.CancelCauseFunc) (untrack func(), ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.epochs[name] != epoch {
		return nil, false
	}
	if l.open == nil {
		l.open = map[string]map[uint64]context.CancelCauseFunc{}
	}
	if l.open[name] == nil {
		l.open[name] = map[uint64]context.CancelCauseFunc{}
	}
	l.next++
	id := l.next
	l.open[name][id] = cancel
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.open[name], id)
		if len(l.open[name]) == 0 {
			delete(l.open, name)
		}
	}, true
}

func (l *liveViews) cut(name string) int {
	l.mu.Lock()
	if l.epochs == nil {
		l.epochs = map[string]uint64{}
	}
	l.epochs[name]++
	views := l.open[name]
	delete(l.open, name)
	l.mu.Unlock()
	for _, cancel := range views {
		cancel(errLiveHostRemoved)
	}
	return len(views)
}

func (s *Service) cutLive(name string) {
	if n := s.live.cut(name); n > 0 {
		s.log.Info("worker host removed: live views closed", "host", name, "views", n)
	}
}

// liveRequestHeaders are dropped from a forwarded request: credentials and
// browser context meant for this computer's daemon, never for the host.
var liveRequestHeaders = []string{
	"Authorization", "Proxy-Authorization", "Cookie", "X-AO-Expected-Host-ID",
	"Referer", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "Sec-Fetch-User",
}

// livePathAllowed reports whether a host path may be forwarded for a live
// view: the terminal multiplexer and the /api/v1 surface the host's LAN
// listener already serves a paired device (it refuses its control routes
// itself). Nothing that is not in canonical form is forwarded.
func livePathAllowed(p string) bool {
	if p == "" || p != path.Clean(p) || strings.Contains(p, "%") {
		return false
	}
	return p == "/mux" || strings.HasPrefix(p, "/api/v1/")
}

// LiveHandler forwards a request from this computer's desktop app to a worker
// host, so a remote worker's conversation, terminal, event stream and branch
// views reach the server the worker runs on. target is the host path, such as
// /mux or /api/v1/sessions/{id}/conversation; the query string is kept.
//
// The scoped credential is added here and never leaves this daemon: the
// desktop names the host, not the credential. Every request is pinned to the
// identity the host proved at pairing. fail writes an error that happens after
// the handler starts, such as an unreachable host (UPSTREAM_UNAVAILABLE, the
// code the desktop reads as "the host did not answer").
func (s *Service) LiveHandler(ctx context.Context, name, target string, fail func(http.ResponseWriter, *http.Request, error)) (http.Handler, error) {
	if !livePathAllowed(target) {
		return nil, apierr.NotFound("WORKER_HOST_LIVE_PATH_REFUSED", "This path is not forwarded to a server")
	}
	epoch := s.live.epoch(name)
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(host.URL)
	if err != nil || base.Host == "" {
		return nil, apierr.Conflict("WORKER_HOST_URL_INVALID", "The server's saved address is not valid; pair it again", nil)
	}
	bearer, hostID := c.bearer, host.HostID
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = base.Scheme
			pr.Out.URL.Host = base.Host
			pr.Out.URL.Path = strings.TrimRight(base.Path, "/") + target
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = base.Host
			for _, header := range liveRequestHeaders {
				pr.Out.Header.Del(header)
			}
			pr.Out.Header.Set("Authorization", "Bearer "+bearer)
			pr.Out.Header.Set("X-AO-Expected-Host-ID", hostID)
		},
		Transport: s.liveTransport,
		// Event streams and terminal output are passed on as they arrive.
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			// This daemon answers CORS for the desktop itself; the host's own
			// answer would add a second Access-Control-Allow-Origin. Nothing
			// the host sets as a cookie belongs to this daemon's origin.
			for name := range resp.Header {
				if strings.HasPrefix(http.CanonicalHeaderKey(name), "Access-Control-") {
					resp.Header.Del(name)
				}
			}
			resp.Header.Del("Set-Cookie")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(context.Cause(r.Context()), errLiveHostRemoved) {
				fail(w, r, liveHostGone())
				return
			}
			if r.Context().Err() != nil {
				// The desktop went away; nobody is left to answer.
				return
			}
			s.log.Debug("worker host live view unreachable", "host", name, "path", target, "err", err)
			fail(w, r, apierr.Unavailable("UPSTREAM_UNAVAILABLE", "The server "+name+" did not answer"))
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancelCause(r.Context())
		defer cancel(nil)
		untrack, ok := s.live.track(name, epoch, cancel)
		if !ok {
			fail(w, r, liveHostGone())
			return
		}
		defer untrack()
		proxy.ServeHTTP(w, r.WithContext(ctx))
	}), nil
}

func liveHostGone() error {
	return apierr.NotFound("WORKER_HOST_NOT_FOUND", "Unknown worker host")
}
