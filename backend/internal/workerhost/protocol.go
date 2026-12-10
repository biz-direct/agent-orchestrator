package workerhost

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// ProtocolVersion is the worker-host protocol this daemon speaks, as a worker
// host (reported by GET /api/v1/identity) and as a controller. Bump it only
// when the contract between a controller and its worker hosts changes in a way
// an older peer cannot follow, not on every release; then decide in
// ProtocolSupported which older host versions a controller still accepts.
const ProtocolVersion = 1

// ProtocolSupported reports whether a controller built from this release can
// start workers on a host that announces version. Zero means the host
// announced none: a release from before the protocol was versioned, which is
// treated as needing an update.
func ProtocolSupported(version int) bool {
	return version == ProtocolVersion
}

// workerHostInstallScript is the fork's worker-host installer. It is read from
// main, not from a release tag, because releases cut before it existed do not
// carry it. It installs the Linux x64 server package of the release it is
// given, after checking its checksum, and restarts the server's service
// without stopping its sessions.
const workerHostInstallScript = "https://raw.githubusercontent.com/biz-direct/agent-orchestrator/main/scripts/install-worker-host.sh"

// UpdateCommand is the command, run on a worker host, that installs the
// server package of the controller's release. An unversioned (development)
// controller names no release.
func UpdateCommand(controllerVersion string) string {
	command := "curl -fsSL " + workerHostInstallScript + " | bash"
	if version := strings.TrimPrefix(strings.TrimSpace(controllerVersion), "v"); version != "" {
		command += " -s -- --version " + version
	}
	return command
}

// needsUpdateReason describes a host whose protocol this controller does not
// support.
func needsUpdateReason(hostVersion int) string {
	if hostVersion == 0 {
		return "The server runs a release from before worker-host protocol versions; update it to this computer's release"
	}
	return fmt.Sprintf("The server speaks worker-host protocol %d and this computer speaks %d; update the server to this computer's release", hostVersion, ProtocolVersion)
}

// needsUpdateError is the refusal of a new worker on a host that needs an
// update. Running workers there are not affected.
func needsUpdateError(hostName string, hostVersion int, controllerVersion string) error {
	return apierr.Conflict("WORKER_HOST_NEEDS_UPDATE",
		fmt.Sprintf("Server %s needs an update before it can take new workers. %s. On the server, run: %s",
			hostName, needsUpdateReason(hostVersion), UpdateCommand(controllerVersion)),
		map[string]any{"host": hostName, "protocolVersion": hostVersion, "supportedProtocolVersion": ProtocolVersion, "updateCommand": UpdateCommand(controllerVersion)})
}

// hostProtocol asks a host which worker-host protocol it speaks. A host that
// announces none answers 0.
func hostProtocol(ctx context.Context, c *client) (int, error) {
	var identity struct {
		HostID             string `json:"hostId"`
		WorkerHostProtocol int    `json:"workerHostProtocol"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/identity", nil, nil, &identity); err != nil {
		return 0, err
	}
	if c.hostID != "" && identity.HostID != c.hostID {
		return 0, errors.Errorf("the address now answers as host %q, not %q", identity.HostID, c.hostID)
	}
	return identity.WorkerHostProtocol, nil
}

// requireProtocol refuses a new worker (spawn or revival) on a host whose
// protocol this controller does not support. It probes the host each time, so
// a host updated a moment ago is accepted at once.
func (s *Service) requireProtocol(ctx context.Context, c *client, hostName string) error {
	version, err := hostProtocol(ctx, c)
	if err != nil {
		return apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not reach server "+hostName+": "+err.Error())
	}
	if !ProtocolSupported(version) {
		return needsUpdateError(hostName, version, s.version)
	}
	return nil
}
