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
	if err := s.refuseAgentSignIn(ctx, host, in.Harness); err != nil {
		return err
	}
	if err := s.requireProtocol(ctx, c, host.Name); err != nil {
		return err
	}
	return s.preflightProject(ctx, host.Name, in)
}

// preflightProject refuses a project a server cannot start a worker for.
func (s *Service) preflightProject(ctx context.Context, hostName string, in SpawnInput) error {
	host := domain.WorkerHost{Name: hostName}
	// The project's current origin, not the URL stored when it was added.
	local, err := s.localProject(ctx, in.LocalProjectID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(local.Repo) == "" {
		return apierr.Invalid("WORKER_HOST_PROJECT_HAS_NO_REMOTE",
			fmt.Sprintf("%s has no origin repository, so server %s cannot clone it. Add an origin remote and push the project, or run this session on this computer.", projectLabel(local), host.Name),
			map[string]any{"host": host.Name, "projectId": in.LocalProjectID})
	}
	if originHasCredentials(local.Repo) {
		return apierr.Invalid("WORKER_HOST_ORIGIN_HAS_CREDENTIALS",
			fmt.Sprintf("The origin URL of %s carries credentials, which AO never sends to server %s. Set origin to the plain https URL (git remote set-url origin <url>) and give the server its own Git credentials (gh auth login, then gh auth setup-git).", strings.TrimPrefix(projectLabel(local), "Project "), host.Name),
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

func branchName(name string) string {
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(name), "refs/heads/"), "origin/")
}

// refuseUnpushed refuses a start the server's clone cannot reproduce; it never pushes.
func refuseUnpushed(ctx context.Context, hostName string, local LocalProject, in SpawnInput) error {
	if strings.TrimSpace(local.Path) == "" || !isDir(local.Path) || !gitRefExists(ctx, local.Path, "HEAD") {
		return nil
	}
	base := branchName(in.BaseBranch)
	if base == "" {
		base = branchName(local.DefaultBranch)
	}
	if base != "" {
		// The server starts from origin/<base>, so that exact branch must be on origin.
		if !gitRefExists(ctx, local.Path, "refs/remotes/origin/"+base) {
			return apierr.Conflict("WORKER_HOST_BRANCH_NOT_PUSHED",
				fmt.Sprintf("Branch %s is not on origin, and a worker on server %s starts from origin/%s. Push %s first (git push origin %s), or fetch if it was pushed elsewhere; AO does not push for you.",
					base, hostName, base, base, base),
				map[string]any{"host": hostName, "branch": base, "onOrigin": false})
		}
		if err := refuseCommitsBeyond(ctx, hostName, local.Path, base, "refs/remotes/origin/"+base); err != nil {
			return err
		}
	}
	if worker := branchName(in.Branch); worker != "" && worker != base {
		return refuseCommitsBeyond(ctx, hostName, local.Path, worker, "--remotes=origin")
	}
	return nil
}

// refuseCommitsBeyond refuses a local branch with commits that upstream does not contain.
func refuseCommitsBeyond(ctx context.Context, hostName, repo, branch, upstream string) error {
	count, err := unpushedCommits(ctx, repo, branch, upstream)
	if err != nil || count == 0 {
		return nil //nolint:nilerr // a branch git cannot count is not refused
	}
	commits := strconv.Itoa(count) + " commits that are"
	if count == 1 {
		commits = "a commit that is"
	}
	return apierr.Conflict("WORKER_HOST_BRANCH_NOT_PUSHED",
		fmt.Sprintf("Branch %s has %s not on origin, and a worker on server %s starts from what origin has. Push %s first (git push origin %s); AO does not push for you.",
			branch, commits, hostName, branch, branch),
		map[string]any{"host": hostName, "branch": branch, "onOrigin": true, "unpushedCommits": count})
}

// unpushedCommits counts a local branch's commits that upstream lacks; 0 when the branch is not here.
func unpushedCommits(ctx context.Context, repo, branch, upstream string) (int, error) {
	ref := "refs/heads/" + branch
	if !gitRefExists(ctx, repo, ref) {
		return 0, nil
	}
	out, err := runGit(ctx, repo, "rev-list", "--count", ref, "--not", upstream)
	if err != nil {
		return 0, err
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, errors.Errorf("read unpushed commit count %q: %w", strings.TrimSpace(string(out)), err)
	}
	return count, nil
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

// refuseAgentSignIn refuses a spawn whose agent the last health check saw
// signed out on the host, naming that agent and how to sign it in there. It
// re-checks first, so a host signed in since passes at once. Only the host's
// own sign-in counts: this computer's agent accounts and logins never reach a
// server (the controller sends no credentials to a host), so a remote spawn
// never depends on them. An agent with no observed state (not checked yet, or
// left to the host's project default) is left to the host to judge.
func (s *Service) refuseAgentSignIn(ctx context.Context, host domain.WorkerHost, harness string) error {
	harness = strings.TrimSpace(harness)
	if harness == "" {
		return nil
	}
	if agent, ok := agentSignInFor(s.signInsOf(host.Name), harness); !ok || agent.State != SignInSignedOut {
		return nil
	}
	health := s.checkHealth(ctx, host)
	s.recordHealth(ctx, host, health)
	agent, ok := agentSignInFor(s.signInsOf(host.Name), harness)
	if !ok || agent.State != SignInSignedOut {
		return nil
	}
	return agentNeedsSignIn(host.Name, agent)
}

// agentSignInFor finds the sign-in of the coding agent harness among a host's
// sign-ins.
func agentSignInFor(signIns []SignIn, harness string) (SignIn, bool) {
	for _, signIn := range signIns {
		if signIn.ID == harness && signIn.ID != githubSignInID {
			return signIn, true
		}
	}
	return SignIn{}, false
}

// agentNeedsSignIn is the refusal of a worker whose agent is not signed in on
// the server, such as "Server vm cannot start a Codex worker until Codex is
// signed in there: run `codex login --device-auth` on the server, then try
// again."
func agentNeedsSignIn(hostName string, agent SignIn) error {
	message := fmt.Sprintf("Server %s cannot start a %s worker until %s is signed in there", hostName, agent.Label, agent.Label)
	if agent.Fix != "" {
		message += ": run `" + agent.Fix + "` on the server, then try again."
	} else {
		message += "; sign it in on the server, then try again."
	}
	details := map[string]any{"host": hostName, "agent": agent.ID, "agentLabel": agent.Label}
	if agent.Fix != "" {
		details["fix"] = agent.Fix
	}
	return apierr.Conflict("WORKER_HOST_NEEDS_SIGN_IN", message, details)
}

// hostAccountRefusals are a host daemon's own launch refusals that say an
// agent is not signed in there. Their messages send a person to Settings on
// the machine that answered, which for a remote spawn is the server, not this
// computer, so they are reported as the server needing a sign-in instead.
// A server from before controller-placed spawns skipped its account check
// still answers CODEX_ACCOUNT_AUTH_UNVERIFIED.
var hostAccountRefusals = map[string]bool{
	"CODEX_ACCOUNT_AUTH_UNVERIFIED":  true,
	"AGENT_ACCOUNT_DEFAULT_UNUSABLE": true,
}

// hostAccountRefusal turns a host's refusal for want of an agent sign-in into
// WORKER_HOST_NEEDS_SIGN_IN naming the agent. translated is false for any
// other error, which the caller reports as it is.
func hostAccountRefusal(hostName, harness string, err error) (translated bool, refusal error) {
	var remote *RemoteError
	if !errors.As(err, &remote) || !hostAccountRefusals[remote.Code] {
		return false, nil
	}
	if harness == "" && remote.Code == "CODEX_ACCOUNT_AUTH_UNVERIFIED" {
		harness = string(domain.HarnessCodex)
	}
	if harness == "" {
		return false, nil
	}
	refusal = agentNeedsSignIn(hostName, agentSignInOf(harness, "", signedOut))
	var api *apierr.Error
	if errors.As(refusal, &api) {
		api.Details["hostCode"] = remote.Code
	}
	return true, refusal
}
