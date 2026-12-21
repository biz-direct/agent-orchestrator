package workerhost

import (
	"encoding/json"
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// fakeSessionAccounts is the server's own account binding of its sessions:
// current maps a session to the account it runs on, moves records every
// switch the server was asked for, and stale answers the session-account
// routes 404, as a server from before them.
type fakeSessionAccounts struct {
	current map[string]string
	moves   []string
	stale   bool
}

// registerSessionAccounts serves the session-account and interface-transition
// routes as a real server does: a switch names one of the server's own
// account ids and starts a handoff whose progress is read separately.
func (f *fakeHost) registerSessionAccounts(mux *http.ServeMux, authed func(http.HandlerFunc) http.HandlerFunc, write func(http.ResponseWriter, int, any)) {
	path := remoteAccountsPath + "/sessions/{id}"
	mux.HandleFunc("GET "+path, authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.sessionAccounts.stale {
			write(w, http.StatusNotFound, map[string]string{"code": "ROUTE_NOT_FOUND"})
			return
		}
		write(w, http.StatusOK, map[string]string{"codex": f.sessionAccounts.current[r.PathValue("id")]})
	}))
	mux.HandleFunc("PUT "+path, authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		a := &f.sessionAccounts
		if a.stale {
			write(w, http.StatusNotFound, map[string]string{"code": "ROUTE_NOT_FOUND"})
			return
		}
		var body struct {
			AccountID string `json:"accountId"`
			StopTurn  bool   `json:"stopTurn"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		known := false
		for _, row := range f.savedAccounts.rows {
			known = known || row.ID == body.AccountID
		}
		if !known {
			write(w, http.StatusNotFound, map[string]string{"code": "AGENT_ACCOUNT_NOT_FOUND", "message": "Unknown agent account"})
			return
		}
		id := r.PathValue("id")
		source := a.current[id]
		a.current[id] = body.AccountID
		a.moves = append(a.moves, body.AccountID)
		write(w, http.StatusAccepted, map[string]any{"ok": true, "sessionId": id, "transition": fakeMove(id, source, body.AccountID, "requested")})
	}))
	mux.HandleFunc("GET /api/v1/sessions/{id}/interface-transition", authed(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		status := map[string]any{"supported": true, "targetMode": "chat"}
		if moves := f.sessionAccounts.moves; len(moves) > 0 {
			status["transition"] = fakeMove(r.PathValue("id"), "", moves[len(moves)-1], "completed")
		}
		write(w, http.StatusOK, status)
	}))
}

func fakeMove(sessionID, source, target, phase string) map[string]any {
	return map[string]any{"id": "move-1", "sessionId": sessionID, "sourceMode": "chat", "targetMode": "chat", "policy": "drain",
		"historyPolicy": "strict", "phase": phase, "sourceAccountId": source, "targetAccountId": target,
		"createdAt": "2026-12-21T10:00:00Z", "updatedAt": "2026-12-21T10:00:00Z"}
}

// SetServerCodexAccounts gives the server these Codex accounts (id and email)
// and binds a session to the first.
func (f *FakeHost) SetServerCodexAccounts(sessionID string, accounts ...[2]string) {
	f.host.set(func(h *fakeHost) {
		h.savedAccounts.rows = nil
		for _, account := range accounts {
			h.savedAccounts.rows = append(h.savedAccounts.rows, remoteCodexAccount{Provider: domain.AgentAccountProviderCodex,
				CodexAccountView: CodexAccountView{ID: account[0], Name: account[0], Email: account[1], SignedIn: true}})
		}
		h.sessionAccounts.current = map[string]string{sessionID: accounts[0][0]}
	})
}

// SessionAccountMoves returns the account ids the server was asked to move to.
func (f *FakeHost) SessionAccountMoves() []string {
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	return append([]string(nil), f.host.sessionAccounts.moves...)
}

// SetSessionAccountRoutesMissing answers the session-account routes 404, as a server from before them.
func (f *FakeHost) SetSessionAccountRoutesMissing() {
	f.host.set(func(h *fakeHost) { h.sessionAccounts.stale = true })
}

// AddServerCodexAccount gives the server one more Codex account: an API key
// account when apiKey is set, its own CLI login when device is.
func (f *FakeHost) AddServerCodexAccount(id, email string, apiKey, device bool) {
	f.host.set(func(h *fakeHost) {
		row := remoteCodexAccount{Provider: domain.AgentAccountProviderCodex, Kind: domain.AgentAccountKindSubscription,
			CodexAccountView: CodexAccountView{ID: id, Name: id, Email: email, SignedIn: true, Device: device}}
		if apiKey {
			row.Kind = domain.AgentAccountKindAPIKey
		}
		h.savedAccounts.rows = append(h.savedAccounts.rows, row)
	})
}
