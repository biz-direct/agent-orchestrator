package workerhost

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// RemoteProjectsDir is where a worker host clones projects it runs workers for.
const RemoteProjectsDir = "~/ao-projects"

// Variables so tests can shorten them.
var (
	// relayInterval is how often worker hosts are polled for new reports.
	relayInterval = 10 * time.Second
	// healthInterval is how often each worker host's health is checked.
	healthInterval = 30 * time.Second
)

var (
	hostNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	tokenPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// reservedHostNames are placement keywords: "local" is this computer and
	// "default" follows the global setting.
	reservedHostNames = map[string]bool{"local": true, "default": true}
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
	Registry Registry
	// CredentialsPath is the owner-only file holding each host's scoped
	// credential.
	CredentialsPath string
	// LocalHostID identifies this daemon to a worker host at pairing.
	LocalHostID string
	// Version is this daemon's release, named in the command that updates a
	// host that needs an update. Empty for a development build.
	Version       string
	Projects      Projects
	Orchestrators Orchestrators
	HTTP          *http.Client
	Now           func() time.Time
	Log           *slog.Logger
}

// Service pairs worker hosts, tracks their health and runs worker sessions on
// them.
type Service struct {
	registry      Registry
	credentials   *credentials
	localHostID   string
	version       string
	projects      Projects
	orchestrators Orchestrators
	http          *http.Client
	now           func() time.Time
	log           *slog.Logger
	// pairMu serializes pairing, settings changes and removal, which read a
	// host and then write it.
	pairMu sync.Mutex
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
		registry: d.Registry, credentials: &credentials{path: d.CredentialsPath}, localHostID: d.LocalHostID,
		version: d.Version, projects: d.Projects, orchestrators: d.Orchestrators, http: d.HTTP, now: d.Now, log: d.Log,
	}
}

// HostView is a paired host with its settings and last known health, without
// its credential.
type HostView struct {
	Name              string                 `json:"name"`
	URL               string                 `json:"url"`
	HostID            string                 `json:"hostId"`
	AddedAt           time.Time              `json:"addedAt"`
	State             domain.WorkerHostState `json:"state"`
	StateReason       string                 `json:"stateReason,omitempty"`
	LiveWorkers       int                    `json:"liveWorkers"`
	CheckedAt         *time.Time             `json:"checkedAt,omitempty"`
	WorkerLimit       int                    `json:"workerLimit"`
	RetentionDays     int                    `json:"retentionDays"`
	IdleNoticeMinutes int                    `json:"idleNoticeMinutes"`
	// ProtocolVersion is the worker-host protocol the host last announced; 0
	// for a release from before protocol versions.
	ProtocolVersion int `json:"protocolVersion"`
	// UpdateCommand, set only when the host needs an update and is behind this
	// computer, is the command to run on the host to install this computer's
	// release. A host on a newer protocol gets none: this computer is the one
	// to update.
	UpdateCommand string `json:"updateCommand,omitempty"`
}

// view is viewOf with the command that updates a host that is behind.
func (s *Service) view(h domain.WorkerHost) HostView {
	v := viewOf(h)
	if v.State == domain.WorkerHostStateNeedsUpdate && hostIsBehind(v.ProtocolVersion) {
		v.UpdateCommand = UpdateCommand(s.version)
	}
	return v
}

func viewOf(h domain.WorkerHost) HostView {
	state := h.Health.State
	if state == "" {
		state = domain.WorkerHostStateUnknown
	}
	return HostView{
		Name: h.Name, URL: h.URL, HostID: h.HostID, AddedAt: h.AddedAt,
		State: state, StateReason: h.Health.Reason, LiveWorkers: h.Health.LiveWorkers, CheckedAt: h.Health.CheckedAt,
		WorkerLimit: h.Settings.WorkerLimit, RetentionDays: h.Settings.RetentionDays, IdleNoticeMinutes: h.Settings.IdleNoticeMinutes,
		ProtocolVersion: h.Health.ProtocolVersion,
	}
}

// PairInput is one pairing request: the host's LAN address and the connection
// password its `ao remote-host status` prints.
type PairInput struct {
	Name     string
	URL      string
	Password string
	// WorkerLimit, when set, is the host's worker limit; otherwise a new host
	// gets the default and a paired one keeps its own.
	WorkerLimit *int
}

