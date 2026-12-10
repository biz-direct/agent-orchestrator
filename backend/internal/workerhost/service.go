package workerhost

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// RemoteProjectsDir is where a worker host clones projects it runs workers for.
const RemoteProjectsDir = "~/ao-projects"

// relayInterval is how often worker hosts are polled for new reports.
const relayInterval = 10 * time.Second

var (
	hostNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	tokenPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// LocalProject is what a worker host needs to know about a local project.
type LocalProject struct {
	ID   string
	Name string
	Repo string
}

// Projects resolves a local project by id.
type Projects interface {
	WorkerHostProject(ctx context.Context, projectID string) (LocalProject, error)
}

// Orchestrators delivers a message to the local project's live orchestrator.
// It reports false, with no error, when the project has none right now.
type Orchestrators interface {
	DeliverToOrchestrator(ctx context.Context, projectID, message string) (bool, error)
}

// Deps configures a Service.
type Deps struct {
	// StatePath is the owner-only JSON file holding hosts and credentials.
	StatePath string
	// LocalHostID identifies this daemon to a worker host at pairing.
	LocalHostID   string
	Projects      Projects
	Orchestrators Orchestrators
	HTTP          *http.Client
	Now           func() time.Time
	Log           *slog.Logger
}

// Service pairs worker hosts and runs worker sessions on them.
type Service struct {
	store         *store
	localHostID   string
	projects      Projects
	orchestrators Orchestrators
	http          *http.Client
	now           func() time.Time
	log           *slog.Logger
}

// New constructs a Service.
func New(d Deps) *Service {
	if d.HTTP == nil {
		// No client-wide timeout: each call sets its own (requestTimeout,
		// reportListTimeout, or none for Setup calls; see client).
		d.HTTP = &http.Client{}
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Service{
		store: newStore(d.StatePath), localHostID: d.LocalHostID, projects: d.Projects,
		orchestrators: d.Orchestrators, http: d.HTTP, now: d.Now, log: d.Log,
	}
}

// HostView is a paired host without its credential.
type HostView struct {
	Name    string    `json:"name"`
	URL     string    `json:"url"`
	HostID  string    `json:"hostId"`
	AddedAt time.Time `json:"addedAt"`
}

func viewOf(h Host) HostView {
	return HostView{Name: h.Name, URL: h.URL, HostID: h.HostID, AddedAt: h.AddedAt}
}

// PairInput is one pairing request: the host's address and the connection
// password its `ao remote-host status` prints.
type PairInput struct {
	Name     string
	URL      string
	Password string
}

// Pair verifies the host, exchanges the connection password for a scoped
// credential, and saves the host. The password itself is not stored.
func (s *Service) Pair(ctx context.Context, in PairInput) (HostView, error) {
	name := strings.TrimSpace(in.Name)
	if !hostNamePattern.MatchString(name) {
		return HostView{}, apierr.Invalid("WORKER_HOST_NAME_INVALID", "Name must be 1-32 lowercase letters, digits or hyphens, starting with a letter or digit", nil)
	}
	base, err := normalizeHostURL(in.URL)
	if err != nil {
		return HostView{}, err
	}
	if in.Password == "" {
		return HostView{}, apierr.Invalid("WORKER_HOST_PASSWORD_REQUIRED", "The host's connection password is required", nil)
	}

	var identity struct {
		HostID     string `json:"hostId"`
		APIVersion int    `json:"apiVersion"`
	}
	probe := &client{http: s.http, base: base, timeout: requestTimeout}
	if err := probe.do(ctx, http.MethodGet, "/api/v1/identity", nil, nil, &identity); err != nil {
		return HostView{}, apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not reach an AO daemon at that address: "+err.Error())
	}
	if identity.HostID == "" || identity.APIVersion != 1 {
		return HostView{}, apierr.Conflict("WORKER_HOST_INCOMPATIBLE", "The host runs an incompatible AO version", nil)
	}
	if identity.HostID == s.localHostID {
		return HostView{}, apierr.Invalid("WORKER_HOST_IS_LOCAL", "That address is this computer", nil)
	}

	var issued struct {
		HostID string `json:"hostId"`
		Token  string `json:"token"`
	}
	pairing := &client{http: s.http, base: base, bearer: in.Password, hostID: identity.HostID, timeout: requestTimeout}
	headers := map[string]string{"X-AO-Account-ID": "controller:" + s.localHostID}
	if err := pairing.do(ctx, http.MethodPost, "/api/v1/remote-host/account-token", headers, nil, &issued); err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) && (remote.Status == http.StatusUnauthorized || remote.Status == http.StatusForbidden) {
			return HostView{}, apierr.Forbidden("WORKER_HOST_PASSWORD_REJECTED", "The host rejected the connection password")
		}
		return HostView{}, apierr.Unavailable("WORKER_HOST_PAIRING_FAILED", "Pairing failed: "+err.Error())
	}
	if issued.HostID != identity.HostID || !tokenPattern.MatchString(issued.Token) {
		return HostView{}, apierr.Unavailable("WORKER_HOST_PAIRING_FAILED", "The host returned an invalid credential")
	}

	host := Host{Name: name, URL: base, HostID: identity.HostID, Token: issued.Token, AddedAt: s.now().UTC()}
	err = s.store.update(func(st *state) error {
		for i, existing := range st.Hosts {
			if existing.Name == name {
				if existing.HostID != host.HostID {
					return apierr.Conflict("WORKER_HOST_NAME_TAKEN", "Another host is already saved under that name", nil)
				}
				host.AddedAt = existing.AddedAt
				st.Hosts[i] = host
				return nil
			}
		}
		st.Hosts = append(st.Hosts, host)
		return nil
	})
	if err != nil {
		return HostView{}, err
	}
	return viewOf(host), nil
}

func normalizeHostURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
		return "", apierr.Invalid("WORKER_HOST_URL_INVALID", "Address must be an http or https URL such as http://192.168.1.20:3011", nil)
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}

// List returns the paired hosts.
func (s *Service) List(_ context.Context) ([]HostView, error) {
	st, err := s.store.read()
	if err != nil {
		return nil, err
	}
	views := make([]HostView, len(st.Hosts))
	for i, h := range st.Hosts {
		views[i] = viewOf(h)
	}
	return views, nil
}

// Remove forgets a host and what this daemon recorded about it. Sessions on
// the host keep running; it does not contact the host.
func (s *Service) Remove(_ context.Context, name string) error {
	return s.store.update(func(st *state) error {
		if _, ok := st.host(name); !ok {
			return apierr.NotFound("WORKER_HOST_NOT_FOUND", "Unknown worker host")
		}
		st.Hosts = filter(st.Hosts, func(h Host) bool { return h.Name != name })
		st.Projects = filter(st.Projects, func(p ProjectLink) bool { return p.Host != name })
		st.Sessions = filter(st.Sessions, func(r RemoteSession) bool { return r.Host != name })
		delete(st.RelayedReports, name)
		return nil
	})
}

func filter[T any](items []T, keep func(T) bool) []T {
	out := items[:0:0]
	for _, item := range items {
		if keep(item) {
			out = append(out, item)
		}
	}
	return out
}

func (s *Service) clientFor(name string) (*client, Host, error) {
	st, err := s.store.read()
	if err != nil {
		return nil, Host{}, err
	}
	host, ok := st.host(name)
	if !ok {
		return nil, Host{}, apierr.NotFound("WORKER_HOST_NOT_FOUND", "Unknown worker host")
	}
	return &client{http: s.http, base: host.URL, bearer: host.Token, hostID: host.HostID, timeout: requestTimeout}, host, nil
}

// SpawnInput describes a worker to start on a host for a local project.
type SpawnInput struct {
	Host           string
	LocalProjectID string
	DisplayName    string
	Prompt         string
	Harness        string
	Model          string
	Mode           string
	Branch         string
}

