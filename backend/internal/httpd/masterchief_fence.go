package httpd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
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
// request names in its path, query or top-level body fields is in scope.
func (g *accessGate) masterChiefReferencesInScope(r *http.Request, chosenSession func(string) bool, scope masterchief.Scope) bool {
	chosenProject := func(id string) bool { return scope.Covers(domain.ProjectID(id)) }
	query := r.URL.Query()
	for _, key := range []string{"sessionId", "parentSessionId"} {
		for _, id := range query[key] {
			if id != "" && !chosenSession(id) {
				return false
			}
		}
	}
	for _, key := range []string{"project", "projectId"} {
		for _, id := range query[key] {
			if id != "" && !chosenProject(id) {
				return false
			}
		}
	}
	fields, ok := masterChiefBodyFields(r)
	if !ok {
		return false
	}
	for key, raw := range fields {
		var checkSession, checkProject bool
		switch {
		case key == "agentSessionId":
		case key == "sessionId" || strings.HasSuffix(key, "SessionId") || key == "sessionIds":
			checkSession = true
		case key == "project" || key == "projectId" || strings.HasSuffix(key, "ProjectId") || key == "projectIds":
			checkProject = true
		}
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

// masterChiefBodyFields reads a JSON object body and puts it back; an empty or
// non-JSON body has no fields.
func masterChiefBodyFields(r *http.Request) (map[string]json.RawMessage, bool) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, true
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxGatedBodyBytes+1))
	if err != nil || len(raw) > maxGatedBodyBytes {
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if !strings.Contains(r.Header.Get("Content-Type"), "json") && !json.Valid(raw) {
		return nil, true
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, true
	}
	return fields, true
}
