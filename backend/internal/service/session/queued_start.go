package session

import (
	"context"
	"io/fs"
	"os"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// PreviewQueuedRoute is what Smart Routing would pick now for a queued start
// of project: the same read-only selector a new worker gets. A queued start
// pins no harness, model, effort or account (one that did was never refused
// for used-up accounts), so only its category and hints count.
func (s *Service) PreviewQueuedRoute(ctx context.Context, projectID domain.ProjectID, routing ports.WorkerRoutingInput) (domain.RoutePreviewResult, error) {
	project, err := s.requireProject(ctx, projectID)
	if err != nil {
		return domain.RoutePreviewResult{}, err
	}
	if s.routePreview == nil {
		return domain.RoutePreviewResult{Reason: "no_eligible_choice", Detail: "Smart Routing is not available."}, nil
	}
	input := smartrouting.PreviewInput{
		Category:            strings.TrimSpace(routing.Category),
		SuggestedCategory:   strings.TrimSpace(routing.SuggestedCategory),
		EffortHint:          routing.EffortHint,
		VerifyLaunchAccount: true,
	}
	if project.Config.Worker.Harness == "" && s.preferredAgent != nil {
		input.WorkerDefaultHarness = s.pickLaunchableProjectAgent
	}
	return s.routePreview(ctx, project, input)
}

// QueuedStartFacts are what a queued start checks just before it is made:
// its project, its issue and the session that asked for it. An issue whose
// state cannot be read does not block it.
func (s *Service) QueuedStartFacts(ctx context.Context, q domain.QueuedStart) (queuedstart.Facts, error) {
	var f queuedstart.Facts
	project, found, err := s.store.GetProject(ctx, string(q.ProjectID))
	if err != nil {
		return f, err
	}
	f.ProjectFound, f.ProjectArchived = found, found && !project.ArchivedAt.IsZero()
	if !found {
		return f, nil
	}
	if q.IssueID != "" {
		sessions, err := s.store.ListSessions(ctx, q.ProjectID)
		if err != nil {
			return f, err
		}
		for _, rec := range sessions {
			// A start that failed is no worker on the issue, and neither is a
			// session this queued start made itself.
			if rec.Kind == domain.KindWorker && !rec.IsTerminated && rec.IssueID == q.IssueID &&
				rec.ProvisionState.WithDefault() != domain.SessionProvisionFailed && !q.MadeSession(rec.ClientRequestID) {
				f.IssueWorker = rec.ID
				break
			}
		}
		if s.tracker != nil {
			if id, ok := s.trackerIDForIssue(ports.SpawnConfig{IssueID: q.IssueID, TrackerProvider: q.TrackerProvider}, project); ok {
				if issue, err := s.tracker.Get(ctx, id); err == nil {
					open := issue.State != domain.IssueDone && issue.State != domain.IssueCancelled
					f.IssueOpen = &open
				}
			}
		}
	}
	if q.ParentSessionID != "" {
		parent, found, err := s.store.GetSession(ctx, q.ParentSessionID)
		if err != nil {
			return f, err
		}
		f.ParentLive = found && !parent.IsTerminated
	}
	return f, nil
}

// EndDeadQueuedAttempt ends a session an earlier attempt of a queued start
// left as a failed start, so the person cannot start it again beside the
// attempt that runs. It is kept, and kept reports it, when it is not a failed
// start, or its worktree has uncommitted files or commits of its own, or
// that cannot be read.
func (s *Service) EndDeadQueuedAttempt(ctx context.Context, id domain.SessionID) (kept bool, err error) {
	rec, found, err := s.store.GetSession(ctx, id)
	if err != nil {
		return true, err
	}
	if !found || rec.IsTerminated {
		return false, nil
	}
	if rec.ProvisionState.WithDefault() != domain.SessionProvisionFailed || s.attemptHasWork(ctx, rec) {
		return true, nil
	}
	if _, err := s.Kill(ctx, id); err != nil {
		return true, err
	}
	return false, nil
}

// attemptHasWork reports work in a failed start's worktree: uncommitted or
// untracked files, or commits on its branch. A worktree that cannot be read
// counts as work.
func (s *Service) attemptHasWork(ctx context.Context, rec domain.SessionRecord) bool {
	path := strings.TrimSpace(rec.Metadata.WorkspacePath)
	if path == "" {
		return false
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return false
	}
	status, err := gitWorkspaceOutput(ctx, path, "status", "--porcelain")
	if err != nil || strings.TrimSpace(status) != "" {
		return true
	}
	if err := s.ReconcileSessionBranchState(ctx, rec.ID); err != nil {
		return true
	}
	current, found, err := s.store.GetSession(ctx, rec.ID)
	if err != nil || !found || current.BranchState == nil {
		return true
	}
	return current.BranchState.Commits > 0
}