// SessionView is a worker session as its host reports it.
type SessionView struct {
	Host        string `json:"host"`
	ID          string `json:"id"`
	ProjectID   string `json:"projectId"`
	DisplayName string `json:"displayName,omitempty"`
	Status      string `json:"status,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Harness     string `json:"harness,omitempty"`
}

type remoteSession struct {
	ID          string `json:"id"`
	ProjectID   string `json:"projectId"`
	DisplayName string `json:"displayName"`
	Status      string `json:"status"`
	Branch      string `json:"branch"`
	Harness     string `json:"harness"`
}

func (r remoteSession) view(host string) SessionView {
	return SessionView{Host: host, ID: r.ID, ProjectID: r.ProjectID, DisplayName: r.DisplayName, Status: r.Status, Branch: r.Branch, Harness: r.Harness}
}

// Spawn starts a worker on the host. On first use for a project it clones the
// project's origin repository there. The worker branches from what origin
// has: commits that exist only on this computer are not visible to it.
func (s *Service) Spawn(ctx context.Context, in SpawnInput) (SessionView, error) {
	c, host, err := s.clientFor(in.Host)
	if err != nil {
		return SessionView{}, err
	}
	if strings.TrimSpace(in.LocalProjectID) == "" {
		return SessionView{}, apierr.Invalid("WORKER_HOST_PROJECT_REQUIRED", "A project is required", nil)
	}
	remoteProjectID, err := s.ensureRemoteProject(ctx, c, host, in.LocalProjectID)
	if err != nil {
		return SessionView{}, err
	}

	request := map[string]any{
		"clientRequestId": uuid.NewString(),
		"projectId":       remoteProjectID,
		"kind":            "worker",
	}
	for key, value := range map[string]string{
		"displayName": in.DisplayName, "prompt": in.Prompt, "harness": in.Harness,
		"model": in.Model, "mode": in.Mode, "branch": in.Branch,
	} {
		if strings.TrimSpace(value) != "" {
			request[key] = value
		}
	}
	var spawned struct {
		Session remoteSession `json:"session"`
	}
	if err := c.setupCall().do(ctx, http.MethodPost, "/api/v1/sessions", nil, request, &spawned); err != nil {
		return SessionView{}, remoteFailure("WORKER_HOST_SPAWN_FAILED", "The host could not start the worker", err)
	}
	if spawned.Session.ID == "" {
		return SessionView{}, apierr.Unavailable("WORKER_HOST_SPAWN_FAILED", "The host did not return a session")
	}
	record := RemoteSession{
		Host: host.Name, SessionID: spawned.Session.ID, RemoteProjectID: remoteProjectID,
		LocalProjectID: in.LocalProjectID, DisplayName: in.DisplayName, CreatedAt: s.now().UTC(),
	}
	if err := s.store.update(func(st *state) error {
		st.Sessions = append(st.Sessions, record)
		return nil
	}); err != nil {
		return SessionView{}, err
	}
	return spawned.Session.view(host.Name), nil
}

// ensureRemoteProject returns the host's project for a local project, cloning
// the origin repository on the host the first time.
func (s *Service) ensureRemoteProject(ctx context.Context, c *client, host Host, localProjectID string) (string, error) {
	st, err := s.store.read()
	if err != nil {
		return "", err
	}
	if link, ok := st.projectLink(host.Name, localProjectID); ok {
		return link.RemoteProjectID, nil
	}
	local, err := s.projects.WorkerHostProject(ctx, localProjectID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(local.Repo) == "" {
		return "", apierr.Invalid("WORKER_HOST_PROJECT_HAS_NO_REMOTE", "The project has no origin repository, so a worker host cannot clone it", nil)
	}

	remoteID, err := s.findRemoteProject(ctx, c, local.Repo)
	if err != nil {
		return "", err
	}
	if remoteID == "" {
		var cloned struct {
			Project struct {
				ID string `json:"id"`
			} `json:"project"`
		}
		body := map[string]any{"remoteUrl": local.Repo, "destinationParent": RemoteProjectsDir}
		if err := c.setupCall().do(ctx, http.MethodPost, "/api/v1/projects/clone", nil, body, &cloned); err != nil {
			return "", remoteFailure("WORKER_HOST_PROJECT_FAILED", "The host could not clone the project", err)
		}
		remoteID = cloned.Project.ID
	}
	if remoteID == "" {
		return "", apierr.Unavailable("WORKER_HOST_PROJECT_FAILED", "The host did not return a project")
	}
	link := ProjectLink{Host: host.Name, LocalProjectID: localProjectID, RemoteProjectID: remoteID}
	if err := s.store.update(func(st *state) error {
		if _, ok := st.projectLink(host.Name, localProjectID); !ok {
			st.Projects = append(st.Projects, link)
		}
		return nil
	}); err != nil {
		return "", err
	}
	return remoteID, nil
}

// findRemoteProject returns the id of the host project whose origin is repo,
// or "" when there is none. The project list carries no origin, so each
// listed project's details are read to compare it.
func (s *Service) findRemoteProject(ctx context.Context, c *client, repo string) (string, error) {
	var listed struct {
		Projects []struct {
			ID string `json:"id"`
		} `json:"projects"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/projects", nil, nil, &listed); err != nil {
		return "", remoteFailure("WORKER_HOST_PROJECT_FAILED", "Could not list the host's projects", err)
	}
	for _, project := range listed.Projects {
		if project.ID == "" {
			continue
		}
		var detail struct {
			Project struct {
				ID   string `json:"id"`
				Repo string `json:"repo"`
			} `json:"project"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(project.ID), nil, nil, &detail); err != nil {
			// A project the host cannot describe (degraded, removed meanwhile)
			// is not a match; it must not block finding the right one.
			s.log.Debug("worker hosts: read host project", "project", project.ID, "error", err)
			continue
		}
		if sameRepo(detail.Project.Repo, repo) {
			return project.ID, nil
		}
	}
	return "", nil
}

// sameRepo reports whether two origin URLs name the same repository. Case, a
// trailing ".git" or slash, the transport (https, ssh, scp-style git@host:path)
// and credentials or ports in the address are ignored.
func sameRepo(a, b string) bool {
	na, nb := repoKey(a), repoKey(b)
	return na != "" && na == nb
}

// defaultGitPorts maps each Git URL scheme to its default port.
var defaultGitPorts = map[string]string{"https": "443", "http": "80", "ssh": "22", "git": "9418"}

// repoKey reduces an origin URL to "host/path" in lower case, keeping a
// non-default port as "host:port/path".
func repoKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var host, path string
	if parsed, err := url.Parse(raw); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		host, path = parsed.Hostname(), parsed.Path
		// Only a scheme's default port is dropped, so ssh://host:22 and
		// https://host:443 still match git@host:, while two services on the
		// same host name with explicit ports stay distinct.
		if port := parsed.Port(); port != "" && port != defaultGitPorts[strings.ToLower(parsed.Scheme)] {
			host += ":" + port
		}
	} else if at := strings.Index(raw, "@"); at >= 0 && strings.Contains(raw[at:], ":") && !strings.Contains(raw, "://") {
		// scp-style: user@host:owner/repo
		host, path, _ = strings.Cut(raw[at+1:], ":")
	} else {
		return strings.ToLower(strings.TrimSuffix(strings.TrimRight(raw, "/"), ".git"))
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	return strings.ToLower(host + "/" + path)
}

func remoteFailure(code, message string, err error) error {
	var remote *RemoteError
	if errors.As(err, &remote) {
		detail := remote.Message
		if detail == "" {
			detail = fmt.Sprintf("status %d", remote.Status)
		}
		if remote.Status == http.StatusNotFound {
			return apierr.NotFound(code, message+": "+detail)
		}
		if remote.Status >= 400 && remote.Status < 500 {
			return apierr.Conflict(code, message+": "+detail, nil)
		}
		return apierr.Unavailable(code, message+": "+detail)
	}
	return apierr.Unavailable(code, message+": "+err.Error())
}

// Sessions lists the workers this daemon started on the host, with the
// host's current status for each.
func (s *Service) Sessions(ctx context.Context, name string) ([]SessionView, error) {
	c, host, err := s.clientFor(name)
	if err != nil {
		return nil, err
	}
	st, err := s.store.read()
	if err != nil {
		return nil, err
	}
	var listed struct {
		Sessions []remoteSession `json:"sessions"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/sessions", nil, nil, &listed); err != nil {
		return nil, remoteFailure("WORKER_HOST_SESSIONS_FAILED", "Could not list the host's sessions", err)
	}
	views := []SessionView{}
	for _, session := range listed.Sessions {
		if _, ok := st.session(host.Name, session.ID); ok {
			views = append(views, session.view(host.Name))
		}
	}
	return views, nil
}

