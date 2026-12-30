# Smart Routing policy

Smart Routing can recommend or select a harness, model, effort, and subscription account for a new local worker. Native review has its own optional reviewer pair.

## Project file

The source is `.ao/routing.yaml` under the registered project root, not under a worker's separate worktree. A missing file defines only **Fast** and **General** and does not change the project's worker defaults.

```yaml
version: 1
categories:
  - id: general
    choices:
      - harness: codex
        model: gpt-6.2-sol
      - harness: claude-code
        model: opus
  - id: visual-ui
    description: Match a mockup or improve layout and interaction, not every frontend fix.
    selection: ordered
    choices:
      - harness: codex
        model: gpt-6.3-astra
        effort: low
        higherEffort: medium
```

- **Fast** is for bounded, low-risk work with a clear check. Without configured choices, it resolves to General.
- **General** is the default. Without choices it leaves the project's worker defaults in place.
- All other categories are project-defined. Give each a unique ID of 1–63 lowercase letters, digits, and hyphens, a description, and at least one choice. Choices retain their listed order. Use IDs offered by the named harness, not display names. Use `effort` and `higherEffort` only for effort IDs you want to allow on that model. A choice with `higherEffort` also needs a normal `effort`.

A named category on the request takes precedence over an orchestrator's suggestion. An unknown explicit category is refused; an unknown suggestion resolves to General. The reader refuses malformed files, links, and files over 64 KiB. Reading and preview never write the policy or launch anything; only the edit below writes it.

## Preview a route

```sh
ao project route-preview my-project --suggested-category visual-ui --effort-hint higher
ao project route-preview my-project --category general --json
ao call project.route-preview --input '{"id":"my-project","category":"visual-ui"}'
ao project route-preview my-project --server build-box
```

Preview checks approved choices against saved local model discovery and installed-version requirements. If neither effort is configured, the model's own default applies. Preview can use a successful snapshot while a refresh runs and skips unreadable catalogs with an explanation. Use the regular model picker to load or refresh missing catalogs.

Routed categories use `selection: balanced` by default. Each eligible local Claude or Codex subscription account gets one weight, based on the fullest applicable window for its first eligible model in policy order. The selector multiplies the remaining fraction of that window by a reset factor between 1 and 2 (higher as the reset approaches) and divides by one plus the number of live routed workers bound to the account. Workers on the same subscription (the same provider and email) count together, whether they run on this computer or on a paired server. Policy order breaks ties between choices, and the default account breaks ties for the same choice. Preview and the session's launch decision include the limiting usage window, live worker count, and score for each account.

A missing or incomplete reading, a reading older than five minutes, or an expired window provides a neutral 50% baseline. Fresh verified exhaustion rules out the choice for that model, including when paid overage is enabled. Known per-token logins and custom endpoints are excluded from automatic subscription selection. On mode checks the selected account before launch and continues to the next ranked account if the login is unavailable.

Set `selection: ordered` to keep the prior default-account behavior. The first available choice wins unless its subscription is at least 95% used or the provider reports exhaustion and a later approved choice has verified room. The ordered selector retains its existing paid-overage restriction.

A manual `--harness`, `--model`, `--effort`, or `--account` pin bypasses routing without validating or changing the pin. The equivalent API is `GET /api/v1/projects/{id}/routing/preview`, available with project read access. `--server <name>` (`server` in the API) previews the route a worker placed on that paired server would get, with the server's accounts, usage and models. The result is a recommendation, not a launch or account-availability guarantee: preview does not classify tasks, refresh subscription readings, spend reset credits, start a turn, or change project files or sessions.

## Use routing for new workers

Project settings use `smartRouting.mode`: **Off** (the default) leaves task creation unchanged, **Preview** records a recommendation but launches with the usual settings, and **On** uses the approved choice at launch. The setting is stored in Orchestrator, not in the repository. The session's `routingDecision` uses the same shape as route preview and describes that one launch decision.

```sh
ao spawn --project my-project --name "Tighten onboarding" --suggested-category visual-ui --effort-hint higher
```

Use `--category` to request a category explicitly. Unknown suggestions use General. In On mode, an explicit specialty that cannot be honored asks for a manual choice instead; a harness, model, effort, or account pin takes precedence. Routing applies to ordinary workers, including orchestrator delegation and queued starts, on this computer or placed on a server. It does not apply to pipelines, crews, scheduled tasks, reviewer launches, standalone sessions, transfers, imports, restores or forks. It does not change the agent mid-task.

A worker placed on a server is routed on this computer with that server's signed-in accounts, their usage and live workers, and the server's model lists. A choice the server cannot run is skipped with the reason: an agent that is not installed or not signed in there, a model it does not list, or a subscription with no usage left there. In On, when no approved choice can run on a named server, the start is refused with the reasons, as it is on this computer. A server too old to report its models is named with "update <server> to route its workers". In a pool, servers where no approved choice can run are skipped without being marked as failing, and among servers with a free slot the one where the routed choice has the most usage left is picked; the placement note says "most usage left". The routing log names the server, and the worker's details show the decision.

Explicit Chat Fast mode or an auto-compaction window also keeps the usual launch. If configured General choices are unavailable, Smart Routing can keep the project default when its subscription has verified room. An unreadable policy still asks for a manual choice in On and reports the policy error.

