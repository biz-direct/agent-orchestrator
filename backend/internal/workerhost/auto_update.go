package workerhost

// Keeping servers on this computer's release, for servers that opt in.
//
// After each health pass (the first runs when the daemon starts, which is
// also right after this computer updates), every opted-in server that runs an
// older release is updated to this computer's own, through StartUpdate. An
// update never interrupts a session in the middle of a turn: it waits until
// none is. It is never forced, so a server whose restart would stop its
// sessions (a service without KillMode=process) waits until it has none,
// while one that restarts in place is updated with its idle sessions kept. A
// server that runs a newer release is never downgraded. A failed update is
// retried with growing delays, and the orchestrators of the projects that use
// the server are told once per release.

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

// A server's own auto-update choice.
const (
	AutoUpdateDefault = "default"
	AutoUpdateOn      = "on"
	AutoUpdateOff     = "off"
)

// Where keeping a server updated stands.
const (
	// AutoUpdateCurrent: the server runs this computer's release.
	AutoUpdateCurrent = "current"
	// AutoUpdateWaiting: an update is due but would interrupt the server's
	// sessions, or the server cannot be reached; it is tried each pass.
	AutoUpdateWaiting = "waiting"
	// AutoUpdateRetrying: the last update failed; NextAttemptAt is the next.
	AutoUpdateRetrying = "retrying"
	// AutoUpdateNewer: the server runs a newer release than this computer,
	// which is the one to update.
	AutoUpdateNewer = "newer"
	// AutoUpdateBlocked: the server cannot be updated to this release from
	// here; nothing is tried again until this computer's release changes.
	AutoUpdateBlocked = "blocked"
)

// Variables so tests can shorten them.
var (
	// autoRetryFirst is the delay after a first failed update; each further
	// failure triples it, up to autoRetryMax.
	autoRetryFirst = 5 * time.Minute
	autoRetryMax   = 6 * time.Hour
	// unpublishedRecheck is how long a "not published" answer is trusted.
	unpublishedRecheck = time.Hour
)

// AutoUpdateView is where keeping a server on this computer's release stands.
type AutoUpdateView struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// Failures is how many updates to this release failed in a row.
	Failures      int        `json:"failures,omitempty"`
	NextAttemptAt *time.Time `json:"nextAttemptAt,omitempty"`
}

// autoState is what this computer remembers about keeping one server updated.
type autoState struct {
	view AutoUpdateView
	// target is the release the failures counted toward.
	target string
	next   time.Time
	// noticed is the last notice sent, so each is sent once.
	noticed string
	// unpublished marks a block that lasts only until the release is
	// published, so it is checked again once its answer goes stale.
	unpublished bool
}

// releaseAnswer is a cached answer to whether a release is published.
type releaseAnswer struct {
	published bool
	at        time.Time
}

// AutoUpdateChoice is the wire form of a server's own choice.
func AutoUpdateChoice(on *bool) string {
	switch {
	case on == nil:
		return AutoUpdateDefault
	case *on:
		return AutoUpdateOn
	default:
		return AutoUpdateOff
	}
}

func parseAutoUpdateChoice(choice string) (*bool, error) {
	on, off := true, false
	switch choice {
	case AutoUpdateDefault:
		return nil, nil
	case AutoUpdateOn:
		return &on, nil
	case AutoUpdateOff:
		return &off, nil
	}
	return nil, apierr.Invalid("WORKER_HOST_SETTINGS_INVALID", "autoUpdate must be default, on or off", map[string]any{"field": "autoUpdate"})
}

// AutoUpdateDefaultOn reports whether servers are kept updated by default.
func (s *Service) AutoUpdateDefaultOn(ctx context.Context) (bool, error) {
	return s.registry.WorkerHostAutoUpdateDefault(ctx)
}