type identityResponse struct {
	HostID     string `json:"hostId"`
	APIVersion int    `json:"apiVersion"`
	// WorkerHostProtocol is absent (0) on a release from before protocol
	// versions; see ProtocolSupported.
	WorkerHostProtocol int `json:"workerHostProtocol"`
}

// Pair verifies the host, exchanges the connection password for a scoped
// credential, saves the host and checks its health. The password itself is
// not stored. A host holds one scoped credential, so pairing it again (from
// here or from another computer) replaces the earlier one.
func (s *Service) Pair(ctx context.Context, in PairInput) (HostView, error) {
	name := strings.TrimSpace(in.Name)
	if !hostNamePattern.MatchString(name) {
		return HostView{}, apierr.Invalid("WORKER_HOST_NAME_INVALID", "Name must be 1-32 lowercase letters, digits or hyphens, starting with a letter or digit", nil)
	}
	if reservedHostNames[name] {
		return HostView{}, apierr.Invalid("WORKER_HOST_NAME_INVALID", "\""+name+"\" is reserved for placement; choose another name", nil)
	}
	base, err := normalizeHostURL(in.URL)
	if err != nil {
		return HostView{}, err
	}
	if in.Password == "" {
		return HostView{}, apierr.Invalid("WORKER_HOST_PASSWORD_REQUIRED", "The host's connection password is required", nil)
	}
	if in.WorkerLimit != nil && (*in.WorkerLimit < 1 || *in.WorkerLimit > domain.MaxWorkerHostWorkerLimit) {
		return HostView{}, apierr.Invalid("WORKER_HOST_SETTINGS_INVALID", fmt.Sprintf("workerLimit must be between 1 and %d", domain.MaxWorkerHostWorkerLimit), map[string]any{"field": "workerLimit"})
	}

	var identity identityResponse
	probe := &client{http: s.http, base: base, timeout: requestTimeout}
	if err := probe.do(ctx, http.MethodGet, "/api/v1/identity", nil, nil, &identity); err != nil {
		return HostView{}, apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not reach an AO daemon at that address: "+err.Error())
	}
	if identity.HostID == "" || identity.APIVersion != 1 {
		return HostView{}, apierr.Conflict("WORKER_HOST_INCOMPATIBLE", "The host runs an incompatible AO version", nil)
	}
	if identity.HostID == s.localHostID {
		return HostView{}, apierr.Invalid("WORKER_HOST_IS_LOCAL", "That address is this computer's own AO daemon; a server must be another machine", nil)
	}

	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	existing, exists, err := s.registry.GetWorkerHost(ctx, name)
	if err != nil {
		return HostView{}, err
	}
	if exists && existing.HostID != identity.HostID {
		return HostView{}, apierr.Conflict("WORKER_HOST_NAME_TAKEN", "Another host is already saved under that name", nil)
	}
	hosts, err := s.registry.ListWorkerHosts(ctx)
	if err != nil {
		return HostView{}, err
	}
	for _, other := range hosts {
		if other.HostID == identity.HostID && other.Name != name {
			return HostView{}, apierr.Conflict("WORKER_HOST_ALREADY_PAIRED", "That server is already saved as "+other.Name, map[string]any{"name": other.Name})
		}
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

	if err := s.credentials.put(name, issued.Token); err != nil {
		return HostView{}, err
	}
	host := existing
	if exists {
		if err := s.registry.UpdateWorkerHostAddress(ctx, name, base); err != nil {
			return HostView{}, err
		}
		host.URL = base
		if in.WorkerLimit != nil && *in.WorkerLimit != host.Settings.WorkerLimit {
			host.Settings.WorkerLimit = *in.WorkerLimit
			if err := s.registry.UpdateWorkerHostSettings(ctx, name, host.Settings); err != nil {
				return HostView{}, err
			}
		}
	} else {
		host = domain.WorkerHost{
			Name: name, URL: base, HostID: identity.HostID, AddedAt: s.now().UTC(),
			Settings: domain.DefaultWorkerHostSettings(),
		}
		if in.WorkerLimit != nil {
			host.Settings.WorkerLimit = *in.WorkerLimit
		}
		if err := s.registry.InsertWorkerHost(ctx, host); err != nil {
			if removeErr := s.credentials.remove(name); removeErr != nil {
				s.log.Warn("worker hosts: drop credential of unsaved host", "host", name, "error", removeErr)
			}
			return HostView{}, err
		}
	}
	host.Health = s.checkHealth(ctx, host)
	if err := s.registry.RecordWorkerHostHealth(ctx, name, host.Health); err != nil {
		return HostView{}, err
	}
	return s.view(host), nil
}

// normalizeHostURL accepts a LAN address with or without a scheme
// (192.168.1.20:3011 or http://192.168.1.20:3011) and returns scheme://host.
func normalizeHostURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
		return "", apierr.Invalid("WORKER_HOST_URL_INVALID", "Address must be a LAN address and port such as 192.168.1.20:3011 or http://192.168.1.20:3011", nil)
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}

