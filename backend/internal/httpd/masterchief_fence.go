package httpd

import (
	"context"
	"fmt"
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

// masterChiefFence refuses a change MasterChief's session, or a subagent acting
// for it, asks for outside the projects the user chose. Reads stay open. It
// limits API calls only: the agent's shell runs as the user.
func (g *accessGate) masterChiefFence(r *http.Request, sessionID string) *access.Refusal {
	if g.masterChief == nil || sessionID == "" {
		return nil
	}
	scope, err := g.masterChief.Scope(r.Context())
	if err != nil || scope.SessionID == "" {
		return nil
	}
	rctx := chi.NewRouteContext()
	if !g.routes.Match(rctx, r.Method, routePath(r)) {
		return nil
	}
	action, found := access.ActionForRoute(r.Method, rctx.RoutePattern())
	if !found || action.Level == access.LevelRead || action.Project == access.ProjectNone || action.ID == "notification.mark-read" {
		return nil
	}
	root := sessionID
	if g.actingSession != nil {
		root = g.actingSession(r.Context(), sessionID)
	}
	if root != string(scope.SessionID) {
		return nil
	}
	refuse := func() *access.Refusal {
		names := make([]string, len(scope.Projects))
		for i, p := range scope.Projects {
			names[i] = string(p)
		}
		return &access.Refusal{Action: action.ID, Level: action.Level, Reason: access.ReasonProject,
			Message: fmt.Sprintf("MasterChief works only on the projects the user chose (%s); the user can change them in MasterChief's setup", strings.Join(names, ", "))}
	}
	if action.Project == access.ProjectAll {
		return refuse()
	}
	target, project, known, err := g.target(r, rctx, action)
	if err != nil {
		return refuse()
	}
	if target == sessionID || target == root || (known && scope.Covers(domain.ProjectID(project))) {
		return nil
	}
	if action.ID == "session.spawn" && !known {
		if kind, err := bodyField(r, "kind"); err == nil && kind == string(domain.KindSubagent) {
			return nil
		}
	}
	return refuse()
}
