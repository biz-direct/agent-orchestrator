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
