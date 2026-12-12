package workerhost

import (
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// SignIn states, as a health check last observed them on a host.
const (
	SignInSignedIn  = "signed_in"
	SignInSignedOut = "signed_out"
	SignInUnknown   = "unknown"
)

// githubSignInID names the GitHub sign-in among a host's sign-ins.
const githubSignInID = "github"

// SignIn is one sign-in a worker needs on a host: GitHub, or one of the coding
// agents installed there.
type SignIn struct {
	// ID is "github" or the coding agent's id, such as claude-code.
	ID    string `json:"id"`
	Label string `json:"label"`
	// State is signed_in, signed_out or unknown (the check failed or could not
	// tell).
	State string `json:"state"`
	// Fix is the command to run on the host to sign in, when one is known.
	Fix string `json:"fix,omitempty"`
}

// signInFixes are the commands that sign each in on a headless server. Codex
// uses its device flow, which needs no browser on the server.
var signInFixes = map[string]string{
	githubSignInID:                   "gh auth login",
	string(domain.HarnessClaudeCode): "claude auth login",
	string(domain.HarnessCodex):      "codex login --device-auth",
}

// signInLabels name the agents whose readiness snapshot carries no label.
var signInLabels = map[string]string{
	string(domain.HarnessClaudeCode): "Claude Code",
	string(domain.HarnessCodex):      "Codex",
}

func (r signInResult) state() string {
	switch r {
	case signedIn:
		return SignInSignedIn
	case signedOut:
		return SignInSignedOut
	}
	return SignInUnknown
}

// agentSignInOf is one installed agent's sign-in.
func agentSignInOf(id, label string, result signInResult) SignIn {
	if label == "" {
		label = signInLabels[id]
	}
	if label == "" {
		label = id
	}
	return SignIn{ID: id, Label: label, State: result.state(), Fix: signInFixes[id]}
}

// signInReason says which sign-ins a host is missing and how to fix them on
// it, such as "Sign in to GitHub and Claude Code on the server: run `gh auth
// login` and `claude auth login` there".
func signInReason(github, agent signInResult, agents []SignIn) string {
	var missing, fixes []string
	if github == signedOut {
		missing = append(missing, "GitHub")
		fixes = append(fixes, "`"+signInFixes[githubSignInID]+"`")
	}
	noAgent := false
	if agent == signedOut {
		// One signed-in agent is enough, so any of these fixes it.
		var labels, commands []string
		for _, a := range agents {
			if a.State != SignInSignedOut {
				continue
			}
			labels = append(labels, a.Label)
			if a.Fix != "" {
				commands = append(commands, "`"+a.Fix+"`")
			}
		}
		switch len(labels) {
		case 0:
			missing = append(missing, "a coding agent")
			noAgent = true
		case 1:
			missing = append(missing, labels[0])
		default:
			missing = append(missing, "a coding agent ("+strings.Join(labels, " or ")+")")
		}
		if len(commands) > 0 {
			fixes = append(fixes, strings.Join(commands, " or "))
		}
	}
	reason := "Sign in to " + strings.Join(missing, " and ") + " on the server"
	if len(fixes) > 0 {
		reason += ": run " + strings.Join(fixes, " and ") + " there"
	}
	if noAgent {
		reason += ". No coding agent is installed there; install one, such as Claude Code"
	}
	return reason
}

func (s *Service) setSignIns(name string, signIns []SignIn) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	if s.signIns == nil {
		s.signIns = map[string][]SignIn{}
	}
	if signIns == nil {
		delete(s.signIns, name)
		return
	}
	s.signIns[name] = signIns
}

func (s *Service) signInsOf(name string) []SignIn {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	return append([]SignIn(nil), s.signIns[name]...)
}
