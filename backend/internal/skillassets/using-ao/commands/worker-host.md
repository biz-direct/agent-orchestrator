# ao worker-host

Run workers on a paired server (a worker host: another machine running the
Orchestrator daemon on the LAN). A remote worker is an ordinary session:
`ao send`, `ao session ls`, `ao session get`, `ao session kill` and
`ao session restore` work on its id, and its reports reach the project's
orchestrator on this computer. It branches from the project's origin, so
commits only on this computer are not visible to it.

## Syntax

```
ao worker-host ls | show <name>
ao worker-host refresh [name]
ao worker-host placement [--json]
ao worker-host placement set <local|<server>|pool <server>...|default> [--project <id>]
ao worker-host spawn <server> [ao spawn flags]
ao worker-host set <name> [--worker-limit N] [--retention-days N] [--idle-notice 2h] [--auto-update on|off|default]
ao worker-host update <name> [--version X.Y.Z] [--no-wait] [--force]
ao worker-host auto-update [on|off]
ao worker-host add <name> --url <ip:port> [--worker-limit N] [--password-stdin]
ao worker-host rm <name> [--forget]
ao worker-host project reset <server> --project <id>
```

## Placement

A new worker that will produce code and a PR runs where its project's
placement says, or the global default when the project has none
(`ao worker-host placement` shows both). Orchestrators, document sessions,
standalone sessions, pipeline tasks, crews, cues and automations always stay
on this computer. A pool sends each new worker to its least-loaded server that
can take it. `ao spawn` prints where the worker was placed and why
(`placed on vm (project setting)`).

Override placement for one session:

| Flag | Runs the session |
|---|---|
| `--local` (same as `--worker-host local`) | On this computer |
| `--worker-host <name>` | On that server (`ao worker-host spawn <name>` is the same) |
| `--worker-host pool` | On the least-loaded server of the project's pool, or of every server |

Use an override only when the user or the task asks for it. Changing
placement (`placement set`) is the user's choice.

## Refusals

A spawn placed on a server never falls back to this computer or another
server. When the server cannot take the worker, nothing is started and the
error says why:

| Code | Meaning | What to do |
|---|---|---|
| `WORKER_HOST_FULL` | Every slot is taken; the message lists each holder, how long it has been alive and idle, and whether it has a PR | Wait for one to finish, then retry. Raise a stuck or long-idle holder with the user |
| `WORKER_HOST_POOL_UNAVAILABLE` | No pool server can take it; lists each server's reason | As for each reason |
| `WORKER_HOST_UNREACHABLE` | The server does not answer | Retry later; raise it if it stays down |
| `WORKER_HOST_NEEDS_SIGN_IN` | GitHub or the coding agent is not signed in there | Ask the user to sign in on the server, then `ao worker-host refresh <name>` and retry |
| `WORKER_HOST_NEEDS_UPDATE` | The server's release is too old | Ask the user whether to run `ao worker-host update <name>` |
| `WORKER_HOST_BRANCH_NOT_PUSHED` | The start branch has commits origin does not | Have the branch's owner push it, then retry |
| `WORKER_HOST_PROJECT_HAS_NO_REMOTE` | The project has no origin a server can clone | Raise it with the user |
| `WORKER_HOST_PROJECT_MISMATCH` | The server's copy of the project was cloned from another repository than the current origin | Ask the user whether to set origin back or to reset the server's copy (`ao worker-host project reset <server> --project <id>`); the reset is refused while workers of the project run there or its branches hold commits on no remote, and ended workers of the project there can no longer be restored afterwards |

Retry or raise a refusal; never work around it. Do not respawn the task with
`--local` or on another server, and do not kill another worker to free a slot,
unless the user asks.

## Remote workers that hold slots

A remote worker is never parked: it holds one of its server's slots until it
ends. It ends when its PR merges or closes, or when it is killed. A worker
that is stuck, or idle with no PR, keeps its slot: raise it with the user, who
decides whether to kill it. Before spawning several workers, `ao session top`
(`SERVERS`) or `ao worker-host ls` shows the free slots.

## Reviving a destroyed remote worker

`ao session restore <id>` brings a destroyed remote worker back on the same
server, on its branch with its conversation. It counts against the worker
limit and is refused like a spawn (`WORKER_HOST_FULL`, unreachable, needs
sign-in, needs update): retry or raise it. After the server's retention period
(30 days by default) it is refused with `WORKER_HOST_SESSION_EXPIRED` or
`WORKER_HOST_SESSION_GONE`, and after its server was removed with
`WORKER_HOST_REMOVED`; then start a new worker, whose pushed branch and PR are
unaffected. Details: "Reviving a remote worker" in [session.md](session.md).

## Server state, refresh and updates

- `ls` and `show` give each server's state (`connected`, `unreachable`,
  `needs sign-in` or `needs update`), the reason, and its live workers out of
  its limit (`WORKERS 2/3`). A check runs every
  30 seconds; `refresh [name]` checks now, for example right after the user
  signs in on the server or fixes its network.
- `update <name>` updates a server to this computer's release (or `--version`)
  without SSH and waits until it answers on the new release. It is refused
  while the restart would stop its sessions, listing them. Run it only when the
  user asks or agrees, and never pass `--force` on your own.
- `auto-update on` keeps every server whose own setting is `default` on this
  computer's release; `set <name> --auto-update` overrides it per server. Both
  are the user's choice.
- `set` changes the worker limit (1-64, default 3), the retention period in
  days (default 30) and the idle-notice period (default 2h).
- `add` pairs a server and `rm` forgets one. `rm` is refused while the server
  has live workers; `rm --forget` is for a server gone for good. Both are the
  user's decision.