func (s *Service) ownedSession(name, sessionID string) (*client, error) {
	c, host, err := s.clientFor(name)
	if err != nil {
		return nil, err
	}
	st, err := s.store.read()
	if err != nil {
		return nil, err
	}
	if _, ok := st.session(host.Name, sessionID); !ok {
		return nil, apierr.NotFound("WORKER_HOST_SESSION_NOT_FOUND", "This computer did not start that session on the host")
	}
	return c, nil
}

// Send delivers a message to a worker on the host.
func (s *Service) Send(ctx context.Context, name, sessionID, message string) error {
	if strings.TrimSpace(message) == "" {
		return apierr.Invalid("WORKER_HOST_MESSAGE_REQUIRED", "A message is required", nil)
	}
	c, err := s.ownedSession(name, sessionID)
	if err != nil {
		return err
	}
	if err := c.do(ctx, http.MethodPost, sessionPath(sessionID, "send"), nil, map[string]any{"message": message}, nil); err != nil {
		return remoteFailure("WORKER_HOST_SEND_FAILED", "The host could not deliver the message", err)
	}
	return nil
}

// Kill terminates a worker on the host: its agent stops and its worktree is
// removed, while its branch is kept so it can be restored.
func (s *Service) Kill(ctx context.Context, name, sessionID string) error {
	c, err := s.ownedSession(name, sessionID)
	if err != nil {
		return err
	}
	if err := c.do(ctx, http.MethodPost, sessionPath(sessionID, "kill"), nil, struct{}{}, nil); err != nil {
		return remoteFailure("WORKER_HOST_KILL_FAILED", "The host could not terminate the session", err)
	}
	return nil
}

// Restore brings a terminated worker back on the host.
func (s *Service) Restore(ctx context.Context, name, sessionID string) error {
	c, err := s.ownedSession(name, sessionID)
	if err != nil {
		return err
	}
	if err := c.setupCall().do(ctx, http.MethodPost, sessionPath(sessionID, "restore"), nil, struct{}{}, nil); err != nil {
		return remoteFailure("WORKER_HOST_RESTORE_FAILED", "The host could not restore the session", err)
	}
	return nil
}