In the desktop app, **New Task** shows a **Category** picker (General unless you choose another) and the routing explanation. For a task placed on a server the explanation starts with "On <server>:" and uses that server's accounts and models; for a pool it says the route is picked on the server the pool chooses, when the task starts. In On, the agent, model, and effort pickers show the routed choice. In Preview, the task starts with the project's defaults and the explanation shows what routing would pick. A balanced decision lists the account, remaining usage, and weight for each candidate. Choosing an agent, model, effort, or account yourself pins the launch and skips routing. If the policy can't be read, the explanation shows the error. In On, pick an agent, model, or effort to start the task. A routed worker's **Smart routing** section in its details shows the launch decision.

## Edit categories

In the desktop app, open **Project settings → Smart routing** to see the categories, edit one (guidance, ordered agent/model choices, and normal and higher effort from the saved model catalog), and preview a route. Every edit shows the change summary and diff from a dry run before you apply it. The **Mode** row switches the project between Off, Preview and On. You can also ask your orchestrator to add, update, or remove a category, or run the same commands yourself. The orchestrator can suggest a category but changes the policy only when you ask it to.

```sh
ao project routing my-project
ao project routing-edit my-project add visual-ui --revision <rev> \
  --description "Match a mockup or improve layout and interaction." \
  --choice harness=codex,model=gpt-6.3-astra,effort=low,higherEffort=medium \
  --choice harness=claude-code,model=opus
ao project routing-edit my-project update general --revision <rev> --selection ordered
ao project routing-edit my-project update fast --revision <rev> --clear-choices
ao project routing-edit my-project remove visual-ui --revision <rev> --dry-run
```

- `ao project routing` lists the categories as they apply and prints the file's revision (`none` before the file exists). Every edit must name that revision. If the file changed since you read it, the edit is refused; read it again and retry.
- `add` creates a project category with a description and at least one choice. `update` replaces a category's description, choices, or selection mode. Each `--choice` is one approved choice, listed in order. `--selection balanced` restores the default selection mode. `remove` deletes a project category. Category IDs stay fixed. To rename one, add the new ID and remove the old one.
- **Fast** and **General** cannot be removed or added. Update them to configure their choices; `--clear-choices` returns them to their defaults, and an empty `--description ""` restores the built-in guidance.
- The daemon validates the whole resulting policy before writing it. An invalid result, unreadable current file, or link at `.ao` or `.ao/routing.yaml` is refused and the file stays as it was. The write is atomic (the new file and the `.ao` directory are flushed to disk, and the project root too when `.ao` is new). If the file was replaced but the flush failed, the edit still reports it as applied, with the new revision and a warning. The write stays inside the registered project root; a worker's checkout cannot replace it. Comments and other categories are kept. The revision is checked again just before the file is replaced, but a hand edit saved in that brief moment can still be overwritten, so avoid editing the file by hand while an edit runs.
- The result lists each change and a unified diff. `--dry-run` shows them without writing. Nothing is committed or pushed; review and commit `.ao/routing.yaml` yourself.

The API is `GET` and `PATCH /api/v1/projects/{id}/routing` (`project.routing` and `project.routing-edit`). Editing needs a `manage` grant for the project, separate from the `operate` grant that launches workers, so an agent token that can start workers cannot change routing. A call that identifies as a worker or another project's session is refused (`ROUTING_EDIT_REQUIRES_USER`); only the project's own orchestrator session may edit at your direction. That check is a guard against agents changing routing on their own through the provided CLI and MCP tools, not a security boundary: the session identity is self-reported, and a local process can still write the file directly. An agent token with only `operate` is the hard limit. Edits do not change global settings, accounts, review gates, or permissions.

## Route native reviews

Add `reviewerRouting` to the existing project config to opt in. Read the config with `ao project get my-project --json`, add the field below to the config object, then pass the complete object to `ao project set-config my-project --config-json`. The first choice is the primary. Omit `effort` to use that model's default, and omit `reviewerRouting` to use the existing fixed reviewer.

```json
{
  "reviewerRouting": [
    {"harness": "codex", "model": "gpt-6.3-astra", "effort": "medium"},
    {"harness": "claude-code", "model": "opus", "effort": "high"}
  ]
}
```

Use distinct harness/model combinations from the saved local model catalogs. The pair uses the computer's Codex and Claude Code subscription logins, which are the logins native reviews use. Orchestrator keeps the primary when it is eligible and prefers the alternate only when its subscription has verified room. Exhausted included quota, metered credentials, and custom endpoints are ineligible. If neither choice can run, Orchestrator reports why and the review gate stays pending. The pair works independently of the worker routing mode and categories.

`ao review trigger` and `ao review ls` report the reviewer and the reason for its selection. A session reviewer preference or a per-pass override such as `--agent`, `--model`, or `--effort` takes precedence. Automatic review uses one slot per PR head. It can retry an eligible failure with the original reviewer, and `--rerun` explicitly requests another pass.

Each routed pass starts a fresh reviewer so the approved effort and the device credentials checked during selection apply to the launch. An existing reviewer may still carry the effort or credentials from an earlier pass. An API override with `agentConfig.model` set to an empty string uses the provider's default model for that pass, including for fixed reviewers.
