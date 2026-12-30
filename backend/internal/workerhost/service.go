package workerhost

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/hostupdate"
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
	// reservedHostNames are placement keywords: "local" is this computer,
	// "default" follows the global setting and "pool" picks from a pool.
	reservedHostNames = map[string]bool{"local": true, "default": true, "pool": true}
)

// LocalProject is what a worker host needs to know about a local project.
type LocalProject struct {
	ID   string
	Name string
	Repo string
	// Path and DefaultBranch let the pre-flight check find unpushed commits.
	Path          string
	DefaultBranch string
	// Config is the project's settings, which a remote worker follows.
	Config domain.ProjectConfig
}

// Projects resolves a local project by id.
type Projects interface {
	WorkerHostProject(ctx context.Context, projectID string) (LocalProject, error)
}

// RepoIdentities resolves a github.com origin to GitHub's id for its
// repository, which survives renames and transfers, or 0 when it cannot. A
// Projects that also implements it lets a moved origin keep its host project.
type RepoIdentities interface {
	GitHubRepoID(ctx context.Context, origin string) int64
}

// Orchestrators delivers a message to the local project's live orchestrator.
// It reports false, with no error, when the project has none right now.
type Orchestrators interface {
	DeliverToOrchestrator(ctx context.Context, projectID, message string) (bool, error)
}

// Deps configures a Service.
type Deps struct {
	LocalAccounts func(context.Context) ([]domain.AgentAccount, error)
	// LocalSubscriptionLoads counts this computer's live routed workers of
	// harness per subscription key.
	LocalSubscriptionLoads func(context.Context, domain.AgentHarness) (map[string]int, error)
	Registry               Registry
	// CredentialsPath is the owner-only file holding each host's scoped
	// credential.
	CredentialsPath string
	// LocalHostID identifies this daemon to a worker host at pairing.
	LocalHostID string
	// Version is this daemon's release, named in the command that updates a
	// host that needs an update. Empty for a development build.
	Version string
	// UnpackagedBuild is a desktop run from a checkout: its version is not a
	// release of this fork, so it never updates servers on its own.
	UnpackagedBuild bool
	Projects        Projects
	Orchestrators   Orchestrators
	// WorkerRules are this computer's global worker rules, copied to a host
	// before each remote worker starts; nil copies none.
	WorkerRules WorkerRules
	// UserTimeZone is the user's IANA zone, sent with each remote spawn and
	// restore so the host's agent prompts name it rather than the host's own.
	UserTimeZone func(context.Context) string
	// TerminateOnPRMergeDefault is this computer's daemon-wide default for
	// ending a worker once its PR work is over (AO_TERMINATE_ON_PR_MERGE);
	// nil when unset. A remote worker follows it ahead of the server's own.
	TerminateOnPRMergeDefault *bool
	HTTP                      *http.Client
	Now                       func() time.Time
	Log                       *slog.Logger
	Live                      LiveTimeouts
}

// Service pairs worker hosts, tracks their health and runs worker sessions on
// them.
type Service struct {
	registry      Registry
	handoffs      handoffSyncs
	credentials   *credentials
	localHostID   string
	version       string
	projects      Projects
	orchestrators Orchestrators
	workerRules   WorkerRules
	userTimeZone  func(context.Context) string
	// terminateDefault is Deps.TerminateOnPRMergeDefault.
	terminateDefault *bool
	http             *http.Client
	now              func() time.Time
	log              *slog.Logger
	// pairMu serializes pairing, settings changes and removal, which read a
	// host and then write it.
	pairMu sync.Mutex
	// slots enforces each host's worker limit across concurrent spawns.
	slots slots
	// counts is each host's newest live-worker count.
	counts liveCounts
	// rotation breaks ties between equally loaded pool servers.
	rotation poolRotation
	// requests keeps the server a pool spawn's request id went to.
	requests poolRequests
	// onHostReset is told a server was paired again or removed.
	onHostReset func(ctx context.Context, host string, removed bool)

	mirrorOnce sync.Once
	mirror     *mirror

	// updateMu guards each server's last update, an update being started
	// (reserved) and the release each server last reported.
	updateMu sync.Mutex
	// updatePoll is how often a running update's progress is read.
	updatePoll time.Duration
	updates    map[string]*UpdateView
	reserved   map[string]bool
	releases   map[string]string
	// published caches whether each release servers would be updated to is
	// published; releasePublished asks.
	published        map[string]releaseAnswer
	releasePublished func(context.Context, string) (bool, error)
	unpackagedBuild  bool
	autos            map[string]*autoState
	// signIns are the sign-ins each server's last health check observed;
	// also guarded by updateMu.
	signIns map[string][]SignIn

	// refreshMu guards refreshes: the refresh of each server under way, and
	// when each server's last refresh finished.
	refreshMu   sync.Mutex
	refreshing  map[string]*refreshCall
	refreshedAt map[string]time.Time

	localAccounts          func(context.Context) ([]domain.AgentAccount, error)
	localSubscriptionLoads func(context.Context, domain.AgentHarness) (map[string]int, error)
	accountMu              sync.Mutex
	accountAdds            map[string]*accountAdd
	// accountPicks are the server accounts this computer recently chose for
	// workers, so back-to-back starts spread over a server's accounts.
	accountPicks serverAccountPicks
	catalogs     serverCatalogs

	liveTransport http.RoundTripper
	live          liveViews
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
		registry: d.Registry, localAccounts: d.LocalAccounts, localSubscriptionLoads: d.LocalSubscriptionLoads, credentials: &credentials{path: d.CredentialsPath}, localHostID: d.LocalHostID,
		version: d.Version, projects: d.Projects, orchestrators: d.Orchestrators, workerRules: d.WorkerRules, userTimeZone: d.UserTimeZone, terminateDefault: d.TerminateOnPRMergeDefault, http: d.HTTP, now: d.Now, log: d.Log,
		updatePoll: updatePoll, releasePublished: hostupdate.ReleasePublished, unpackagedBuild: d.UnpackagedBuild, liveTransport: newLiveTransport(d.HTTP.Transport, d.Live),
	}
}

