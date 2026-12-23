# ao orchestrator

Manage orchestrators. `ls` lists orchestrator sessions. The other subcommands
are the Orchestrator V2 names for project commands and call the same daemon
routes: an orchestrator's ID is its project ID, so `ao project ...` and
`--project <id>` keep working. In V2, pass your ID as `--orchestrator <id>` to
`ao spawn` and `ao session` commands; it is an alias of `--project`.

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

---

### ao orchestrator get

Fetch one orchestrator's config. Same as `ao project get`.

```
ao orchestrator get <id> [--json]
```

---

### ao orchestrator set-config

Update an orchestrator's config. Same flags as `ao project set-config`,
including `--orchestrator-rules`, `--agent-rules`, `--done-reports`,
`--silent-workers`, `--paused` and `--digest on|off` (off by default: on
shows the user your background updates as chat messages; off keeps nothing
for them).

```
ao orchestrator set-config <id> [flags]
```

---

### ao orchestrator set-objective-rules

Replace the rules an orchestrator follows for its objective, and attach or
remove its PR watch tool. Attach PR watch only when the objective has you come
back to the same pull requests, or the user asks you to watch one. Watches
already set still fire after it is removed. Enabling the tool creates no watches.
Record which PRs qualify, the trigger and the next action in the rules, then
use `ao follow-up watch --pr` for each qualifying PR. Add a daily 9 am brief
only when the objective needs it. Turning it off preserves user-created routines. Pass the whole
text; an empty string clears them, and the orchestrator then writes its own.
These are separate from `--orchestrator-rules`, which are the user's and win
where they differ. The objective itself is changed only by the user, in the
orchestrator's settings.

```
ao orchestrator set-objective-rules <id> [--rules "<text>"] [--pr-watch on|off] [--pr-watch-limit <n>|all] [--morning-brief on|off] [--json]
```

`--pr-watch-limit` is how many different PRs the orchestrator may watch at once,
5 by default and at most 50 (`all`). Raise it only when the user asks you to
watch more or all of their PRs; a new objective starts again at 5.

---

### ao orchestrator pause / unpause

Shorthand for `ao orchestrator set-config <id> --paused true|false`. While
paused, nothing wakes the orchestrator except the user's messages, which still
bring waiting reports along. Pausing takes effect at once, without a restart, so
the `orchestrator.yaml` in the orchestrator's prompt can be older.

Nothing held is lost:

- Blocked and done reports, routine results, due follow-ups and due routines wait for the
  unpause. They come in one message that starts `While paused:` with a summary
  of each, followed by the details.
- What you write on a background wake becomes a line in the user's digest when the
  digest is on. When it is off, it waits and is sent after the unpause, unless it
  starts with `[digest]` and has no question mark: that is dropped, as usual with
  the digest off. Answers to the user's own messages are never held: give them
  right away.

```
ao orchestrator pause <id> [--json]
ao orchestrator unpause <id> [--json]
```

---

### ao orchestrator routine

Same as `ao routine`; see commands/routine.md.

```
ao orchestrator routine add <id> --name <name> --schedule "<cron>" <instruction>
ao orchestrator routine list [id]
ao orchestrator routine remove <routine-id> [--orchestrator <id>]
ao orchestrator routine pause|resume <routine-id> [--orchestrator <id>]
```

## When reports reach you

These `set-config` settings decide which worker reports wake an Orchestrator V2
orchestrator. The others come with its next wake or the user's next message.

| Setting | Value | What happens |
|---|---|---|
| `--done-reports` | `wake` (default) | A done report wakes you |
| | `log` | It waits for your next wake, unless a follow-up is waiting for it or no other worker is still running |
| `--silent-workers` | `log` (default) | A worker that stopped mid-task without reporting adds one note to your next wake |
| | `wake` | That note wakes you |
| | `off` | No note is written |

A routine worker's result wakes you whatever these are set to, unless you are
paused. The finer timing:

- **Gathering:** while you are idle, a report that wakes you waits up to 20
  seconds, so reports arriving together come in one wake.
- **Repeats:** when a worker sends the same blocked report again within 15
  minutes of one you received, the repeat does not wake you at once. It comes
  with your next wake, or wakes you when the 15 minutes are over. A blocked
  report with different text wakes you as usual.
- **Overdue waits:** when a waiting report named how long (`--for`) and the
  worker is still quiet after that, you get one note. It follows
  `--silent-workers`: it wakes you on `wake` and is not written on `off`.
- **Old done reports:** a done report that has waited 60 minutes for a wake also goes to
  the user's digest when the digest is on. You still get it with your next wake.

The digest is off by default and the user turns it on in the orchestrator's
settings. While it is off, a reply that starts with `[digest]` is dropped,
unless it asks the user a question with a question mark: that goes to the chat
like any other reply, so it waits while the user is writing and follows the pause rules above.

## Examples

```bash
# List all orchestrator sessions
ao orchestrator ls
```

```bash
# List orchestrator sessions as JSON
ao orchestrator ls --json
```

```bash
# Replace your rules and wake on every done report
ao orchestrator set-config my-orch --orchestrator-rules "<text>" --done-reports wake

# Hold every wake until unpaused
ao orchestrator pause my-orch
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
- A remote worker holds its server's slot until the session ends, including
  while parked. Raise a stuck worker, or one idle with no PR, with the user
  instead of killing it yourself.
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
- Park, wake, pin and unpin also reach workers on compatible paired servers
  (`--worker-host`). A server auto-parks workers using the controller’s parking
  settings from spawn or restore. Older servers answer park or wake with
  `SESSION_ON_WORKER_HOST`. Reach those workers with `ao send` and keep their
  existing sessions.
