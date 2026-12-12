package workerhost

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/hostupdate"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// How a server update went. An update is "updating" from the moment the
// server accepts it until it answers on the new release (succeeded) or says
// why not (failed).
const (
	UpdateRunning   = "updating"
	UpdateSucceeded = "succeeded"
	UpdateFailed    = "failed"
)

// How the update was started on the server.
const (
	// UpdatePathEndpoint: the server's own update route, which installs a
	// named, checksum-verified fork release.
	UpdatePathEndpoint = "endpoint"
	// UpdatePathBootstrap: a server from before that route. This computer
	// starts scripts/install-worker-host.sh there through a shell terminal on
	// the paired channel; see bootstrap.go.
	UpdatePathBootstrap = "bootstrap"
)

// Variables so tests can shorten them.
var (
	// updatePoll is how often a running update's progress is read.
	updatePoll = 3 * time.Second
	// updateLimit bounds a whole update, download and restart included.
	updateLimit = 20 * time.Minute
	// updateSettle is how many idle answers on the old release, after the
	// update ran, count as a failure: the restart can make one answer stale.
	updateSettle = 2
)

// UpdateInput asks for a server update. An empty Version installs this
// computer's release. Force reinstalls the running release, allows a
// downgrade, and restarts a server whose restart would stop its workers.
type UpdateInput struct {
	Version string
	Force   bool
}

