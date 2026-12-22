package session

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// AccountUsageHooks let a session start check its account's usage before
// anything starts. Each may be nil.
type AccountUsageHooks struct {
	// Check reports a start of harness and model on accountID (empty: the
	// account a new session gets) with no usage left; nil when it has usage,
	// its usage is unknown, or it runs on no subscription account.
	Check func(ctx context.Context, harness domain.AgentHarness, accountID, model string, projectEnv map[string]string) (*accountusage.Exhausted, error)
	// SessionAccount is the account a session runs on for harness.
	SessionAccount func(ctx context.Context, id domain.SessionID, harness domain.AgentHarness) (string, error)
	// Validate checks that accountID can run harness now.
	Validate func(ctx context.Context, harness domain.AgentHarness, accountID string) error
	// Rebind moves a stopped session to accountID before it restarts.
	Rebind func(ctx context.Context, id domain.SessionID, harness domain.AgentHarness, accountID string) error
	// Notify raises a visible notification for a session that started on an
	// account with no usage left.
	Notify func(ctx context.Context, rec domain.SessionRecord, exhausted *accountusage.Exhausted)
}

// SetAccountUsage late-binds the account usage checks.
func (s *Service) SetAccountUsage(hooks AccountUsageHooks) {
	s.accountUsage = hooks
}

// startModel is the model a start runs: the one named, else the project's
// for the role when the role runs the same agent.
func startModel(cfg ports.SpawnConfig, project domain.ProjectRecord) string {
	if model := strings.TrimSpace(cfg.AgentConfig.Model); model != "" {
		return model
	}
	role := project.Config.Worker
	if cfg.Kind == domain.KindOrchestrator {
		role = project.Config.Orchestrator
	}
	if role.Harness == "" || role.Harness == cfg.Harness {
		if model := strings.TrimSpace(role.AgentConfig.Model); model != "" {
			return model
		}
	}
	return strings.TrimSpace(project.Config.AgentConfig.Model)
}

// checkStartUsage refuses, before anything starts, a start a person or agent
// asked for on an account with no usage left. A start nobody waits on moves
// to the account with the most usage left when none was named, and otherwise
// starts and returns what to raise a notification about.
func (s *Service) checkStartUsage(ctx context.Context, cfg *ports.SpawnConfig, project domain.ProjectRecord) (*accountusage.Exhausted, error) {
	check := s.accountUsage.Check
	// A worker a controller placed here was checked by the controller, and a
	// moved conversation keeps its own account.
	if check == nil || cfg.Harness == "" || cfg.AccountUsage == domain.AccountUsageAllow || cfg.ControllerPlaced || cfg.Transfer != nil {
		return nil, nil
	}
	exhausted, err := check(ctx, cfg.Harness, cfg.AgentAccountID, startModel(*cfg, project), project.Config.Env)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Unknown usage never blocks a start.
		s.logAccountUsage(ctx, "account usage check failed", "harness", cfg.Harness, "error", err)
		return nil, nil
	}
	if exhausted == nil {
		return nil, nil
	}
	if cfg.AccountUsage == domain.AccountUsageGuard {
		return nil, exhausted.Error()
	}
	if cfg.AgentAccountID == "" && len(exhausted.Alternatives) > 0 {
		cfg.AgentAccountID = exhausted.Alternatives[0].AccountID
		s.logAccountUsage(ctx, "started on an account with usage left", "harness", cfg.Harness,
			"usedUp", exhausted.Account.AccountID, "account", cfg.AgentAccountID)
		return nil, nil
	}
	return exhausted, nil
}

// notifyUsedUpStart raises the notification of a start that went ahead on an
// account with no usage left.
func (s *Service) notifyUsedUpStart(ctx context.Context, rec domain.SessionRecord, exhausted *accountusage.Exhausted) {
	if exhausted == nil || s.accountUsage.Notify == nil || rec.ID == "" {
		return
	}
	s.accountUsage.Notify(context.WithoutCancel(ctx), rec, exhausted)
}

