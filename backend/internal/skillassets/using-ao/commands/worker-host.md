# ao worker-host

Run workers on a paired server (a worker host: another machine running the
Orchestrator daemon on the LAN: Linux x64, or an Apple Silicon Mac whose
service is a LaunchAgent and runs only while its user is logged in). A remote worker is an ordinary session:
`ao send`, `ao session ls`, `ao session get`, `ao session kill` and
`ao session restore` work on its id, and its reports reach the project's
orchestrator on this computer. It branches from the project's origin, so
commits only on this computer are not visible to it.

## Syntax

```
ao worker-host ls | show <name>
ao worker-host refresh [name]
ao worker-host sign-in <name> [--agent codex]
ao worker-host account ls <name>
ao worker-host account add <name> --account <saved-codex-account>
ao worker-host account default <name> <server-account>
ao worker-host account rm <name> <server-account>
ao worker-host placement [--json]
ao worker-host placement set <local|<server>|pool <server>...|default> [--project <id>]
ao worker-host spawn <server> [ao spawn flags]
ao worker-host set <name> [--worker-limit N|auto] [--retention-days N] [--idle-notice 2h] [--auto-update on|off|default]
ao worker-host update <name> [--version X.Y.Z] [--no-wait] [--force]
ao worker-host auto-update [on|off]
ao worker-host set <name> --worker-limit auto [--memory-target 80] [--min-free-gb 4] [--load-per-core 1.5] [--max-workers N] [--worker-footprint-gb 1.5]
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
| `WORKER_HOST_AT_CAPACITY` | Auto mode refused a start for the memory target, free-memory floor, CPU load or hard cap. The refusal includes the numbers | Wait for headroom and retry, or raise sustained pressure with the user. A pool tries the next eligible server |
| `WORKER_HOST_CAPACITY_UNAVAILABLE` | A fresh resource measurement failed | Refresh the server, then retry |
| `WORKER_HOST_POOL_UNAVAILABLE` | No pool server can take it; lists each server's reason | As for each reason |
| `WORKER_HOST_UNREACHABLE` | The server does not answer | Retry later; raise it if it stays down |
| `WORKER_HOST_NEEDS_SIGN_IN` | GitHub or the coding agent is not signed in there | Ask the user to sign in on the server (Codex: `ao worker-host sign-in <name>` here, which the user approves in a browser), then `ao worker-host refresh <name>` and retry |
| `WORKER_HOST_NEEDS_UPDATE` | The server's release is too old | Ask the user whether to run `ao worker-host update <name>` |
| `WORKER_HOST_BRANCH_NOT_PUSHED` | The start branch has commits origin does not | Have the branch's owner push it, then retry |
| `WORKER_HOST_PROJECT_HAS_NO_REMOTE` | The project has no origin a server can clone | Raise it with the user |
| `WORKER_HOST_PROJECT_MISMATCH` | The server's copy of the project was cloned from another repository than the current origin | Ask the user whether to set origin back or to reset the server's copy (`ao worker-host project reset <server> --project <id>`); the reset is refused while workers of the project run there or its branches hold commits on no remote, and ended workers of the project there can no longer be restored afterwards |

Retry or raise a refusal; never work around it. Do not respawn the task with
`--local` or on another server, and do not kill another worker to free a slot,
unless the user asks.

## Worker limits

Fixed mode counts live workers, including parked workers, against its slot
limit. If a worker is stuck or idle with no PR, raise it with the user, who
decides whether to kill it.

Auto mode admits with actual memory headroom and reserves memory for each
pending start. It defaults to 80% used memory and at least 4 GB free, with
a 1.5 GB start estimate until recent worker RSS is available. The optional CPU
gate uses five-minute load per core. Its suggested threshold is 1.5. Use 0 to
disable the CPU gate, remove the hard cap or return the footprint to learning.
Set a numeric `--worker-limit` to select Fixed. Update older servers to use Auto.

`ao session top` and `ao worker-host ls` show slot usage and available host
measurements. Auto mode can park idle delegated workers during memory pressure,
oldest idle first. It skips working, waiting, pinned and visible workers.
For a pool, fixed servers rank by share of slots free, auto servers by available
memory beyond the target and floor after reservations. In mixed pools, auto
servers use that headroom as a share of the memory budget above the floors.

## Reviving a destroyed remote worker

`ao session restore <id>` brings a destroyed remote worker back on the same
server, on its branch with its conversation. It counts against the worker
limit and is refused like a spawn (`WORKER_HOST_FULL`, `WORKER_HOST_AT_CAPACITY`, unreachable, needs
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
- `sign-in <name>` signs a server in to Codex from this computer with no shell
  on it: it prints the server's own device-code link and code, waits until the
  user approves in a browser, then shows the server re-checked. The Codex
  login is created on the server; this computer's own login is never sent.
  Only Codex is supported. Run it only when the user asks or agrees: the user
  must approve the sign-in.
- `update <name>` updates a server to this computer's release (or `--version`)
  without SSH and waits until it answers on the new release. It is refused
  while the restart would stop its sessions, listing them. Run it only when the
  user asks or agrees, and never pass `--force` on your own.
- `auto-update on` keeps every server whose own setting is `default` on this
  computer's release; `set <name> --auto-update` overrides it per server. Both
  are the user's choice.
- `set` changes the worker limit (1-64 or auto, fixed at 3 by default), the retention period in
  days (default 30) and the idle-notice period (default 2h).
- `add` pairs a server and `rm` forgets one. `rm` is refused while the server
  has live workers; `rm --forget` is for a server gone for good. Both are the
  user's decision.

### Saved Codex accounts

Use `ao worker-host account ls vm` to see the server's Codex accounts, sign-in
state, default, and remaining usage. To add a saved Codex subscription account,
run `ao worker-host account add vm --account Work` (name, email, or account ID).
Wait for the server's link and device code, then open the link in your browser
and approve as the selected account. A unique matching saved server account is
signed in again, even if the main login has the same email. Two matching saved
accounts are ambiguous. To manage the main login, use
`ao worker-host sign-in vm --agent codex`.

Use `ao worker-host account default vm Work` to choose the default for new
workers. `ao worker-host account rm vm Work` removes a saved account and stops
any agents using it. Type `yes` at the prompt, or pass `--yes` in a script.
Their sessions stay saved and continue on the server's default account when
reopened. Use the ID from `account ls`, or a unique name
or email for a saved subscription sign-in. API keys and the server's main CLI
login require an ID. The main CLI login cannot be removed here.

The server creates its own login; the controller never sends its Codex token.
If the wrong email was approved, the controller removes the newly saved server
account and reports `WORKER_HOST_ACCOUNT_MISMATCH`. Ctrl-C cancels a pending
sign-in; on an older server, update it and retry. Machines signed in to the same
OpenAI account share its usage.
