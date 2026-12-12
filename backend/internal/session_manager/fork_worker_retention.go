package sessionmanager

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

type retentionPRStore interface {
	ListPRsBySession(ctx context.Context, id domain.SessionID) ([]domain.PullRequest, error)
}

// DeleteSessionAndBranch permanently deletes a terminated session, then deletes its local branch if the work is on a remote.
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
	head, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	onRemote, err := workerBranchOnRemote(ctx, repo, branch, strings.TrimSpace(string(head)), prs)
	if err != nil || !onRemote {
		kept := fmt.Sprintf("branch %s kept: it has commits that are on no remote", branch)
		if err != nil {
			kept = fmt.Sprintf("branch %s kept: could not check it for commits on no remote", branch)
		}
		m.logger.Warn("delete: local branch kept", "sessionID", id, "branch", branch, "error", err)
		return kept
	}
	current, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil || !bytes.Equal(current, head) {
		m.logger.Warn("delete: could not verify local branch is unchanged", "sessionID", id, "branch", branch, "error", err)
		return fmt.Sprintf("branch %s kept: could not verify that it stayed unchanged during the check", branch)
	}
	if out, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "branch", "-D", branch).CombinedOutput(); err != nil {
		m.logger.Warn("delete: local branch kept", "sessionID", id, "branch", branch, "error", err, "output", strings.TrimSpace(string(out)))
		return fmt.Sprintf("branch %s kept: git refused to delete it", branch)
	}
	return ""
}

func workerBranchOnRemote(ctx context.Context, repo, branch, tip string, prs []domain.PullRequest) (bool, error) {
	var merged bool
	var mergeCommits []string
	for _, pr := range prs {
		if !pr.Merged || pr.SourceBranch != branch || pr.HeadSHA != tip {
			continue
		}
		merged = true
		if pr.MergeCommitSHA != "" {
			mergeCommits = append(mergeCommits, pr.MergeCommitSHA)
		}
	}
	if !merged {
		out, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-list", "--count", tip, "--not", "--remotes").Output()
		return strings.TrimSpace(string(out)) == "0", err
	}

	fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	fetch := aoprocess.CommandContext(fetchCtx, "git", "-C", repo, "-c", "core.hooksPath="+os.DevNull,
		"fetch", "--atomic", "--prune", "--no-tags", "--no-prune-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--no-auto-maintenance",
		"origin", "+refs/heads/*:refs/remotes/origin/*")
	fetch.Env = append(fetch.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=Never")
	aoprocess.ConfigureTreeCancellation(fetch)
	if err := fetch.Run(); err != nil {
		return false, errors.Errorf("refresh origin before branch cleanup: %w", err)
	}

	args := []string{"--no-replace-objects", "-C", repo, "for-each-ref", "--count=1", "--format=%(refname)", "--contains=" + tip}
	for _, commit := range mergeCommits {
		args = append(args, "--contains="+commit)
	}
	out, err := aoprocess.CommandContext(ctx, "git", append(args, "refs/remotes/origin/")...).Output()
	return len(out) > 0, err
}
