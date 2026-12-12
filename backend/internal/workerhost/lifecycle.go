package workerhost

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// remoteTerminateOnPRMerge is whether a new remote worker ends once its PR
// work is over: its PRs merged, or all closed without merging (the worker
// host applies both, see lifecycle.sessionComplete). The server decides when;
// this computer decides whether, so the value is always sent and the server's
// own project and daemon defaults never apply.
//
// The order is the one a local worker follows (an explicit choice, then the
// project's setting, then this computer's daemon-wide default), except the
// last resort is true instead of false: a remote worker holds one of the
// server's limited slots, and #78 destroys it once its PR is merged or
// closed. An explicit false anywhere keeps it alive until it is killed.
func (s *Service) remoteTerminateOnPRMerge(ctx context.Context, in SpawnInput) (bool, error) {
	if in.TerminateOnPRMerge != nil {
		return *in.TerminateOnPRMerge, nil
	}
	local, err := s.projects.WorkerHostProject(ctx, in.LocalProjectID)
	if err != nil {
		return false, err
	}
	if v := projectTerminateOnPRMerge(local.Config); v != nil {
		return *v, nil
	}
	if s.terminateDefault != nil {
		return *s.terminateDefault, nil
	}
	return true, nil
}

// projectTerminateOnPRMerge is a project's own setting for its workers, in
// the precedence the session manager resolves it, or nil when it sets none.
func projectTerminateOnPRMerge(cfg domain.ProjectConfig) *bool {
	for _, v := range []*bool{cfg.Worker.AgentConfig.TerminateOnPRMerge, cfg.TerminateOnPRMerge, cfg.AgentConfig.TerminateOnPRMerge} {
		if v != nil {
			return v
		}
	}
	return nil
}
