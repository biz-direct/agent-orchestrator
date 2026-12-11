package workerhost

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

// gitCheckTimeout bounds each local git command of the check.
var gitCheckTimeout = 10 * time.Second

// preflightRemoteSpawn refuses a remote spawn that cannot start cleanly: server first, then project.
func (s *Service) preflightRemoteSpawn(ctx context.Context, c *client, host domain.WorkerHost, in SpawnInput) error {
	if err := s.refuseHostState(ctx, host); err != nil {
		return err
	}
	if err := s.requireProtocol(ctx, c, host.Name); err != nil {
		return err
	}
	local, err := s.projects.WorkerHostProject(ctx, in.LocalProjectID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(local.Repo) == "" {
		return apierr.Invalid("WORKER_HOST_PROJECT_HAS_NO_REMOTE",
			fmt.Sprintf("%s has no origin repository, so server %s cannot clone it. Add an origin remote and push the project, or run this session on this computer.", projectLabel(local), host.Name),
			map[string]any{"host": host.Name, "projectId": in.LocalProjectID})
	}
	return refuseUnpushed(ctx, host.Name, local, in)
}

func projectLabel(p LocalProject) string {
	if strings.TrimSpace(p.Name) != "" {
		return "Project " + p.Name
	}
	if strings.TrimSpace(p.ID) != "" {
		return "Project " + p.ID
	}
	return "The project"
}

// startBranches are the start branch and, if it exists here, the worker's own branch.
func startBranches(local LocalProject, in SpawnInput) []string {
	var branches []string
	add := func(name string) {
		name = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(name), "refs/heads/"), "origin/")
		if name == "" {
			return
		}
		for _, existing := range branches {
			if existing == name {
				return
			}
		}
		branches = append(branches, name)
	}
	base := in.BaseBranch
	if strings.TrimSpace(base) == "" {
		base = local.DefaultBranch
	}
	add(base)
	add(in.Branch)
	return branches
}

// refuseUnpushed refuses a start branch whose commits are not all on origin; it never pushes.
func refuseUnpushed(ctx context.Context, hostName string, local LocalProject, in SpawnInput) error {
	if strings.TrimSpace(local.Path) == "" {
		return nil
	}
	if !isDir(local.Path) {
		return nil
	}
	for _, branch := range startBranches(local, in) {
		count, exists, err := unpushedCommits(ctx, local.Path, branch)
		if err != nil || !exists || count == 0 {
			continue
		}
		commits := strconv.Itoa(count) + " commits that are"
		if count == 1 {
			commits = "a commit that is"
		}
		return apierr.Conflict("WORKER_HOST_BRANCH_NOT_PUSHED",
			fmt.Sprintf("Branch %s has %s not on origin, and a worker on server %s starts from what origin has. Push %s first (git push origin %s); AO does not push for you.",
				branch, commits, hostName, branch, branch),
			map[string]any{"host": hostName, "branch": branch, "unpushedCommits": count})
	}
	return nil
}

// unpushedCommits reads the last fetched state of origin and never contacts it.
func unpushedCommits(ctx context.Context, repo, branch string) (count int, exists bool, err error) {
	ref := "refs/heads/" + branch
	if !gitRefExists(ctx, repo, ref) {
		return 0, false, nil
	}
	out, err := runGit(ctx, repo, "rev-list", "--count", ref, "--not", "--remotes=origin")
	if err != nil {
		return 0, true, err
	}
	count, err = strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, true, errors.Errorf("read unpushed commit count %q: %w", strings.TrimSpace(string(out)), err)
	}
	return count, true, nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func gitRefExists(ctx context.Context, repo, ref string) bool {
	_, err := runGit(ctx, repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return err == nil
}

func runGit(ctx context.Context, repo string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitCheckTimeout)
	defer cancel()
	cmd := aoprocess.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=Never")
	out, err := cmd.Output()
	if err != nil {
		return out, errors.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// refuseHostState re-checks a host last seen unreachable or signed out, so a fixed host passes at once.
func (s *Service) refuseHostState(ctx context.Context, host domain.WorkerHost) error {
	health := host.Health
	if health.State == domain.WorkerHostStateUnreachable || health.State == domain.WorkerHostStateNeedsSignIn {
		health = s.checkHealth(ctx, host)
		s.recordHealth(ctx, host, health)
	}
	details := map[string]any{"host": host.Name, "reason": health.Reason}
	switch health.State {
	case domain.WorkerHostStateUnreachable:
		return apierr.New(apierr.KindUnavailable, "WORKER_HOST_UNREACHABLE",
			fmt.Sprintf("Server %s cannot be reached right now, so it cannot take new workers. %s.", host.Name, strings.TrimSuffix(health.Reason, ".")),
			details)
	case domain.WorkerHostStateNeedsSignIn:
		return apierr.Conflict("WORKER_HOST_NEEDS_SIGN_IN",
			fmt.Sprintf("Server %s cannot take new workers until it is signed in. %s, then try again.", host.Name, strings.TrimSuffix(health.Reason, ".")),
			details)
	}
	return nil
}
