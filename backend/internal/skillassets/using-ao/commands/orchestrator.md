# ao orchestrator

Manage orchestrator sessions.

## Syntax

```
ao orchestrator <subcommand> [flags]
```

## Subcommands

---

### ao orchestrator ls

List orchestrator sessions. Aliases: `ls`, `list`.

**Syntax:**
```
ao orchestrator ls [flags]
```

**Flags:**

| Flag | Meaning | Default / Required |
|---|---|---|
| `--json` | Output as JSON | - |

## Examples

```bash
# List all orchestrator sessions
ao orchestrator ls
```

```bash
# List orchestrator sessions as JSON
ao orchestrator ls --json
```

## Remote workers

Workers may run on paired servers. [worker-host.md](worker-host.md) has the
commands, refusal codes and server upkeep.

- Placement decides where a new code worker runs: the project's setting, else
  the global one (`ao worker-host placement`). Orchestrators and non-code
  sessions stay on this computer. Override it for one worker only when the user
  or the task asks: `--local`, `--worker-host <name>` or `--worker-host pool`.
- A spawn placed on a server never falls back to another machine. Retry a
  refused spawn later or raise it with the user; never work around it with
  `--local`, another server, or by killing a worker to free a slot.
- After the user signs in on a server or fixes it, `ao worker-host refresh
  <name>` checks it now. `ao worker-host update <name>`, `auto-update`,
  placement and pairing are the user's decisions.
- A remote worker is never parked and holds its server's slot until its PR
  merges or closes, or it is killed. Raise a stuck worker, or one idle with no
  PR, with the user instead of killing it yourself.
- `ao session restore <id>` revives a destroyed remote worker on the same
  server with its branch and conversation, within the server's retention
  period. It is refused like a spawn when the server cannot take it.

## Managing machine resources

An orchestrator manages this computer's memory the way the user would. The
commands and their rules are in [session.md](session.md) (`ao session park`,
`wake`, `pin` and `top`) and [spawn.md](spawn.md) (memory pressure).

- Rely on automatic parking. AO parks a worker that reported `--done` and has
  been quiet for 2 minutes, or one idle for the idle period, keeping its
  worktree and conversation. Do not kill finished workers to free memory, and
  do not keep idle ones alive with messages.
- To follow something up later, park the worker with
  `ao session park <id> --wake-at 2h --note "<what to check>"` instead of
  keeping it, or yourself, busy waiting. AO wakes it then and delivers the note.
- Read `ao session top` before spawning a batch of workers. Spawn fewer under
  `warn` pressure; under `critical`, start one at a time or wait, since AO is
  already parking idle workers. `SESSIONS` counts live and parked sessions and
  `SERVERS` shows the slots in use on each paired server.
- A parked worker is reachable: `ao send` wakes it before delivering, and its
  PR's CI failures, review comments and conflicts still wake it. Do not respawn
  its task.
- `ao session pin <id>` keeps a worker from being parked automatically. Pin
  only one the user needs kept running.
- Park and wake work only on workers on this computer; pin and unpin also
  reach a worker on a paired server. A worker on a paired server
  (`--worker-host`) is never parked and holds one of that server's slots
  until it ends. It answers park or wake with
  `SESSION_ON_WORKER_HOST` (`SESSION_NOT_FOUND` from an older daemon). Neither
  means it ended, so do not respawn it: follow it up with `ao send`, and its
  PR nudges still reach it.