// UpdateView is the last update this computer started on a server.
type UpdateView struct {
	State string `json:"state"`
	// From is the release the server ran when the update started; empty for
	// an unversioned build.
	From string `json:"from,omitempty"`
	To   string `json:"to"`
	Path string `json:"path"`
	// Automatic is an update this computer started on its own to keep the
	// server on its release.
	Automatic bool `json:"automatic,omitempty"`
	// Message is the step under way, or why the update failed.
	Message string `json:"message,omitempty"`
	// LogTail is the server's last update log lines.
	LogTail    []string   `json:"logTail,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// hostUpdateStatus is a server's GET /api/v1/remote-host/update.
type hostUpdateStatus struct {
	Version   string   `json:"version"`
	Supported bool     `json:"supported"`
	Method    string   `json:"method"`
	State     string   `json:"state"`
	Error     string   `json:"error"`
	Target    string   `json:"target"`
	LogTail   []string `json:"logTail"`
}

// StartUpdate tells a paired server to update itself to a release of this
// fork and returns once the server has accepted it. The update then runs on
// the server; its progress is the host view's Update.
func (s *Service) StartUpdate(ctx context.Context, name string, in UpdateInput) (HostView, error) {
	return s.beginUpdate(ctx, name, in, false)
}

func (s *Service) beginUpdate(ctx context.Context, name string, in UpdateInput, automatic bool) (HostView, error) {
	target, err := hostupdate.NormalizeVersion(in.Version)
	if err != nil {
		return HostView{}, apierr.Invalid("WORKER_HOST_UPDATE_VERSION_INVALID", "The version must look like 1.2.3 or 1.2.3-rc.1", map[string]any{"field": "version"})
	}
	if target == "" {
		if target, err = hostupdate.NormalizeVersion(s.version); err != nil || target == "" {
			return HostView{}, apierr.Invalid("WORKER_HOST_UPDATE_VERSION_REQUIRED", "This computer runs a development build with no release version; name the release to install", map[string]any{"field": "version"})
		}
	}
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return HostView{}, err
	}
	if !s.reserveUpdate(name) {
		return HostView{}, apierr.Conflict("WORKER_HOST_UPDATE_IN_PROGRESS", "An update of server "+name+" is already running", nil)
	}
	job, err := s.startUpdate(ctx, c, host.Name, target, in.Force)
	if err != nil {
		s.releaseUpdate(name)
		return HostView{}, err
	}
	job.Automatic = automatic
	s.setUpdate(name, job)
	go s.watchUpdate(context.WithoutCancel(ctx), name, c, target)
	return s.view(ctx, host), nil
}

func (s *Service) startUpdate(ctx context.Context, c *client, name, target string, force bool) (UpdateView, error) {
	var identity identityResponse
	if err := c.do(ctx, http.MethodGet, "/api/v1/identity", nil, nil, &identity); err != nil {
		return UpdateView{}, apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not reach server "+name+": "+err.Error())
	}
	if identity.HostID != c.hostID {
		return UpdateView{}, apierr.Unavailable("WORKER_HOST_UNREACHABLE", "A different AO installation answers at "+c.base+"; pair the server again at its current address")
	}
	var status hostUpdateStatus
	if err := c.do(ctx, http.MethodGet, "/api/v1/remote-host/update", nil, nil, &status); err != nil {
		return UpdateView{}, remoteFailure("WORKER_HOST_UPDATE_FAILED", "Could not read server "+name+"'s release", err)
	}
	from := strings.TrimPrefix(status.Version, "v")
	s.setRelease(name, from)
	if status.State == string(hostupdate.StateUpdating) {
		return UpdateView{}, apierr.Conflict("WORKER_HOST_UPDATE_IN_PROGRESS", "Server "+name+" is already updating", nil)
	}
	// Never a release whose update route installs upstream, even forced.
	if compareReleases(target, hostupdate.MinUpdateRelease) < 0 {
		return UpdateView{}, apierr.Conflict("WORKER_HOST_UPDATE_RELEASE_TOO_OLD",
			fmt.Sprintf("Server %s cannot be updated to %s: releases before %s cannot be updated from here again, so they are never installed this way, even when forced", name, target, hostupdate.MinUpdateRelease),
			map[string]any{"minimum": hostupdate.MinUpdateRelease})
	}
	if !force && from != "" {
		switch order := compareReleases(from, target); {
		case order == 0:
			return UpdateView{}, apierr.Conflict("WORKER_HOST_UPDATE_NOT_NEEDED", fmt.Sprintf("Server %s already runs %s", name, target), map[string]any{"version": from})
		case order > 0:
			return UpdateView{}, apierr.Conflict("WORKER_HOST_UPDATE_DOWNGRADE",
				fmt.Sprintf("Server %s runs %s, newer than %s; force the update to install the older release", name, from, target), map[string]any{"version": from})
		}
	}
	job := UpdateView{State: UpdateRunning, From: from, To: target, StartedAt: s.now().UTC()}
	if identity.WorkerHostUpdate >= hostupdate.UpdateCapability {
		job.Path, job.Message = UpdatePathEndpoint, "Downloading and verifying the release"
		body := map[string]any{"version": target}
		if force {
			body["force"] = true
		}
		if err := c.do(ctx, http.MethodPost, "/api/v1/remote-host/update", nil, body, nil); err != nil {
			return UpdateView{}, updateRefusal(name, err)
		}
		return job, nil
	}
	// A server from before the update route. Its route installs upstream's
	// newest release, never this fork's, so it is not called; see bootstrap.go.
	if !status.Supported || status.Method != hostupdate.MethodService {
		return UpdateView{}, apierr.Conflict("WORKER_HOST_UPDATE_UNSUPPORTED",
			fmt.Sprintf("Server %s was not installed as a service by install-worker-host.sh, so it cannot be updated from here. On the server, run: %s", name, UpdateCommand(target)),
			map[string]any{"updateCommand": UpdateCommand(target)})
	}
	job.Path, job.Message = UpdatePathBootstrap, "Downloading and verifying the release"
	if err := c.bootstrapUpdate(ctx, target, force); err != nil {
		var unsupported *unsupportedServerError
		if errors.As(err, &unsupported) {
			return UpdateView{}, apierr.Conflict("WORKER_HOST_UPDATE_UNSUPPORTED",
				fmt.Sprintf("Server %s cannot be updated from here: %s. Fork releases carry a server package for Linux x64 only; update Orchestrator on that computer instead.", name, err.Error()), nil)
		}
		return UpdateView{}, apierr.Unavailable("WORKER_HOST_UPDATE_FAILED", "Could not start the update on server "+name+": "+err.Error())
	}
	return job, nil
}

// updateRefusal words a server's refusal of its update route.
func updateRefusal(name string, err error) error {
	var remote *RemoteError
	if errors.As(err, &remote) {
		switch remote.Code {
		case "HOST_UPDATE_WOULD_STOP_SESSIONS":
			sessions, _ := remote.Details["sessions"].([]any)
			return apierr.Conflict("WORKER_HOST_UPDATE_WOULD_STOP_WORKERS",
				fmt.Sprintf("Restarting server %s would stop its running sessions; stop them first, or force the update", name),
				map[string]any{"sessions": sessions})
		case "HOST_UPDATE_IN_PROGRESS":
			return apierr.Conflict("WORKER_HOST_UPDATE_IN_PROGRESS", "Server "+name+" is already updating", nil)
		case "HOST_UPDATE_RELEASE_TOO_OLD":
			return apierr.Conflict("WORKER_HOST_UPDATE_RELEASE_TOO_OLD", "Server "+name+" refused the update: "+remote.Message, map[string]any{"minimum": hostupdate.MinUpdateRelease})
		case "HOST_UPDATE_UNSUPPORTED":
			return apierr.Conflict("WORKER_HOST_UPDATE_UNSUPPORTED", "Server "+name+" cannot update itself: "+remote.Message, nil)
		}
	}
	return remoteFailure("WORKER_HOST_UPDATE_FAILED", "Server "+name+" refused the update", err)
}

// watchUpdate follows an accepted update until the server answers on the
// target release, reports a failure, or runs out of time.
func (s *Service) watchUpdate(parent context.Context, name string, c *client, target string) {
	defer s.updateFinished(parent, name)
	ctx, cancel := context.WithTimeout(parent, updateLimit)
	defer cancel()
	poll := *c
	poll.timeout = healthTimeout
	sawRunning, stale := false, 0
	ticker := time.NewTicker(s.updatePoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.finishUpdate(name, UpdateFailed, fmt.Sprintf("The server did not finish updating to %s within %s", target, updateLimit), nil)
			return
		case <-ticker.C:
		}
		var status hostUpdateStatus
		if err := poll.do(ctx, http.MethodGet, "/api/v1/remote-host/update", nil, nil, &status); err != nil {
			// The service restarts partway through.
			s.progressUpdate(name, "Waiting for the server to restart", nil)
			continue
		}
		version := strings.TrimPrefix(status.Version, "v")
		s.setRelease(name, version)
		switch {
		case status.State == string(hostupdate.StateFailed):
			reason := status.Error
			if reason == "" {
				reason = "The update failed on the server"
			}
			s.finishUpdate(name, UpdateFailed, reason, status.LogTail)
			return
		case status.State == string(hostupdate.StateUpdating):
			sawRunning = true
			message := "Installing " + target
			if version == target {
				message = "Checking that the server came back on " + target
			}
			s.progressUpdate(name, message, status.LogTail)
		case version == target:
			s.finishUpdate(name, UpdateSucceeded, "", nil)
			if _, err := s.Check(ctx, name); err != nil {
				s.log.Debug("worker hosts: check after update", "host", name, "error", err)
			}
			return
		default:
			// Idle on the old release: the update ended without installing.
			stale++
			if sawRunning || stale >= updateSettle {
				s.finishUpdate(name, UpdateFailed, fmt.Sprintf("The update ended but the server still runs %s", orUnknown(version)), status.LogTail)
				return
			}
		}
	}
}

func orUnknown(version string) string {
	if version == "" {
		return "an unversioned build"
	}
	return version
}

// updateFinished records a successful update and follows up one this
// computer started on its own.
func (s *Service) updateFinished(ctx context.Context, name string) {
	job := s.updateOf(name)
	if job == nil || job.State == UpdateRunning {
		return
	}
	if job.State == UpdateSucceeded && job.FinishedAt != nil {
		if err := s.registry.RecordWorkerHostUpdated(ctx, name, job.To, *job.FinishedAt); err != nil {
			s.log.Warn("worker hosts: record server update", "host", name, "error", err)
		}
	}
	if job.Automatic {
		s.autoFinished(ctx, name, *job)
	}
}

// reserveUpdate claims the server's one running update.
func (s *Service) reserveUpdate(name string) bool {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	if job, ok := s.updates[name]; ok && job.State == UpdateRunning {
		return false
	}
	if s.reserved == nil {
		s.reserved = map[string]bool{}
	}
	if s.reserved[name] {
		return false
	}
	s.reserved[name] = true
	return true
}

func (s *Service) releaseUpdate(name string) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	delete(s.reserved, name)
}

func (s *Service) setUpdate(name string, job UpdateView) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	delete(s.reserved, name)
	if s.updates == nil {
		s.updates = map[string]*UpdateView{}
	}
	s.updates[name] = &job
}

func (s *Service) progressUpdate(name, message string, logTail []string) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	if job, ok := s.updates[name]; ok && job.State == UpdateRunning {
		job.Message = message
		if logTail != nil {
			job.LogTail = logTail
		}
	}
}

func (s *Service) finishUpdate(name, state, message string, logTail []string) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	job, ok := s.updates[name]
	if !ok {
		return
	}
	finished := s.now().UTC()
	job.State, job.Message, job.LogTail, job.FinishedAt = state, message, logTail, &finished
	if state == UpdateSucceeded {
		s.log.Info("worker hosts: server updated", "host", name, "from", job.From, "to", job.To)
	} else {
		s.log.Warn("worker hosts: server update failed", "host", name, "to", job.To, "reason", message)
	}
}

// updateOf returns a copy of the server's last update, or nil.
func (s *Service) updateOf(name string) *UpdateView {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	job, ok := s.updates[name]
	if !ok {
		return nil
	}
	copied := *job
	copied.LogTail = append([]string(nil), job.LogTail...)
	return &copied
}

func (s *Service) setRelease(name, version string) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	if s.releases == nil {
		s.releases = map[string]string{}
	}
	s.releases[name] = version
}

func (s *Service) releaseOf(name string) string {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	return s.releases[name]
}

// forgetUpdate drops what this computer knows about a removed server's
// release and update.
func (s *Service) forgetUpdate(name string) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	delete(s.updates, name)
	delete(s.releases, name)
	delete(s.autos, name)
	delete(s.signIns, name)
}

// updateAvailable reports whether this computer can offer to update a server:
// it runs an older release than this computer, or it is on an older
// worker-host protocol.
func (s *Service) updateAvailable(state domain.WorkerHostState, protocol int, release string) bool {
	mine, err := hostupdate.NormalizeVersion(s.version)
	if err != nil || mine == "" {
		return false
	}
	if state == domain.WorkerHostStateNeedsUpdate && hostIsBehind(protocol) {
		return true
	}
	if release == "" || state == domain.WorkerHostStateUnreachable {
		return false
	}
	theirs, err := hostupdate.NormalizeVersion(release)
	return err == nil && theirs != "" && compareReleases(theirs, mine) < 0
}

// compareReleases orders two release versions (1.2.3 or 1.2.3-rc.1, no
// leading v) by semver precedence: -1, 0 or 1.
func compareReleases(a, b string) int { return hostupdate.CompareVersions(a, b) }
