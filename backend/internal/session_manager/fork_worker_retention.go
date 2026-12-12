package sessionmanager

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

// DeleteSessionAndBranch permanently deletes a terminated session like
// DeleteSession, then its local branch. A branch git refuses to delete, such
// as one still checked out somewhere, is kept.
func (m *Manager) DeleteSessionAndBranch(ctx context.Context, id domain.SessionID, cleanup bool) error {
	rec, found, err := m.store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	repo, branch := "", ""
	if found {
		branch = strings.TrimSpace(rec.Metadata.Branch)
		repo = rec.Metadata.WorkspaceRepoPath
		if repo == "" {
			if project, err := m.loadProject(ctx, rec.ProjectID); err == nil {
				repo = project.Path
			}
		}
	}
	if err := m.DeleteSession(ctx, id, cleanup); err != nil {
		return err
	}
	m.deleteLocalBranch(ctx, id, repo, branch)
	return nil
}

func (m *Manager) deleteLocalBranch(ctx context.Context, id domain.SessionID, repo, branch string) {
	if repo == "" || branch == "" || strings.HasPrefix(branch, "-") {
		return
	}
	ref := "refs/heads/" + branch
	if aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "--quiet", ref).Run() != nil {
		return
	}
	if out, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "branch", "-D", branch).CombinedOutput(); err != nil {
		m.logger.Warn("delete: local branch kept", "sessionID", id, "branch", branch, "error", err, "output", strings.TrimSpace(string(out)))
	}
}