// List returns the paired hosts with their settings and last known health.
func (s *Service) List(ctx context.Context) ([]HostView, error) {
	hosts, err := s.registry.ListWorkerHosts(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]HostView, len(hosts))
	for i, h := range hosts {
		views[i] = s.view(h)
	}
	return views, nil
}

// Get returns one paired host.
func (s *Service) Get(ctx context.Context, name string) (HostView, error) {
	host, err := s.host(ctx, name)
	if err != nil {
		return HostView{}, err
	}
	return s.view(host), nil
}

func (s *Service) host(ctx context.Context, name string) (domain.WorkerHost, error) {
	host, ok, err := s.registry.GetWorkerHost(ctx, name)
	if err != nil {
		return domain.WorkerHost{}, err
	}
	if !ok {
		return domain.WorkerHost{}, apierr.NotFound("WORKER_HOST_NOT_FOUND", "Unknown worker host")
	}
	return host, nil
}

// SettingsChange changes some of a host's settings; nil leaves one as it is.
type SettingsChange struct {
	WorkerLimit       *int
	RetentionDays     *int
	IdleNoticeMinutes *int
}

// UpdateSettings changes a host's worker limit, retention period or
// idle-notice period.
func (s *Service) UpdateSettings(ctx context.Context, name string, change SettingsChange) (HostView, error) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	host, err := s.host(ctx, name)
	if err != nil {
		return HostView{}, err
	}
	settings := host.Settings
	apply := func(value *int, field string, maxValue int, target *int) error {
		if value == nil {
			return nil
		}
		if *value < 1 || *value > maxValue {
			return apierr.Invalid("WORKER_HOST_SETTINGS_INVALID", fmt.Sprintf("%s must be between 1 and %d", field, maxValue), map[string]any{"field": field})
		}
		*target = *value
		return nil
	}
	if err := apply(change.WorkerLimit, "workerLimit", domain.MaxWorkerHostWorkerLimit, &settings.WorkerLimit); err != nil {
		return HostView{}, err
	}
	if err := apply(change.RetentionDays, "retentionDays", domain.MaxWorkerHostRetentionDays, &settings.RetentionDays); err != nil {
		return HostView{}, err
	}
	if err := apply(change.IdleNoticeMinutes, "idleNoticeMinutes", domain.MaxWorkerHostIdleNoticeMinutes, &settings.IdleNoticeMinutes); err != nil {
		return HostView{}, err
	}
	if settings != host.Settings {
		if err := s.registry.UpdateWorkerHostSettings(ctx, name, settings); err != nil {
			return HostView{}, err
		}
		host.Settings = settings
	}
	return s.view(host), nil
}

// Remove forgets a host, what this daemon recorded about it, and its
// credential. Sessions on the host keep running; it does not contact the host.
func (s *Service) Remove(ctx context.Context, name string) error {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	removed, err := s.registry.DeleteWorkerHost(ctx, name)
	if err != nil {
		return err
	}
	if !removed {
		return apierr.NotFound("WORKER_HOST_NOT_FOUND", "Unknown worker host")
	}
	return s.credentials.remove(name)
}

