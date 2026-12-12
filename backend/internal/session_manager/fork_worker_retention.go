package sessionmanager

import (
	"context"
	"fmt"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

// DeleteSessionAndBranch permanently deletes a terminated session like
// DeleteSession, then its local branch. The branch is kept when it holds
// commits no remote has, or when git refuses to delete it; keptBranch then
// says why.
func (m *Manager) DeleteSessionAndBranch(ctx context.Context, id domain.SessionID, cleanup bool) (keptBranch string, err error) {
	rec, found, err := m.store.GetSession(ctx, id)
	if err != nil {
		return "", err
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
		return "", err
	}
	return m.deleteLocalBranch(ctx, id, repo, branch), nil
}

func (m *Manager) deleteLocalBranch(ctx context.Context, id domain.SessionID, repo, branch string) string {
	if repo == "" || branch == "" || strings.HasPrefix(branch, "-") {
		return ""
	}
	ref := "refs/heads/" + branch
	if aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "--quiet", ref).Run() != nil {
		return ""
	}
	out, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-list", "--count", ref, "--not", "--remotes").Output()
	if count := strings.TrimSpace(string(out)); err != nil || count != "0" {
		kept := fmt.Sprintf("branch %s kept: it has commits that are on no remote", branch)
		if err != nil {
			kept = fmt.Sprintf("branch %s kept: could not check it for commits on no remote", branch)
		}
		m.logger.Warn("delete: local branch kept", "sessionID", id, "branch", branch, "unpushed", count, "error", err)
		return kept
	}
	if out, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "branch", "-D", branch).CombinedOutput(); err != nil {
		m.logger.Warn("delete: local branch kept", "sessionID", id, "branch", branch, "error", err, "output", strings.TrimSpace(string(out)))
		return fmt.Sprintf("branch %s kept: git refused to delete it", branch)
	}
	return ""
}