// HostView is a paired host with its settings and last known health, without
// its credential.
type HostView struct {
	Name              string                      `json:"name"`
	URL               string                      `json:"url"`
	HostID            string                      `json:"hostId"`
	AddedAt           time.Time                   `json:"addedAt"`
	State             domain.WorkerHostState      `json:"state"`
	StateReason       string                      `json:"stateReason,omitempty"`
	LiveWorkers       int                         `json:"liveWorkers"`
	CheckedAt         *time.Time                  `json:"checkedAt,omitempty"`
	WorkerLimit       int                         `json:"workerLimit"`
	LimitMode         string                      `json:"limitMode"`
	AutoLimit         *domain.WorkerHostAutoLimit `json:"autoLimit,omitempty"`
	SupportsAutoLimit bool                        `json:"supportsAutoLimit,omitempty"`
	// AccountHandoff is whether the host's workers follow this computer's
	// usage-limit account handoff setting; empty before the first check.
	AccountHandoff    string        `json:"accountHandoff,omitempty" enum:"follows,pending,needs_update"`
	Capacity          *CapacityView `json:"capacity,omitempty"`
	RetentionDays     int           `json:"retentionDays"`
	IdleNoticeMinutes int           `json:"idleNoticeMinutes"`
	// ProtocolVersion is the worker-host protocol the host last announced; 0
	// for a release from before protocol versions.
	ProtocolVersion int `json:"protocolVersion"`
	// UpdateCommand, set only when the host needs an update and is behind this
	// computer, is the command to run on the host to install this computer's
	// release. A host on a newer protocol gets none: this computer is the one
	// to update.
	UpdateCommand string `json:"updateCommand,omitempty"`
	// Version is the release the host last reported; empty until it is
	// checked, or for an unversioned build.
	Version string `json:"version,omitempty"`
	// UpdateAvailable says this computer can update the host to its own
	// release: the host runs an older release, or an older protocol.
	UpdateAvailable bool `json:"updateAvailable"`
	// Update is the last update this computer started on the host since it
	// started, or nil.
	Update *UpdateView `json:"update,omitempty"`
	// AutoUpdate is the host's own choice to be kept on this computer's
	// release: default (follow the global setting), on or off.
	AutoUpdate string `json:"autoUpdate"`
	// AutoUpdateStatus is where keeping the host updated stands, or nil.
	AutoUpdateStatus *AutoUpdateView `json:"autoUpdateStatus,omitempty"`
	// LastUpdatedAt and LastUpdatedTo are the host's last successful update
	// from this computer.
	LastUpdatedAt *time.Time `json:"lastUpdatedAt,omitempty"`
	LastUpdatedTo string     `json:"lastUpdatedTo,omitempty"`
	// SignIns are the sign-ins the last health check observed on the host:
	// GitHub, then each coding agent installed there. Empty until a check
	// reached them since this daemon started, or when it could not.
	SignIns []SignIn `json:"signIns,omitempty"`
	// Projects are this computer's projects linked to a copy on the host.
	// ResetProject removes a copy; the project's next spawn clones it again.
	Projects []string `json:"projects,omitempty"`
}

