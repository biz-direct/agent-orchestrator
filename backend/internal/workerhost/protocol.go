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
// ProtocolSupported which older host versions a controller still accepts. A
// change to the shape of the synced project settings is such a change: hosts
// decode them strictly (see syncedSettingsShapes in protocol_test.go).
const (
	projectResetProtocolVersion = 2
	parkingProtocolVersion      = 3
	ProtocolVersion             = parkingProtocolVersion
)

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

// hostIsBehind reports whether a host whose protocol this controller does not
// support is the side that is behind, so updating the host is the fix: it
// announced an older protocol, or none (0). A host on a newer protocol is
// ahead of this computer; installing this computer's release there would
// downgrade it, so it gets no update command and this computer is told to
// update instead.
func hostIsBehind(hostVersion int) bool {
	return hostVersion < ProtocolVersion
}

// needsUpdateReason describes a host whose protocol this controller does not
// support, naming the side that has to be updated.
func needsUpdateReason(hostVersion int) string {
	switch {
	case hostVersion == 0:
		return "The server runs a release from before worker-host protocol versions; update the server to this computer's release"
	case hostIsBehind(hostVersion):
		return fmt.Sprintf("The server speaks worker-host protocol %d and this computer speaks %d; update the server to this computer's release", hostVersion, ProtocolVersion)
	default:
		return fmt.Sprintf("The server speaks worker-host protocol %d, newer than this computer's %d; update AO on this computer", hostVersion, ProtocolVersion)
	}
}

// needsUpdateError is the refusal of a new worker on a host whose protocol
// this controller does not support. Running workers there are not affected.
// Only a host that is behind is given the command that updates it.
func needsUpdateError(hostName string, hostVersion int, controllerVersion string) error {
	details := map[string]any{"host": hostName, "protocolVersion": hostVersion, "supportedProtocolVersion": ProtocolVersion}
	if !hostIsBehind(hostVersion) {
		return apierr.Conflict("WORKER_HOST_NEEDS_UPDATE",
			fmt.Sprintf("Server %s runs a newer release than this computer and cannot take new workers from it. %s.",
				hostName, needsUpdateReason(hostVersion)),
			details)
	}
	command := UpdateCommand(controllerVersion)
	details["updateCommand"] = command
	return apierr.Conflict("WORKER_HOST_NEEDS_UPDATE",
		fmt.Sprintf("Server %s needs an update before it can take new workers. %s. On the server, run: %s",
			hostName, needsUpdateReason(hostVersion), command),
		details)
}

// hostProtocol asks a host which worker-host protocol it speaks. A host that
// announces none answers 0.
func hostProtocol(ctx context.Context, c *client) (int, error) {
	identity, err := readHostIdentity(ctx, c)
	return identity.WorkerHostProtocol, err
}

func readHostIdentity(ctx context.Context, c *client) (identityResponse, error) {
	var identity identityResponse
	if err := c.do(ctx, http.MethodGet, "/api/v1/identity", nil, nil, &identity); err != nil {
		return identityResponse{}, err
	}
	if c.hostID != "" && identity.HostID != c.hostID {
		return identityResponse{}, errors.Errorf("the address now answers as host %q, not %q", identity.HostID, c.hostID)
	}
	return identity, nil
}

// requireProtocol refuses a new worker (spawn or revival) on a host whose
// protocol this controller does not support. It probes the host each time, so
// a host updated a moment ago is accepted at once.
func (s *Service) requireProtocol(ctx context.Context, c *client, hostName string) error {
	identity, err := readHostIdentity(ctx, c)
	if err != nil {
		return apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not reach server "+hostName+": "+err.Error())
	}
	if !ProtocolSupported(identity.WorkerHostProtocol) {
		return needsUpdateError(hostName, identity.WorkerHostProtocol, s.version)
	}
	c.autoLimit = identity.WorkerHostCapacity == CapacityCapability
	c.limitRecovery = identity.WorkerHostLimitRecovery >= LimitRecoveryCapability
	return nil
}
