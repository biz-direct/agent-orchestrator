# 9. Controller and worker host

Date: 2026-12-10
Status: Accepted (fork)

## Context

The user orchestrates from a laptop that runs out of CPU and memory, and has a
larger machine on the home network. AO could already reach another machine's
daemon over its authenticated **LAN Listener** (the remote-host feature) and
could move a whole project there, but it could not keep the orchestrator on the
laptop and run only the heavy workers elsewhere. A CLI-only spike (fork PR #77)
proved that a daemon can start, message, terminate and restore workers on
another daemon through that listener's existing routes, with no change on the
other machine. Spec: fork issue #78.

## Decision

Split responsibilities between two roles, using only routes both daemons
already serve.

The **Controller** (the laptop's daemon) owns:

- the **Worker Host** registry, in its database (name, address, host identity,
  worker limit, retention period, idle-notice period, last known state), and
  each host's scoped credential, in an owner-only file under the AO data
  directory. The credential is never written to the database, an API response
  or a log line;
- pairing: it probes `GET /api/v1/identity`, refuses its own host id, and
  exchanges the host's **Connection Password** for a scoped credential. The
  password is not stored;
- health: it checks each host's identity, credential, live worker count and
  GitHub and agent sign-in and worker-host protocol version, and keeps a state
  of connected, unreachable, needs sign-in or needs update;
- placement, the worker limit, forwarding of session commands, the report relay
  and notices to its orchestrator.

The **Worker Host** owns everything about its sessions' lives: workspace, agent
process, SCM observation, delivery of review comments and CI failures, and
termination when the PR is done. It has its own GitHub and agent sign-ins. The
controller never sends it credentials.

The controller calls the worker host over plain HTTP on the home network at its
LAN address, with every call pinned to the host identity seen at pairing
(`X-AO-Expected-Host-ID`). No tunnel is involved. The controller's
`/api/v1/worker-hosts` routes are served on the **Loopback Listener** only; the
LAN Listener blocks the whole prefix.

**Single controller.** A worker host holds one scoped account credential, so it
has one controller at a time. Pairing it from another computer replaces the
credential; the first controller then sees the host as unreachable and must pair
again. Sharing a worker host between controllers is out of scope.

## Consequences

- Traffic between controller and worker host is unencrypted, protected by the
  scoped credential and identity pinning. This is acceptable only on a trusted
  home network, like the LAN Listener itself (ADR 0001).
- A worker host can push to every repository its own GitHub sign-in reaches, so
  it must be a machine the user controls.
- A machine used as a worker host should not also be connected through the AO
  Cloud remote-hosts screen, which relies on the same single credential.
- The feature lives in `backend/internal/workerhost` and plugs into upstream
  code at the daemon wiring, the router and the LAN block list.
