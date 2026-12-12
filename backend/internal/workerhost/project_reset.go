package workerhost

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// ProjectResetView is what resetting a server's copy of a project did.
type ProjectResetView struct {
	Host          string `json:"host"`
	ProjectID     string `json:"projectId"`
	HostProjectID string `json:"hostProjectId"`
	// Unregistered: the server had the project registered and removed it.
	Unregistered bool `json:"unregistered"`
	// RemovedFolder: the server deleted its clone folder.
	RemovedFolder bool `json:"removedFolder"`
	// EndedWorkers are this computer's ended workers of the project there,
	// now marked gone: their clone went with the reset.
	EndedWorkers []string `json:"endedWorkers,omitempty"`
}

// ResetProject removes a server's copy of a local project: the server
// unregisters its project and deletes its clone, so the next spawn there
// clones the project's current origin again. It needs no shell on the server.
//
// It is refused while a worker of the project this computer started runs
// there, or a spawn there is starting, and the server itself refuses while
// any session of that project is live. Servers that predate project reset are told to update.
func (s *Service) ResetProject(ctx context.Context, name, localProjectID string) (ProjectResetView, error) {
	localProjectID = strings.TrimSpace(localProjectID)
	if localProjectID == "" {
		return ProjectResetView{}, apierr.Invalid("WORKER_HOST_PROJECT_REQUIRED", "Name the project whose copy on the server to reset", map[string]any{"field": "projectId"})
	}
	c, host, err := s.clientFor(ctx, name)
	if err != nil {
		return ProjectResetView{}, err
	}
	remoteID := RemoteProjectID(host.Name, localProjectID)
	view := ProjectResetView{Host: host.Name, ProjectID: localProjectID, HostProjectID: remoteID}
	version, err := hostProtocol(ctx, c)
	if err != nil {
		return view, apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not reach server "+host.Name+": "+err.Error())
	}
	if version != projectResetProtocolVersion && !ProtocolSupported(version) {
		return view, s.resetNeedsUpdate(host.Name, version)
	}

	unreachable := false
	if live, err := s.liveProjectWorkers(ctx, host.Name, localProjectID); err != nil {
		return view, err
	} else if len(live) > 0 {
		refresh, cancel := context.WithTimeout(ctx, liveReadTimeout)
		unreachable = s.SyncHost(refresh, host.Name, false) != nil
		cancel()
	}
	// Holding the host's slot lock keeps a spawn from being admitted, and
	// cloning the project again, while the server removes it.
	claims := s.slots.of(host.Name)
	claims.mu.Lock()
	defer claims.mu.Unlock()
	live, err := s.liveProjectWorkers(ctx, host.Name, localProjectID)
	if err != nil {
		return view, err
	}
	if len(live) > 0 || len(claims.pending) > 0 {
		return view, projectLiveWorkersError(host.Name, remoteID, live, len(claims.pending), unreachable)
	}

	var removed struct {
		Unregistered  bool `json:"unregistered"`
		RemovedFolder bool `json:"removedFolder"`
	}
	if err := c.do(ctx, http.MethodDelete, "/api/v1/remote-host/projects/"+url.PathEscape(remoteID), nil, nil, &removed); err != nil {
		return view, s.resetRefusal(host.Name, remoteID, version, err)
	}
	view.Unregistered, view.RemovedFolder = removed.Unregistered, removed.RemovedFolder
	view.EndedWorkers = s.forgetProjectWorkers(ctx, host.Name, remoteID)
	s.log.Info("worker hosts: reset the server's copy of a project", "host", host.Name, "project", remoteID, "unregistered", removed.Unregistered, "removedFolder", removed.RemovedFolder)
	return view, nil
}

// forgetProjectWorkers marks this computer's workers in the reset host project
// as gone, with the reset as the reason, so none is offered for restore.
// Workers in another host project of the same local project, such as one
// from a link made before host projects carried the host's name, keep theirs.
func (s *Service) forgetProjectWorkers(ctx context.Context, hostName, remoteID string) []string {
	store, err := s.mirrorStore()
	if err != nil {
		return nil
	}
	workers, err := store.ListMirroredRemoteWorkers(ctx)
	if err != nil {
		s.log.Warn("worker hosts: list workers after a project reset", "host", hostName, "error", err)
		return nil
	}
	reason := fmt.Sprintf("the server's copy of project %s, with its branches, was reset on %s", remoteID, s.now().UTC().Format("2006-01-02"))
	var ended []string
	for _, worker := range workers {
		if worker.Host != hostName || worker.RemoteProjectID != remoteID || worker.Mirror.Gone {
			continue
		}
		worker.Mirror.GoneReason = reason
		s.recordGone(ctx, worker)
		ended = append(ended, worker.SessionID)
	}
	return ended
}

