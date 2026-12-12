package workerhost

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// liveRoutes adds what the live-view tests read through the controller: an
// echo of the request as the host received it, and a terminal socket that
// echoes each message.
func liveRoutes(mux *http.ServeMux, authed func(http.HandlerFunc) http.HandlerFunc) {
	echo := authed(func(w http.ResponseWriter, r *http.Request) {
		// A host answers CORS and may set a cookie; neither may reach the desktop.
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Set-Cookie", "host=1")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"method":         r.Method,
			"path":           r.URL.Path,
			"query":          r.URL.RawQuery,
			"expectedHostId": r.Header.Get("X-AO-Expected-Host-ID"),
			"origin":         r.Header.Get("Origin"),
			"cookie":         r.Header.Get("Cookie"),
			"secFetchSite":   r.Header.Get("Sec-Fetch-Site"),
		})
	})
	mux.HandleFunc("GET /api/v1/sessions/{id}/live-echo", echo)
	mux.HandleFunc("POST /api/v1/live-echo", echo)
	mux.HandleFunc("POST /api/v1/live-slow", authed(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(600 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		echo(w, r)
	}))
	// Stands in for a stale keep-alive to a host that went away.
	mux.HandleFunc("GET /api/v1/live-hang", authed(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	mux.HandleFunc("GET /mux", authed(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			kind, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if err := conn.Write(r.Context(), kind, append([]byte("echo:"), data...)); err != nil {
				return
			}
		}
	}))
}