// clientFor returns an authenticated client for a host, pinned to its
// identity.
func (s *Service) clientFor(ctx context.Context, name string) (*client, domain.WorkerHost, error) {
	host, err := s.host(ctx, name)
	if err != nil {
		return nil, domain.WorkerHost{}, err
	}
	token, err := s.credentials.get(name)
	if err != nil {
		return nil, domain.WorkerHost{}, err
	}
	if token == "" {
		return nil, domain.WorkerHost{}, apierr.Conflict("WORKER_HOST_CREDENTIAL_MISSING", "This computer has no credential for the server; pair it again", nil)
	}
	return s.authed(host, token), host, nil
}

func (s *Service) authed(host domain.WorkerHost, token string) *client {
	return &client{http: s.http, base: host.URL, bearer: token, hostID: host.HostID, timeout: requestTimeout}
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
	c, host, err := s.clientFor(ctx, in.Host)
	if err != nil {
		return SessionView{}, err
	}
	if strings.TrimSpace(in.LocalProjectID) == "" {
		return SessionView{}, apierr.Invalid("WORKER_HOST_PROJECT_REQUIRED", "A project is required", nil)
	}
	if err := s.requireProtocol(ctx, c, host.Name); err != nil {
		return SessionView{}, err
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
	record := domain.RemoteWorker{
		Host: host.Name, SessionID: spawned.Session.ID, RemoteProjectID: remoteProjectID,
		LocalProjectID: in.LocalProjectID, DisplayName: in.DisplayName, CreatedAt: s.now().UTC(),
	}
	if err := s.registry.AddRemoteWorker(ctx, record); err != nil {
		return SessionView{}, err
	}
	return spawned.Session.view(host.Name), nil
}

// ensureRemoteProject returns the host's project for a local project, cloning
// the origin repository on the host the first time.
func (s *Service) ensureRemoteProject(ctx context.Context, c *client, host domain.WorkerHost, localProjectID string) (string, error) {
	links, err := s.registry.ListWorkerHostProjects(ctx)
	if err != nil {
		return "", err
	}
	for _, link := range links {
		if link.Host == host.Name && link.LocalProjectID == localProjectID {
			return link.RemoteProjectID, nil
		}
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
	link := domain.WorkerHostProject{Host: host.Name, LocalProjectID: localProjectID, RemoteProjectID: remoteID}
	if err := s.registry.AddWorkerHostProject(ctx, link); err != nil {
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
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return nil, err
	}
	owned, err := s.workersOn(ctx, host.Name)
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
		if _, ok := owned[session.ID]; ok {
			views = append(views, session.view(host.Name))
		}
	}
	return views, nil
}

// workersOn returns the workers this daemon placed on a host, by session id.
func (s *Service) workersOn(ctx context.Context, host string) (map[string]domain.RemoteWorker, error) {
	workers, err := s.registry.ListRemoteWorkers(ctx)
	if err != nil {
		return nil, err
	}
	owned := map[string]domain.RemoteWorker{}
	for _, w := range workers {
		if w.Host == host {
			owned[w.SessionID] = w
		}
	}
	return owned, nil
}

func (s *Service) ownedSession(ctx context.Context, name, sessionID string) (*client, error) {
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return nil, err
	}
	owned, err := s.workersOn(ctx, host.Name)
	if err != nil {
		return nil, err
	}
	if _, ok := owned[sessionID]; !ok {
		return nil, apierr.NotFound("WORKER_HOST_SESSION_NOT_FOUND", "This computer did not start that session on the host")
	}
	return c, nil
}

// Send delivers a message to a worker on the host.
func (s *Service) Send(ctx context.Context, name, sessionID, message string) error {
	if strings.TrimSpace(message) == "" {
		return apierr.Invalid("WORKER_HOST_MESSAGE_REQUIRED", "A message is required", nil)
	}
	c, err := s.ownedSession(ctx, name, sessionID)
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
	c, err := s.ownedSession(ctx, name, sessionID)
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
	c, err := s.ownedSession(ctx, name, sessionID)
	if err != nil {
		return err
	}
	// A revival is a new worker: it needs a host this computer can drive.
	if err := s.requireProtocol(ctx, c, name); err != nil {
		return err
	}
	if err := c.setupCall().do(ctx, http.MethodPost, sessionPath(sessionID, "restore"), nil, struct{}{}, nil); err != nil {
		return remoteFailure("WORKER_HOST_RESTORE_FAILED", "The host could not restore the session", err)
	}
	return nil
}