// view is viewOf with the command that updates a host that is behind, its
// release and its last update.
func (s *Service) view(ctx context.Context, h domain.WorkerHost) HostView {
	v := viewOf(h)
	v.SupportsAutoLimit, v.Capacity = s.counts.of(h.Name).capacityView(h.Settings.AutoLimit, s.now())
	v.AccountHandoff = s.accountHandoffView(ctx, h.Name)
	if h.Settings.AutoLimit.MemoryTarget > 0 && (v.SupportsAutoLimit || v.State == domain.WorkerHostStateUnreachable || v.State == domain.WorkerHostStateUnknown) {
		v.LimitMode = domain.WorkerHostLimitAuto
	}
	if n, ok := s.counts.of(h.Name).total(); ok {
		v.LiveWorkers = n
		if v.LimitMode == domain.WorkerHostLimitAuto && v.Capacity != nil && v.SupportsAutoLimit && v.State != domain.WorkerHostStateUnreachable {
			admitted := observedWorkerLimit(h.Settings.AutoLimit, v.Capacity.Resources, v.Capacity.FootprintGB, n)
			v.Capacity.AdmittedLimit = &admitted
		}
	}
	if v.State == domain.WorkerHostStateNeedsUpdate && hostIsBehind(v.ProtocolVersion) {
		v.UpdateCommand = UpdateCommand(s.version)
	}
	if h.Settings.AutoLimit.MemoryTarget > 0 {
		v.AutoLimit = &h.Settings.AutoLimit
	}
	v.Version = s.releaseOf(h.Name)
	v.UpdateAvailable = s.updateAvailable(v.State, v.ProtocolVersion, v.Version)
	v.Update = s.updateOf(h.Name)
	v.AutoUpdateStatus = s.autoViewOf(h.Name)
	v.SignIns = s.signInsOf(h.Name)
	v.Projects = s.projectsOn(ctx, h.Name)
	return v
}

// projectsOn lists the local projects linked to a copy on the host.
func (s *Service) projectsOn(ctx context.Context, hostName string) []string {
	links, err := s.registry.ListWorkerHostProjects(ctx)
	if err != nil {
		s.log.Debug("worker hosts: list project links", "host", hostName, "error", err)
		return nil
	}
	var projects []string
	for _, link := range links {
		if link.Host == hostName && !slices.Contains(projects, link.LocalProjectID) {
			projects = append(projects, link.LocalProjectID)
		}
	}
	slices.Sort(projects)
	return projects
}

func viewOf(h domain.WorkerHost) HostView {
	state := h.Health.State
	if state == "" {
		state = domain.WorkerHostStateUnknown
	}
	return HostView{
		Name: h.Name, URL: h.URL, HostID: h.HostID, AddedAt: h.AddedAt,
		State: state, StateReason: h.Health.Reason, LiveWorkers: h.Health.LiveWorkers, CheckedAt: h.Health.CheckedAt,
		LimitMode: domain.WorkerHostLimitFixed, WorkerLimit: h.Settings.WorkerLimit, RetentionDays: h.Settings.RetentionDays, IdleNoticeMinutes: h.Settings.IdleNoticeMinutes,
		ProtocolVersion: h.Health.ProtocolVersion,
		AutoUpdate:      AutoUpdateChoice(h.AutoUpdate), LastUpdatedAt: h.LastUpdatedAt, LastUpdatedTo: h.LastUpdatedTo,
	}
}

