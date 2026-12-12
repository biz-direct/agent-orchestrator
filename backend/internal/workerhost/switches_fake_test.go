package workerhost

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

// switchRoutes records each non-POST session mutation as "<id>:<METHOD> <action> <body keys>".
func (f *fakeHost) switchRoutes(mux *http.ServeMux, authed func(http.HandlerFunc) http.HandlerFunc) {
	handle := func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		session := f.session(r.PathValue("id"))
		if session == nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "SESSION_NOT_FOUND", "message": "Unknown session"})
			return
		}
		action := r.PathValue("action")
		keys := make([]string, 0, len(body))
		for key, value := range body {
			keys = append(keys, key)
			if key == "enabled" {
				key = "autoReviewEnabled"
			}
			session[key] = value
		}
		if r.Method == http.MethodDelete && action == "pin" {
			delete(session, "pinnedAt")
		}
		slices.Sort(keys)
		f.actions = append(f.actions, r.PathValue("id")+":"+strings.Join(strings.Fields(r.Method+" "+action+" "+strings.Join(keys, ",")), " "))
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sessionId": session["id"], "session": session})
	}
	mux.HandleFunc("PATCH /api/v1/sessions/{id}", authed(handle))
	for _, method := range []string{http.MethodPatch, http.MethodPut, http.MethodDelete} {
		mux.HandleFunc(method+" /api/v1/sessions/{id}/{action}", authed(handle))
	}
}
