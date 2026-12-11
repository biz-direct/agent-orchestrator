package workerhost

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Which URL a worker host clones a project from.
//
// The host clones the project's current origin, read from its checkout at
// spawn time, so changing the origin takes effect without registering the
// project again. The URL stored at registration is used only when the
// checkout has no readable origin.
//
// A host is set up with https credentials (gh auth login, then gh auth
// setup-git) and usually has no SSH key. So an SSH origin on a known forge
// (GitHub, GitLab, Bitbucket), whose https URL names the same repository, is
// cloned over https first, and over the original SSH URL only when that
// fails, for a host that has an SSH key but no https credentials. Every
// other origin is cloned as it is.

// knownForges serve the same repository path over https and as SSH user git.
var knownForges = map[string]bool{"github.com": true, "gitlab.com": true, "bitbucket.org": true}

var scpOrigin = regexp.MustCompile(`^([^/@:\s]+)@([^/:\s]+):(.+)$`)

// localProject resolves a local project with its current origin URL.
func (s *Service) localProject(ctx context.Context, projectID string) (LocalProject, error) {
	local, err := s.projects.WorkerHostProject(ctx, projectID)
	if err != nil {
		return LocalProject{}, err
	}
	if origin := currentOrigin(ctx, local.Path); origin != "" {
		local.Repo = origin
	}
	return local, nil
}

// currentOrigin reads the origin URL configured in a checkout, as written
// (url.insteadOf rewrites on this computer are not the host's), or "".
func currentOrigin(ctx context.Context, path string) string {
	if strings.TrimSpace(path) == "" || !isDir(path) {
		return ""
	}
	out, err := runGit(ctx, path, "config", "--get", "remote.origin.url")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// cloneURLs lists the URLs to try, in order, to clone origin on a host.
func cloneURLs(origin string) []string {
	origin = strings.TrimSpace(origin)
	if https := forgeHTTPSURL(origin); https != "" {
		return []string{https, origin}
	}
	return []string{withoutHTTPUser(origin)}
}

// forgeHTTPSURL returns the https URL of an SSH origin on a known forge, or ""
// for any other origin.
func forgeHTTPSURL(origin string) string {
	var user, host, path string
	if match := scpOrigin.FindStringSubmatch(origin); len(match) == 4 && !strings.Contains(origin, "://") {
		user, host, path = match[1], match[2], match[3]
	} else if parsed, err := url.Parse(origin); err == nil && strings.EqualFold(parsed.Scheme, "ssh") && parsed.User != nil {
		if port := parsed.Port(); port != "" && port != "22" {
			return ""
		}
		user, host, path = parsed.User.Username(), parsed.Hostname(), parsed.Path
	} else {
		return ""
	}
	host = strings.ToLower(host)
	if user != "git" || !knownForges[host] {
		return ""
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	segments := strings.Split(path, "/")
	if len(segments) < 2 {
		return ""
	}
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." || strings.ContainsAny(segment, " \t\r\n?#%\\") {
			return ""
		}
	}
	return "https://" + host + "/" + path + ".git"
}

// isSSHURL reports whether a Git URL uses SSH, scp-style or ssh://.
func isSSHURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		return err == nil && (strings.EqualFold(parsed.Scheme, "ssh") || strings.EqualFold(parsed.Scheme, "git+ssh"))
	}
	return scpOrigin.MatchString(raw)
}

// tokenUsername matches a forge access token put where a URL's user goes.
var tokenUsername = regexp.MustCompile(`^(?:gh[pousr]_|github_pat_|glpat-)`)

// originHasCredentials reports whether an http(s) origin carries a secret: a
// password, or a token in place of the user. A plain user name, as in
// Bitbucket's and Azure DevOps' https clone URLs, is not one.
func originHasCredentials(origin string) bool {
	parsed, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || parsed.User == nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	if _, hasPassword := parsed.User.Password(); hasPassword {
		return true
	}
	return tokenUsername.MatchString(parsed.User.Username())
}

// withoutHTTPUser drops a plain user name from an http(s) URL. The host
// refuses a clone URL with a user in it and its credential helper supplies
// the login, as for any https URL.
func withoutHTTPUser(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User == nil {
		return raw
	}
	if scheme := strings.ToLower(parsed.Scheme); scheme != "http" && scheme != "https" {
		return raw
	}
	parsed.User = nil
	return parsed.String()
}

// cloneFailureHint adds what the controller knows about a failed clone that
// the host's own message may not say (an older host gives no reason).
func cloneFailureHint(host string, tried []string, hostMessage string) string {
	if len(tried) == 0 || !isSSHURL(tried[len(tried)-1]) || strings.Contains(hostMessage, "SSH key") {
		return ""
	}
	if len(tried) > 1 {
		return fmt.Sprintf("Server %s could not clone over https or SSH. Give it Git credentials: run gh auth login, then gh auth setup-git, on the server.", host)
	}
	return fmt.Sprintf("Server %s usually has no SSH key for this origin. Use an https origin and give the server Git credentials (gh auth login, then gh auth setup-git), or add an SSH key on it.", host)
}
