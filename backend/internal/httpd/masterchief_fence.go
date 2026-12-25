package httpd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/masterchief"
)

// masterChiefScopeReader reads MasterChief's agent session and the projects it works on.
type masterChiefScopeReader interface {
	Scope(ctx context.Context) (masterchief.Scope, error)
}

// masterChiefOpenRoutes are the changes outside its own sessions that
// MasterChief's tools make for themselves.
var masterChiefOpenRoutes = map[string]bool{
	"POST /api/v1/access/check":            true,
	"POST /api/v1/agents/{agent}/probe":    true,
	"POST /api/v1/agents/readiness/ensure": true,
	"POST /api/v1/browser/commands":        true,
	"POST /api/v1/browser/remote-commands": true,
	"PATCH /api/v1/notifications/{id}":     true,
}

// masterChiefFence refuses every change MasterChief's session, or a subagent
// acting for it, asks for unless it stays on its own sessions or is a catalog
// action on the projects the user chose. Reads stay open. It limits API calls
// only: the agent's shell runs as the user.
func (g *accessGate) masterChiefFence(r *http.Request, sessionID string) *access.Refusal {
	if g.masterChief == nil || sessionID == "" {
		return nil
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	}
	scope, err := g.masterChief.Scope(r.Context())
	if err != nil || scope.SessionID == "" {
		return nil
	}
	ctx := r.Context()
	root := sessionID
	if g.actingSession != nil {
		root = g.actingSession(ctx, sessionID)
	}
	if root != string(scope.SessionID) {
		return nil
	}
	rctx := chi.NewRouteContext()
	if !g.routes.Match(rctx, r.Method, routePath(r)) {
		return nil
	}
	pattern := rctx.RoutePattern()
	action, found := access.ActionForRoute(r.Method, pattern)
	refuse := func() *access.Refusal {
		names := make([]string, len(scope.Projects))
		for i, p := range scope.Projects {
			names[i] = string(p)
		}
		return &access.Refusal{Action: action.ID, Level: action.Level, Reason: access.ReasonProject,
			Message: fmt.Sprintf("MasterChief changes only its own sessions and the projects the user chose (%s), through Orchestrator's catalog actions; the user can change the projects in MasterChief's setup", strings.Join(names, ", "))}
	}
	own := func(id string) bool {
		if id == "" {
			return false
		}
		if g.actingSession != nil {
			id = g.actingSession(ctx, id)
		}
		return id == root
	}
	chosenSession := func(id string) bool {
		if own(id) {
			return true
		}
		project, _ := g.sessionProject(ctx, id)
		return project != "" && scope.Covers(domain.ProjectID(project))
	}
	if !g.masterChiefReferencesInScope(r, chosenSession, scope) {
		return refuse()
	}
	target := rctx.URLParam("sessionId")
	if target != "" && strings.HasPrefix(pattern, "/api/v1/sessions/{sessionId}") && own(target) {
		return nil
	}
	if masterChiefOpenRoutes[r.Method+" "+pattern] {
		return nil
	}
	if !found {
		return refuse()
	}
	switch action.Project {
	case access.ProjectSession, access.ProjectBodySession, access.ProjectParam, access.ProjectBody, access.ProjectQuery:
	default:
		return refuse()
	}
	session, project, known, err := g.target(r, rctx, action)
	if err != nil {
		return refuse()
	}
	if session != "" && chosenSession(session) {
		return nil
	}
	if session == "" && known && scope.Covers(domain.ProjectID(project)) {
		return nil
	}
	if action.ID == "session.spawn" && !known {
		kind, _ := bodyField(r, "kind")
		parent, _ := bodyField(r, "parentSessionId")
		if kind == string(domain.KindSubagent) && own(parent) {
			return nil
		}
	}
	return refuse()
}

// masterChiefReferencesInScope reports whether every session and project the
// request names in its query or top-level body fields is in scope; a body that
// is not one plain JSON object is refused.
func (g *accessGate) masterChiefReferencesInScope(r *http.Request, chosenSession func(string) bool, scope masterchief.Scope) bool {
	chosenProject := func(id string) bool { return scope.Covers(domain.ProjectID(id)) }
	for key, values := range r.URL.Query() {
		checkSession, checkProject := masterChiefReferenceKey(key)
		for _, id := range values {
			if id != "" && (checkSession && !chosenSession(id) || checkProject && !chosenProject(id)) {
				return false
			}
		}
	}
	fields, ok := masterChiefBodyFields(r)
	if !ok {
		return false
	}
	for key, raw := range fields {
		checkSession, checkProject := masterChiefReferenceKey(key)
		if !checkSession && !checkProject {
			continue
		}
		var ids []string
		var one string
		if json.Unmarshal(raw, &one) == nil {
			ids = []string{one}
		} else if json.Unmarshal(raw, &ids) != nil {
			continue
		}
		for _, id := range ids {
			if id == "" {
				continue
			}
			if checkSession && !chosenSession(id) || checkProject && !chosenProject(id) {
				return false
			}
		}
	}
	return true
}

// masterChiefReferenceKey says whether a field names a session or a project,
// ignoring case as Go's JSON decoding does.
func masterChiefReferenceKey(key string) (session, project bool) {
	k := strings.ToLower(key)
	switch {
	case k == "agentsessionid":
		return false, false
	case strings.HasSuffix(k, "sessionid") || k == "sessionids":
		return true, false
	case k == "project" || strings.HasSuffix(k, "projectid") || k == "projectids":
		return false, true
	}
	return false, false
}

// masterChiefBodyFields reads a body and puts it back. A body that starts as
// JSON must be one object whose top-level keys are ASCII and distinct in any
// case, since Go's JSON decoding folds case and lets a later key win; any other
// body has no fields.
func masterChiefBodyFields(r *http.Request) (map[string]json.RawMessage, bool) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, true
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxGatedBodyBytes+1))
	if err != nil || len(raw) > maxGatedBodyBytes {
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	if len(trimmed) == 0 {
		return nil, true
	}
	if trimmed[0] != '{' {
		return nil, trimmed[0] != '['
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	fields := map[string]json.RawMessage{}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		key, isKey := tok.(string)
		if err != nil || !isKey {
			return nil, false
		}
		for i := 0; i < len(key); i++ {
			if key[i] >= utf8.RuneSelf {
				return nil, false
			}
		}
		folded := strings.ToLower(key)
		if seen[folded] {
			return nil, false
		}
		seen[folded] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return nil, false
		}
		fields[key] = value
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return fields, true
}