// SetAutoUpdateDefault turns keeping servers updated on or off for every
// server that has no choice of its own.
func (s *Service) SetAutoUpdateDefault(ctx context.Context, on bool) error {
	return s.registry.SetWorkerHostAutoUpdateDefault(ctx, on)
}

// AutoUpdateAll updates each opted-in server that is behind this computer.
func (s *Service) AutoUpdateAll(ctx context.Context) {
	mine, err := hostupdate.NormalizeVersion(s.version)
	if err != nil || mine == "" {
		return
	}
	byDefault, err := s.registry.WorkerHostAutoUpdateDefault(ctx)
	if err != nil {
		s.log.Warn("worker hosts: read auto update default", "error", err)
		return
	}
	hosts, err := s.registry.ListWorkerHosts(ctx)
	if err != nil {
		s.log.Warn("worker hosts: list hosts", "error", err)
		return
	}
	for _, host := range hosts {
		if ctx.Err() != nil {
			return
		}
		on := byDefault
		if host.AutoUpdate != nil {
			on = *host.AutoUpdate
		}
		if !on {
			s.dropAuto(host.Name)
			continue
		}
		s.autoUpdate(ctx, host, mine)
	}
}

func (s *Service) autoUpdate(ctx context.Context, host domain.WorkerHost, mine string) {
	name := host.Name
	if job := s.updateOf(name); job != nil && job.State == UpdateRunning {
		return
	}
	if s.unpackagedBuild {
		s.setAuto(name, mine, func(a *autoState) {
			a.view = AutoUpdateView{State: AutoUpdateBlocked, Message: "This computer runs a development build of Orchestrator, which never updates servers on its own"}
		})
		return
	}
	if host.Health.State == domain.WorkerHostStateUnreachable {
		s.setAuto(name, mine, func(a *autoState) {
			if a.view.State != AutoUpdateRetrying && a.view.State != AutoUpdateBlocked {
				a.view = AutoUpdateView{State: AutoUpdateWaiting, Message: "Waiting for the server to answer"}
			}
		})
		return
	}
	theirs, err := hostupdate.NormalizeVersion(s.releaseOf(name))
	if err != nil || theirs == "" {
		return
	}
	switch order := compareReleases(theirs, mine); {
	case order == 0:
		s.setAuto(name, mine, func(a *autoState) { *a = autoState{target: mine, view: AutoUpdateView{State: AutoUpdateCurrent}} })
		return
	case order > 0:
		s.serverNewer(ctx, name, theirs, mine)
		return
	}
	a := s.autoOf(name, mine)
	if (a.view.State == AutoUpdateBlocked && !a.unpublished) || s.now().Before(a.next) {
		return
	}
	if !s.releaseReady(ctx, name, mine) {
		return
	}
	c, _, err := s.clientFor(ctx, name)
	if err != nil {
		s.autoWait(name, mine, "Waiting for the server's credential: "+err.Error())
		return
	}
	busy, err := midTurnSessions(ctx, c)
	if err != nil {
		s.autoWait(name, mine, "Waiting for the server to list its sessions")
		return
	}
	if len(busy) > 0 {
		s.autoWait(name, mine, fmt.Sprintf("Waiting for %d %s to finish %s turn", len(busy), plural(len(busy), "session", "sessions"), plural(len(busy), "its", "their")))
		return
	}
	_, err = s.beginUpdate(ctx, name, UpdateInput{Version: mine}, true)
	switch code := errorCode(err); {
	case err == nil:
		s.setAuto(name, mine, func(a *autoState) { a.view.Message = "" })
	case code == "WORKER_HOST_UPDATE_WOULD_STOP_WORKERS":
		s.autoWait(name, mine, "Restarting the server would stop its sessions; waiting until none is running")
	case code == "WORKER_HOST_UNREACHABLE":
		s.autoWait(name, mine, "Waiting for the server to answer")
	case code == "WORKER_HOST_UPDATE_IN_PROGRESS":
	case code == "WORKER_HOST_UPDATE_NOT_NEEDED":
		s.setAuto(name, mine, func(a *autoState) { *a = autoState{target: mine, view: AutoUpdateView{State: AutoUpdateCurrent}} })
	case code == "WORKER_HOST_UPDATE_DOWNGRADE":
		s.serverNewer(ctx, name, s.releaseOf(name), mine)
	case code == "WORKER_HOST_UPDATE_RELEASE_TOO_OLD", code == "WORKER_HOST_UPDATE_UNSUPPORTED", code == "WORKER_HOST_UPDATE_VERSION_INVALID":
		message := errorMessage(err)
		s.setAuto(name, mine, func(a *autoState) { a.view = AutoUpdateView{State: AutoUpdateBlocked, Message: message} })
		s.noticeOnce(ctx, name, mine, "blocked:"+mine, fmt.Sprintf("Server %s cannot be kept on this computer's release %s: %s", name, mine, message))
	default:
		s.autoFailed(ctx, name, mine, errorMessage(err))
	}
}

