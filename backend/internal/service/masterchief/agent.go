package masterchief

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// AgentDisplayName is the name MasterChief's agent session shows everywhere.
const AgentDisplayName = "MasterChief"

// AgentSessions starts and reads MasterChief's agent session and sends it notes.
type AgentSessions interface {
	Spawn(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error)
	Get(ctx context.Context, id domain.SessionID) (domain.Session, error)
	Send(ctx context.Context, id domain.SessionID, message string, attachment *ports.SpawnAttachment) error
}

// StartAgent is a request to start MasterChief's agent session.
type StartAgent struct {
	Harness     domain.AgentHarness
	Model       string
	Effort      string
	Mode        string
	Permissions domain.PermissionMode
	Projects    []domain.ProjectID
}

// Scope is MasterChief's agent session and the projects it works on.
type Scope struct {
	SessionID domain.SessionID
	Projects  []domain.ProjectID
}

// Covers reports whether project is one MasterChief works on.
func (s Scope) Covers(project domain.ProjectID) bool {
	return slices.Contains(s.Projects, project)
}

type scopeCache struct {
	mu     sync.Mutex
	loaded bool
	scope  Scope
}

// Scope reads MasterChief's session and projects, from memory once loaded.
func (s *Service) Scope(ctx context.Context) (Scope, error) {
	s.scope.mu.Lock()
	defer s.scope.mu.Unlock()
	if s.scope.loaded {
		return s.scope.scope, nil
	}
	scope, err := s.readScope(ctx)
	if err != nil {
		return Scope{}, err
	}
	s.scope.scope, s.scope.loaded = scope, true
	return scope, nil
}

func (s *Service) readScope(ctx context.Context) (Scope, error) {
	chief, _, err := s.d.Store.MasterChief(ctx)
	if err != nil {
		return Scope{}, err
	}
	projects, err := s.d.Store.MasterChiefProjects(ctx)
	if err != nil {
		return Scope{}, err
	}
	return Scope{SessionID: chief.SessionID, Projects: projects}, nil
}

func (s *Service) forgetScope() {
	s.scope.mu.Lock()
	s.scope.loaded = false
	s.scope.mu.Unlock()
}

// SetProjects replaces the projects MasterChief works on and tells its live
// session the new list.
func (s *Service) SetProjects(ctx context.Context, caller Caller, projects []domain.ProjectID) (Status, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionSetupUpdate); err != nil {
		return Status{}, err
	}
	chosen, err := s.validProjects(ctx, projects)
	if err != nil {
		return Status{}, err
	}
	before, err := s.Scope(ctx)
	if err != nil {
		return Status{}, err
	}
	if err := s.d.Store.SetMasterChiefProjects(ctx, chosen, s.d.Clock()); err != nil {
		return Status{}, err
	}
	s.forgetScope()
	s.record(ctx, caller, domain.MasterChiefActionSetupUpdate, domain.MasterChiefReasonAllowed, true, 0, "", 0)
	if before.SessionID != "" && !slices.Equal(before.Projects, chosen) {
		s.noteProjects(ctx, before.SessionID, chosen)
	}
	return s.Status(ctx, caller)
}

