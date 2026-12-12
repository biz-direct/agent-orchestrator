package sessionmanager

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

type retentionPRStore interface {
	ListPRsBySession(ctx context.Context, id domain.SessionID) ([]domain.PullRequest, error)
}

// DeleteSessionAndBranch permanently deletes a terminated session, then deletes its local branch if pushed or merged.
func (m *Manager) DeleteSessionAndBranch(ctx context.Context, id domain.SessionID, cleanup bool) (keptBranch string, err error) {
	rec, found, err := m.store.GetSession(ctx, id)
	if err != nil {
		return "", err
	}
	repo, branch := "", ""
	var prs []domain.PullRequest
	if found {
		branch = strings.TrimSpace(rec.Metadata.Branch)
		repo = rec.Metadata.WorkspaceRepoPath
		if repo == "" {
			if project, err := m.loadProject(ctx, rec.ProjectID); err == nil {
				repo = project.Path
			}
		}
		if store, ok := m.store.(retentionPRStore); ok && branch != "" {
			tracked, err := store.ListPRsBySession(ctx, id)
			if err != nil {
				m.logger.Warn("delete: could not read pull requests", "sessionID", id, "error", err)
			} else {
				prs = tracked
			}
		}
	}
	if err := m.DeleteSession(ctx, id, cleanup); err != nil {
		return "", err
	}
	return m.deleteLocalBranch(ctx, id, repo, branch, prs), nil
}

func (m *Manager) deleteLocalBranch(ctx context.Context, id domain.SessionID, repo, branch string, prs []domain.PullRequest) string {
	if repo == "" || branch == "" || strings.HasPrefix(branch, "-") {
		return ""
	}
	ref := "refs/heads/" + branch
	if aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "--quiet", ref).Run() != nil {
		return ""
	}
	out, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-list", "--count", ref, "--not", "--remotes").Output()
	count := strings.TrimSpace(string(out))
	merged := false
	if err == nil && count != "0" && len(prs) > 0 {
		head, headErr := aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "--quiet", ref).Output()
		err = headErr
		if err == nil {
			tip := strings.TrimSpace(string(head))
			merged = slices.ContainsFunc(prs, func(pr domain.PullRequest) bool {
				return pr.Merged && pr.SourceBranch == branch && pr.HeadSHA == tip
			})
		}
	}
	if err != nil || count != "0" && !merged {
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
