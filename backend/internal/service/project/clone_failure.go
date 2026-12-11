package project

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

const (
	genericCloneFailure = "Could not clone this repository. Check the URL, your Git credentials, and your network connection."
	maxCloneReasonLines = 3
	maxCloneReasonRunes = 300
)

var (
	// urlUserinfo matches the user and password of a URL in git's output.
	urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s@]+@`)
	// secretToken matches forge access tokens git may echo.
	secretToken = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|glpat-[A-Za-z0-9_-]{16,})`)
	// gitMessagePrefix is the severity git puts before its own messages.
	gitMessagePrefix = regexp.MustCompile(`^(?i:fatal|error|warning):\s*`)
)

// cloneFailedError reports a failed clone with git's own reason, sanitized,
// and a hint at what to fix, so a clone run on another machine (a worker
// host) is not reduced to a generic message.
func cloneFailedError(remoteURL, stderr string) error {
	reason := cloneFailureReason(stderr)
	if reason == "" {
		return apierr.Invalid("GIT_CLONE_FAILED", genericCloneFailure, nil)
	}
	message := "Could not clone this repository: " + strings.TrimSuffix(reason, ".") + "."
	details := map[string]any{"reason": reason}
	if hint := cloneFailureHint(remoteURL, stderr); hint != "" {
		message += " " + hint
		details["hint"] = hint
	}
	return apierr.Invalid("GIT_CLONE_FAILED", message, details)
}

// cloneFailureReason keeps git's first meaningful lines of stderr, with
// credentials and tokens removed and the length bounded.
func cloneFailureReason(stderr string) string {
	var lines []string
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(sanitizeGitOutput(line))
		lower := strings.ToLower(line)
		if line == "" || strings.HasPrefix(lower, "cloning into") ||
			strings.HasPrefix(lower, "please make sure you have the correct access rights") ||
			lower == "and the repository exists." {
			continue
		}
		lines = append(lines, gitMessagePrefix.ReplaceAllString(line, ""))
		if len(lines) == maxCloneReasonLines {
			break
		}
	}
	reason := strings.Join(lines, "; ")
	if runes := []rune(reason); len(runes) > maxCloneReasonRunes {
		reason = string(runes[:maxCloneReasonRunes-1]) + "…"
	}
	return reason
}

// sanitizeGitOutput removes credentials, tokens and control characters from
// one line of git's output.
func sanitizeGitOutput(line string) string {
	line = urlUserinfo.ReplaceAllString(line, "${1}***@")
	line = secretToken.ReplaceAllString(line, "***")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, line)
}

// cloneFailureHint names the fix for the failures a user can act on.
func cloneFailureHint(remoteURL, stderr string) string {
	output := strings.ToLower(stderr)
	host := cloneURLHost(remoteURL)
	if host == "" {
		host = "the Git server"
	}
	switch {
	case strings.Contains(output, "permission denied (publickey") || strings.Contains(output, "permission denied, please try again"):
		return "git found no SSH key that " + host + " accepts. Add one, or clone the repository's https URL with Git credentials (for GitHub: gh auth login, then gh auth setup-git)."
	case strings.Contains(output, "host key verification failed"):
		return "The SSH host key of " + host + " is not trusted yet. Connect once with ssh to trust it, or clone the repository's https URL."
	case strings.Contains(output, "could not read username") || strings.Contains(output, "authentication failed") ||
		strings.Contains(output, "could not read password"):
		return "git has no https credentials for " + host + ". For GitHub, run gh auth login, then gh auth setup-git."
	case strings.Contains(output, "repository not found") || strings.Contains(output, "does not appear to be a git repository") ||
		strings.Contains(output, "' not found"):
		return "Check the URL, and that these Git credentials can read the repository."
	}
	return ""
}

// cloneURLHost returns the host name of an https, ssh or scp-style Git URL.
func cloneURLHost(raw string) string {
	if match := scpStyleGitHost.FindStringSubmatch(raw); len(match) == 2 {
		return match[1]
	}
	if parsed, err := url.Parse(raw); err == nil {
		return parsed.Hostname()
	}
	return ""
}

var scpStyleGitHost = regexp.MustCompile(`^[^/@:\s]+@([^/:\s]+):`)
