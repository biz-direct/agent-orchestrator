package workerhost

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// liveDialTimeout bounds connecting to a worker host for a live view, so a
// server that is off answers "unreachable" quickly. A variable so tests can
// shorten it.
var liveDialTimeout = 5 * time.Second

// liveTransport carries live views when the service was given no client of
// its own: the default transport, with a short connect timeout and no
// response deadline (an event stream and a terminal stay open).
var liveTransport = func() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	transport := base.Clone()
	transport.DialContext = (&net.Dialer{Timeout: liveDialTimeout, KeepAlive: 30 * time.Second}).DialContext
	return transport
}()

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
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(host.URL)
	if err != nil || base.Host == "" {
		return nil, apierr.Conflict("WORKER_HOST_URL_INVALID", "The server's saved address is not valid; pair it again", nil)
	}
	transport := s.http.Transport
	if transport == nil {
		transport = liveTransport
	}
	bearer, hostID := c.bearer, host.HostID
	return &httputil.ReverseProxy{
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
		Transport: transport,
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
			if r.Context().Err() != nil {
				// The desktop went away; nobody is left to answer.
				return
			}
			s.log.Debug("worker host live view unreachable", "host", name, "path", target, "err", err)
			fail(w, r, apierr.Unavailable("UPSTREAM_UNAVAILABLE", "The server "+name+" did not answer"))
		},
	}, nil
}
