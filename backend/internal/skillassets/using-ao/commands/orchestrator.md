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
- Park, wake, pin and unpin also reach workers on compatible paired servers
  (`--worker-host`). A server auto-parks workers using the controller’s parking
  settings from spawn or restore. Older servers answer park or wake with
  `SESSION_ON_WORKER_HOST`. Reach those workers with `ao send` and keep their
  existing sessions.