// StartAgentSession turns MasterChief on with the chosen projects and starts
// its agent session, or returns the one already running.
func (s *Service) StartAgentSession(ctx context.Context, caller Caller, req StartAgent) (Status, error) {
	if s.d.Agents == nil {
		return Status{}, apierr.Unavailable("MASTERCHIEF_AGENT_UNAVAILABLE", "This daemon cannot start MasterChief's agent")
	}
	chief, found, err := s.authorize(ctx, caller, domain.MasterChiefActionActivate)
	if err != nil {
		return Status{}, err
	}
	chosen, err := s.validProjects(ctx, req.Projects)
	if err != nil {
		return Status{}, err
	}
	before, err := s.Scope(ctx)
	if err != nil {
		return Status{}, err
	}
	now := s.d.Clock()
	switch {
	case !found:
		if _, err := s.d.Store.CreateMasterChief(ctx, uuid.NewString(), uuid.NewString(), now); err != nil {
			return Status{}, err
		}
	case !chief.Active:
		if _, err := s.d.Store.SetMasterChiefActive(ctx, true, chief.Version, now); err != nil {
			return Status{}, err
		}
	}
	if err := s.d.Store.SetMasterChiefProjects(ctx, chosen, now); err != nil {
		return Status{}, err
	}
	s.forgetScope()
	if chief.SessionID != "" {
		if s.liveSession(ctx, chief.SessionID) {
			s.record(ctx, caller, domain.MasterChiefActionActivate, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
			if !slices.Equal(before.Projects, chosen) {
				s.noteProjects(ctx, chief.SessionID, chosen)
			}
			return s.Status(ctx, caller)
		}
	}
	sess, _, _, err := s.d.Agents.Spawn(ctx, ports.SpawnConfig{
		Kind:                domain.KindWorker,
		Harness:             req.Harness,
		AgentConfig:         ports.AgentConfig{Model: strings.TrimSpace(req.Model), Effort: strings.TrimSpace(req.Effort), Mode: strings.TrimSpace(req.Mode), Permissions: req.Permissions},
		EffortOverride:      strings.TrimSpace(req.Effort) != "",
		RequestedMode:       domain.SessionModeChat,
		DisplayName:         AgentDisplayName,
		DisplayNameExplicit: true,
		KeepDisplayName:     true,
		CreatedBy:           domain.SessionCreatedByUser,
		AccountUsage:        domain.AccountUsageGuard,
		MasterChief:         true,
	})
	if err != nil {
		return Status{}, err
	}
	if _, err := s.d.Store.SetMasterChiefSession(ctx, sess.ID, s.d.Clock()); err != nil {
		return Status{}, err
	}
	s.forgetScope()
	s.record(ctx, caller, domain.MasterChiefActionActivate, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return s.Status(ctx, caller)
}

func (s *Service) validProjects(ctx context.Context, requested []domain.ProjectID) ([]domain.ProjectID, error) {
	records, err := s.d.Store.ListProjects(ctx)
	if err != nil {
		return nil, errors.Errorf("list projects: %w", err)
	}
	known := map[domain.ProjectID]bool{}
	for _, p := range records {
		known[domain.ProjectID(p.ID)] = true
	}
	var chosen []domain.ProjectID
	for _, id := range requested {
		id = domain.ProjectID(strings.TrimSpace(string(id)))
		if !known[id] {
			return nil, apierr.Invalid("MASTERCHIEF_UNKNOWN_PROJECT", fmt.Sprintf("No project %q is registered", id), nil)
		}
		if !slices.Contains(chosen, id) {
			chosen = append(chosen, id)
		}
	}
	if len(chosen) == 0 {
		return nil, apierr.Invalid("MASTERCHIEF_NO_PROJECTS", "Choose at least one project for MasterChief", nil)
	}
	slices.Sort(chosen)
	return chosen, nil
}

func (s *Service) liveSession(ctx context.Context, session domain.SessionID) bool {
	if s.d.Agents == nil {
		return false
	}
	sess, err := s.d.Agents.Get(ctx, session)
	return err == nil && !sess.IsTerminated
}

func (s *Service) noteProjects(ctx context.Context, session domain.SessionID, projects []domain.ProjectID) {
	if !s.liveSession(ctx, session) {
		return
	}
	names := make([]string, len(projects))
	for i, p := range projects {
		names[i] = "`" + string(p) + "`"
	}
	text := "<ao-masterchief-scope>\nThe user changed the projects you work on. They are now: " + strings.Join(names, ", ") +
		". Work only on these; Orchestrator refuses your messages, starts and stops in any other project.\n</ao-masterchief-scope>"
	if err := s.d.Agents.Send(context.WithoutCancel(ctx), session, text, nil); err != nil {
		s.d.Logger.Warn("masterchief: tell the agent its projects", "session", session, "error", err)
	}
}