// releaseReady reports whether this computer's release is published, so a
// server can install it. A published release is asked about once; an
// unpublished one blocks the server without a notice and is asked about
// again after unpublishedRecheck, in case it was published since. A failed
// check waits for the next pass.
func (s *Service) releaseReady(ctx context.Context, name, mine string) bool {
	s.updateMu.Lock()
	answer, known := s.published[mine]
	s.updateMu.Unlock()
	if !known || (!answer.published && !s.now().Before(answer.at.Add(unpublishedRecheck))) {
		published, err := s.releasePublished(ctx, mine)
		if err != nil {
			s.autoWait(name, mine, "Waiting to confirm that release "+mine+" is published: "+err.Error())
			return false
		}
		answer = releaseAnswer{published: published, at: s.now()}
		s.updateMu.Lock()
		if s.published == nil {
			s.published = map[string]releaseAnswer{}
		}
		s.published[mine] = answer
		s.updateMu.Unlock()
	}
	if !answer.published {
		s.setAuto(name, mine, func(a *autoState) {
			a.unpublished = true
			a.view = AutoUpdateView{State: AutoUpdateBlocked, Message: fmt.Sprintf("No matching release: this computer runs %s, which is not a published release of this fork with a server package, so servers are not updated to it", mine)}
		})
		return false
	}
	s.setAuto(name, mine, func(a *autoState) {
		if a.unpublished {
			*a = autoState{target: mine, noticed: a.noticed}
		}
	})
	return true
}

// autoFinished follows up an update this computer started on its own.
func (s *Service) autoFinished(ctx context.Context, name string, job UpdateView) {
	if job.State == UpdateSucceeded {
		s.setAuto(name, job.To, func(a *autoState) { *a = autoState{target: job.To, view: AutoUpdateView{State: AutoUpdateCurrent}} })
		return
	}
	s.autoFailed(ctx, name, job.To, job.Message)
}

func (s *Service) autoFailed(ctx context.Context, name, target, reason string) {
	var failures int
	var next time.Time
	s.setAuto(name, target, func(a *autoState) {
		failures = a.view.Failures + 1
		next = s.now().UTC().Add(autoRetryDelay(failures))
		a.next = next
		a.view = AutoUpdateView{State: AutoUpdateRetrying, Message: reason, Failures: failures, NextAttemptAt: &next}
	})
	s.log.Warn("worker hosts: automatic server update failed", "host", name, "to", target, "failures", failures, "retry_at", next, "reason", reason)
	s.noticeOnce(ctx, name, target, "failed:"+target, fmt.Sprintf(
		"Server %s could not be updated automatically to %s: %s. It keeps its current release and Orchestrator tries again with growing delays; the next try is at %s. Settings > Servers shows the details.",
		name, target, strings.TrimSuffix(reason, "."), next.Format(time.RFC3339)))
}