// PairInput is one pairing request: the host's LAN address and the connection
// password its `ao remote --show-password` prints.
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
	// WorkerHostUpdate is absent (0) on a host whose update route would not
	// install this fork's release; see hostupdate.UpdateCapability.
	WorkerHostUpdate   int `json:"workerHostUpdate"`
	WorkerHostCapacity int `json:"workerHostCapacity"`
	// WorkerHostLimitRecovery is absent (0) on a host that applies only its
	// own handoff setting; see LimitRecoveryCapability.
	WorkerHostLimitRecovery int `json:"workerHostLimitRecovery"`
	// WorkerHostRequestLookup is absent (0) on a host that cannot say whether
	// a session request id made a session; see RequestLookupCapability.
	WorkerHostRequestLookup int `json:"workerHostRequestLookup"`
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
		var remote *RemoteError
		if errors.As(err, &remote) {
			// Something answered: report its refusal, not an unreachable host.
			return HostView{}, apierr.New(apierr.KindUnavailable, "WORKER_HOST_PAIRING_FAILED",
				"Pairing failed: the identity check got "+remote.Error(), remoteDetails(remote))
		}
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
		return HostView{}, pairingRefusal(err)
	}
	if issued.HostID != identity.HostID || !tokenPattern.MatchString(issued.Token) {
		return HostView{}, apierr.Unavailable("WORKER_HOST_PAIRING_FAILED", "The host returned an invalid credential")
	}

	if err := s.credentials.put(name, issued.Token); err != nil {
		return HostView{}, err
	}
	s.handoffs.forget(name)
	s.hostReset(ctx, name, false)
	host := existing
	if exists {
		if err := s.registry.UpdateWorkerHostAddress(ctx, name, base); err != nil {
			return HostView{}, err
		}
		host.URL = base
		if in.WorkerLimit != nil && *in.WorkerLimit != host.Settings.WorkerLimit {
			s.logLimitChange(name, host.Settings.WorkerLimit, *in.WorkerLimit, "pairing again")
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
	return s.view(ctx, host), nil
}

// logLimitChange records a change of a host's worker limit and what changed
// it, so a limit that moved can be traced to the request that moved it. Only
// pairing with a limit and a settings change write it.
func (s *Service) logLimitChange(host string, from, to int, by string) {
	s.log.Info("worker hosts: worker limit changed", "host", host, "from", from, "to", to, "by", by)
}

// pairingRefusal maps a failed account-token exchange to the error the user
// sees. Only the host's own wrong-password answer (401 BAD_PASSWORD from its
// authenticated listener) means the password was wrong; it is reported as a
// bad input, never 403, so it cannot be mistaken for a local guard refusing
// the request. Every other refusal (password login turned off, lockout, a 403
// from the token issuer) keeps the host's status, code and reason. The steps
// after a successful exchange never report a rejected password: a host that
// refuses the new credential's health check is saved with that reason, and
// an invalid credential is WORKER_HOST_PAIRING_FAILED.
func pairingRefusal(err error) error {
	var remote *RemoteError
	if !errors.As(err, &remote) {
		return apierr.Unavailable("WORKER_HOST_PAIRING_FAILED", "Pairing failed: "+err.Error())
	}
	details := remoteDetails(remote)
	if remote.Status == http.StatusUnauthorized && (remote.Code == "" || remote.Code == "BAD_PASSWORD") {
		details["field"] = "password"
		return apierr.Invalid("WORKER_HOST_PASSWORD_REJECTED",
			"The host rejected the connection password. Use the Password line `ao remote --show-password` prints on the host; a pairing code does not work here", details)
	}
	message := "Pairing failed: " + remote.Error()
	if remote.Status == http.StatusTooManyRequests {
		return apierr.New(apierr.KindTooManyRequests, "WORKER_HOST_PAIRING_FAILED", message, details)
	}
	return apierr.New(apierr.KindUnavailable, "WORKER_HOST_PAIRING_FAILED", message, details)
}

func remoteDetails(remote *RemoteError) map[string]any {
	details := map[string]any{"hostStatus": remote.Status}
	if remote.Code != "" {
		details["hostCode"] = remote.Code
	}
	return details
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
		views[i] = s.view(ctx, h)
	}
	return views, nil
}

// Get returns one paired host.
func (s *Service) Get(ctx context.Context, name string) (HostView, error) {
	host, err := s.host(ctx, name)
	if err != nil {
		return HostView{}, err
	}
	return s.view(ctx, host), nil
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
	LimitMode         string
	AutoLimit         *AutoLimitChange
	RetentionDays     *int
	IdleNoticeMinutes *int
	// AutoUpdate is "default", "on" or "off".
	AutoUpdate *string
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
	if settings.AutoLimit, err = s.updatedAutoLimit(ctx, host, change); err != nil {
		return HostView{}, err
	}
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
	var autoUpdate *bool
	if change.AutoUpdate != nil {
		if autoUpdate, err = parseAutoUpdateChoice(*change.AutoUpdate); err != nil {
			return HostView{}, err
		}
	}
	if settings.AutoLimit != host.Settings.AutoLimit {
		claims := s.slots.of(name)
		claims.mu.Lock()
		defer claims.mu.Unlock()
	}
	if settings != host.Settings {
		if err := s.registry.UpdateWorkerHostSettings(ctx, name, settings); err != nil {
			return HostView{}, err
		}
		if settings.WorkerLimit != host.Settings.WorkerLimit {
			s.logLimitChange(name, host.Settings.WorkerLimit, settings.WorkerLimit, "settings")
		}
		host.Settings = settings
	}
	if change.AutoUpdate != nil && AutoUpdateChoice(autoUpdate) != AutoUpdateChoice(host.AutoUpdate) {
		if err := s.registry.SetWorkerHostAutoUpdate(ctx, name, autoUpdate); err != nil {
			return HostView{}, err
		}
		host.AutoUpdate = autoUpdate
	}
	return s.view(ctx, host), nil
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