// prepareRestoreAccount moves a stopped session to the account a restore
// names, and refuses a restore a person or agent asked for on an account with
// no usage left, before the agent starts. undo puts a moved session back on
// its previous account, for a restore that then fails.
func (s *Service) prepareRestoreAccount(ctx context.Context, id domain.SessionID, picks RestoreSettings) (undo func(), err error) {
	undo = func() {}
	accountID := strings.TrimSpace(picks.AccountID)
	if accountID == "" && picks.AccountUsage == domain.AccountUsageAuto {
		return undo, nil
	}
	rec, found, err := s.store.GetSession(ctx, id)
	if err != nil {
		return undo, err
	}
	if !found {
		return undo, apierr.NotFound("SESSION_NOT_FOUND", "Session not found")
	}
	if !rec.IsTerminated {
		if accountID != "" || picks.AccountUsage == domain.AccountUsageAllow {
			return undo, apierr.Conflict("SESSION_RESTORE_ACCOUNT_LIVE",
				"Session "+string(id)+" is running: --account and --allow-exhausted-account apply only when restoring a stopped session. Move a running session to another account with ao account switch.",
				map[string]any{"sessionId": string(id)})
		}
		// Nothing restarts, so there is no account to check.
		return undo, nil
	}
	if accountID != "" {
		if s.accountUsage.Validate == nil || s.accountUsage.Rebind == nil {
			return undo, apierr.Invalid("SESSION_RESTORE_ACCOUNT_UNSUPPORTED", "This daemon cannot restore a session on another account", nil)
		}
		if err := s.accountUsage.Validate(ctx, rec.Harness, accountID); err != nil {
			return undo, toSpawnAPIError(err)
		}
	}
	var bound string
	if s.accountUsage.SessionAccount != nil {
		if current, err := s.accountUsage.SessionAccount(ctx, id, rec.Harness); err == nil {
			bound = current
		}
	}
	if picks.AccountUsage == domain.AccountUsageGuard && s.accountUsage.Check != nil {
		checked := accountID
		if checked == "" {
			checked = bound
		}
		if checked != "" {
			model := strings.TrimSpace(picks.Model)
			if model == "" {
				model = strings.TrimSpace(rec.Metadata.Model)
			}
			var env map[string]string
			if rec.ProjectID != "" {
				if project, err := s.requireProject(ctx, rec.ProjectID); err == nil {
					env = project.Config.Env
				}
			}
			exhausted, err := s.accountUsage.Check(ctx, rec.Harness, checked, model, env)
			if err != nil && ctx.Err() != nil {
				return undo, ctx.Err()
			}
			if exhausted != nil {
				return undo, exhausted.Error()
			}
		}
	}
	if accountID != "" && accountID != bound {
		if err := s.accountUsage.Rebind(ctx, id, rec.Harness, accountID); err != nil {
			return undo, toSpawnAPIError(err)
		}
		if bound != "" {
			undo = func() {
				back := context.WithoutCancel(ctx)
				if err := s.accountUsage.Rebind(back, id, rec.Harness, bound); err != nil {
					s.logAccountUsage(back, "restore failed; could not put the session back on its account", "session", id, "account", bound, "error", err)
				}
			}
		}
	}
	return undo, nil
}

func (s *Service) logAccountUsage(ctx context.Context, msg string, args ...any) {
	if s.logger != nil {
		s.logger.InfoContext(ctx, msg, args...)
	}
}

// NotifyRestoredUsage raises the notification of a session the daemon itself
// restored onto an account with no usage left. The session keeps its account:
// moving a live conversation is the account handoff's work, not a restore's.
func (s *Service) NotifyRestoredUsage(ctx context.Context, rec domain.SessionRecord) {
	hooks := s.accountUsage
	if hooks.Check == nil || hooks.SessionAccount == nil || hooks.Notify == nil || rec.Harness == "" {
		return
	}
	accountID, err := hooks.SessionAccount(ctx, rec.ID, rec.Harness)
	if err != nil || accountID == "" {
		return
	}
	var env map[string]string
	if rec.ProjectID != "" {
		if project, err := s.requireProject(ctx, rec.ProjectID); err == nil {
			env = project.Config.Env
		}
	}
	exhausted, err := hooks.Check(ctx, rec.Harness, accountID, strings.TrimSpace(rec.Metadata.Model), env)
	if err != nil || exhausted == nil {
		return
	}
	hooks.Notify(context.WithoutCancel(ctx), rec, exhausted)
}