func (s *Service) liveProjectWorkers(ctx context.Context, hostName, localProjectID string) ([]LiveWorker, error) {
	live, err := s.liveMirrored(ctx, hostName)
	if err != nil {
		return nil, err
	}
	out := live[:0]
	for _, worker := range live {
		if worker.ProjectID == localProjectID {
			out = append(out, worker)
		}
	}
	return out, nil
}

// resetNeedsUpdate refuses a reset on a server whose protocol has no reset
// route, naming the side to update.
func (s *Service) resetNeedsUpdate(hostName string, hostVersion int) error {
	details := map[string]any{"host": hostName, "protocolVersion": hostVersion, "supportedProtocolVersion": ProtocolVersion}
	message := fmt.Sprintf("Server %s cannot reset its copy of a project from here. %s.", hostName, needsUpdateReason(hostVersion))
	if hostIsBehind(hostVersion) {
		command := UpdateCommand(s.version)
		details["updateCommand"] = command
		message += fmt.Sprintf(" Update it with ao worker-host update %s (or Update server in Settings > Servers), or on the server run: %s", hostName, command)
	}
	return apierr.Conflict("WORKER_HOST_NEEDS_UPDATE", message, details)
}

// resetRefusal words the server's refusal of the reset.
func (s *Service) resetRefusal(hostName, remoteID string, version int, err error) error {
	var remote *RemoteError
	if errors.As(err, &remote) {
		switch remote.Code {
		case "HOST_PROJECT_HAS_LIVE_SESSIONS":
			sessions, _ := remote.Details["sessions"].([]any)
			ids := make([]string, 0, len(sessions))
			for _, id := range sessions {
				if text, ok := id.(string); ok {
					ids = append(ids, text)
				}
			}
			return apierr.Conflict("WORKER_HOST_PROJECT_HAS_LIVE_WORKERS",
				fmt.Sprintf("Server %s still runs sessions of project %s: %s. Stop them (ao session kill <id>) or wait for them to finish, then reset again.", hostName, remoteID, strings.Join(ids, ", ")),
				map[string]any{"host": hostName, "hostProjectId": remoteID, "sessions": ids})
		case "HOST_PROJECT_HAS_UNPUSHED_BRANCHES":
			branches, _ := remote.Details["branches"].([]any)
			return apierr.Conflict("WORKER_HOST_PROJECT_HAS_UNPUSHED_BRANCHES",
				fmt.Sprintf("Server %s refused to reset project %s. %s. Restore each worker and push its branch (or let it open a PR), then reset again.", hostName, remoteID, strings.TrimSuffix(remote.Message, ".")),
				map[string]any{"host": hostName, "hostProjectId": remoteID, "branches": branches})
		case "HOST_PROJECT_NOT_MANAGED", "HOST_PROJECT_FOLDER_IN_USE":
			return apierr.Conflict("WORKER_HOST_PROJECT_NOT_MANAGED",
				"Server "+hostName+" left project "+remoteID+" as is: "+remote.Message,
				map[string]any{"host": hostName, "hostProjectId": remoteID})
		}
		if remote.Status == http.StatusNotFound || remote.Status == http.StatusNotImplemented {
			return s.resetNeedsUpdate(hostName, min(version, projectResetProtocolVersion-1))
		}
	}
	return remoteFailure("WORKER_HOST_PROJECT_RESET_FAILED", "Server "+hostName+" could not reset project "+remoteID, err)
}

// projectLiveWorkersError refuses a reset while workers of the project run on
// the server, naming each one so they can be stopped first.
func projectLiveWorkersError(hostName, remoteID string, live []LiveWorker, starting int, unreachable bool) error {
	parts := make([]string, 0, len(live))
	for _, worker := range live {
		label := worker.ID
		if worker.Name != "" {
			label += fmt.Sprintf(" %q", worker.Name)
		}
		parts = append(parts, label)
	}
	var message string
	switch {
	case len(live) == 1:
		message = fmt.Sprintf("Server %s still runs a worker of this project: %s", hostName, parts[0])
	case len(live) > 1:
		message = fmt.Sprintf("Server %s still runs %d workers of this project: %s", hostName, len(live), strings.Join(parts, ", "))
	default:
		message = fmt.Sprintf("Server %s is starting a worker", hostName)
	}
	if len(live) > 0 && starting > 0 {
		message += fmt.Sprintf(", and %d more being started", starting)
	}
	message += fmt.Sprintf(". Resetting %s would delete the clone they work in. Stop each worker (ao session kill <id>) or wait for it to finish, then reset again.", remoteID)
	if unreachable {
		message += " The server cannot be reached right now, so this is what it last reported."
	}
	return apierr.Conflict("WORKER_HOST_PROJECT_HAS_LIVE_WORKERS", message, map[string]any{
		"host": hostName, "hostProjectId": remoteID, "liveWorkers": len(live), "starting": starting, "unreachable": unreachable, "workers": live,
	})
}