func (s *Service) serverNewer(ctx context.Context, name, theirs, mine string) {
	message := fmt.Sprintf("Server %s runs %s, newer than this computer's %s. It is not downgraded; update Orchestrator on this computer instead.", name, theirs, mine)
	s.setAuto(name, mine, func(a *autoState) { a.view = AutoUpdateView{State: AutoUpdateNewer, Message: message} })
	s.noticeOnce(ctx, name, mine, "newer:"+theirs+":"+mine, message)
}

func (s *Service) autoWait(name, target, message string) {
	s.setAuto(name, target, func(a *autoState) {
		a.view.State, a.view.Message, a.view.NextAttemptAt = AutoUpdateWaiting, message, nil
	})
}

// autoRetryDelay is the wait after the given number of failures in a row.
func autoRetryDelay(failures int) time.Duration {
	delay := autoRetryFirst
	for i := 1; i < failures && delay < autoRetryMax; i++ {
		delay *= 3
	}
	return min(delay, autoRetryMax)
}

// noticeOnce tells the orchestrators of the projects that use the server,
// once per key.
func (s *Service) noticeOnce(ctx context.Context, name, target, key, message string) {
	first := false
	s.setAuto(name, target, func(a *autoState) {
		first = a.noticed != key
		a.noticed = key
	})
	if !first || s.orchestrators == nil {
		return
	}
	links, err := s.registry.ListWorkerHostProjects(ctx)
	if err != nil {
		s.log.Warn("worker hosts: list projects for a notice", "host", name, "error", err)
		return
	}
	seen := map[string]bool{}
	for _, link := range links {
		if link.Host != name || seen[link.LocalProjectID] {
			continue
		}
		seen[link.LocalProjectID] = true
		if _, err := s.orchestrators.DeliverToOrchestrator(ctx, link.LocalProjectID, "[Orchestrator] "+message); err != nil {
			s.log.Warn("worker hosts: deliver server update notice", "host", name, "project", link.LocalProjectID, "error", err)
		}
	}
}

// midTurnSessions lists the server's sessions that are in the middle of a
// turn, whoever started them.
func midTurnSessions(ctx context.Context, c *client) ([]string, error) {
	list := *c
	list.timeout = slotCountTimeout
	var listed struct {
		Sessions []struct {
			ID           string `json:"id"`
			IsTerminated bool   `json:"isTerminated"`
			Activity     struct {
				State domain.ActivityState `json:"state"`
			} `json:"activity"`
		} `json:"sessions"`
	}
	if err := list.do(ctx, http.MethodGet, "/api/v1/sessions?active=true", nil, nil, &listed); err != nil {
		return nil, err
	}
	var busy []string
	for _, session := range listed.Sessions {
		if !session.IsTerminated && session.Activity.State == domain.ActivityActive {
			busy = append(busy, session.ID)
		}
	}
	return busy, nil
}

// autoOf returns a copy of the server's auto-update state for the target
// release; a new target starts afresh.
func (s *Service) autoOf(name, target string) autoState {
	var copied autoState
	s.setAuto(name, target, func(a *autoState) { copied = *a })
	return copied
}

// setAuto changes the server's auto-update state for the target release.
func (s *Service) setAuto(name, target string, change func(*autoState)) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	if s.autos == nil {
		s.autos = map[string]*autoState{}
	}
	a, ok := s.autos[name]
	if !ok {
		a = &autoState{target: target}
		s.autos[name] = a
	}
	if a.target != target {
		*a = autoState{target: target, noticed: a.noticed}
	}
	change(a)
}

func (s *Service) dropAuto(name string) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	delete(s.autos, name)
}

// autoViewOf returns a copy of the server's auto-update state, or nil.
func (s *Service) autoViewOf(name string) *AutoUpdateView {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	a, ok := s.autos[name]
	if !ok || a.view.State == "" {
		return nil
	}
	copied := a.view
	return &copied
}

func errorCode(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

func errorMessage(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Message
	}
	return err.Error()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
