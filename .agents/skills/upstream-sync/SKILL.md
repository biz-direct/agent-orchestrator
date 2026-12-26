---
name: upstream-sync
description: Bring upstream OrchestratorInc/agent-orchestrator into this fork (biz-direct/agent-orchestrator). Push an upstream snapshot branch and write an incoming-changes report, take the human's picks, merge all of upstream on a draft PR, apply the fork's opt-outs, record them in FORK_DECISIONS.md, prove the result locally and hand it to the human to try and approve. Use whenever asked to sync, update from, or report on upstream.
---

# Upstream sync

This fork merges **all** of upstream, then opts out on the fork. It never cherry-picks.
The ledger of every opt-out is [`FORK_DECISIONS.md`](../../../FORK_DECISIONS.md).
Read it before each sync.

Sources: `docs/fork-ci.md` ("Upstream sync", "Tests run locally"), `FORK_DECISIONS.md` and `AGENTS.md`.
Where they differ from this skill, follow this skill: it holds the human's current rules.
[Where the docs are out of date](#where-the-docs-are-out-of-date) lists the differences.

## Rules

- **Merge everything, then opt out.** Never cherry-pick: it gives upstream commits new hashes, drops the
  merge relationship, and every later sync sees the same changes as new.
- **Opt out on the fork.** Prefer an `override` (keep the code, change behavior) or `flag-off` (keep the
  code, off by default) to a `revert`: a revert conflicts again on every later sync. A revert is a
  `revert(upstream): ...` commit.
- **Record every decision in `FORK_DECISIONS.md`**, in the same PR that applies it, following the rules
  at the top of that file (never delete a row; mark stale ones superseded).
- **Nothing merges before the human has approved a grouped feature summary**: what each change gives
  them, with risk flags for Electron upgrades, telemetry, billing, app name or bundle id, updater,
  signing, network calls and migrations.
- **The human approves the merge personally**, after trying the app on a copy of their data. A release
  needs a separate approval; a sync does not bump `FORK_VERSION`.
- **Tests run on this machine, not on GitHub.** Workflows are manual-only.

### Standing defaults

Apply these without asking unless the human says otherwise:

- Telemetry, analytics and error reporting stay off by default and opt-in. Nothing goes to upstream
  vendors or upstream's own services (for example a website or install-matching call) by default.
- The updater feed, the CLI installer and any self-update path point at this fork's releases, signed
  with the fork's own Apple credentials.
- The product name stays "Agent Orchestrator" and the bundle id stays the fork's.
- Archiving a session keeps its artifacts.
- CI stays trimmed: every workflow is `workflow_dispatch` only (except `fork-release.yml`), and
  upstream-only workflows are gated with
  `if: github.repository == 'OrchestratorInc/agent-orchestrator'`.
- Orchestrator Cloud stays off and hidden, its code kept (`FORK_DECISIONS.md`, `cloud` flag-off): the
  daemon's default control-plane address stays empty, `forkPolicy.cloud` stays `false`, and the app shows
  no sign-in and no Cloud screens and makes no request to upstream's control plane or its sign-in
  provider. Cloud promotion stays hidden too (`forkPolicy.cloudPromotion`).
- Direct pairing keeps working with no account: Settings → Mobile, one-time pairing codes and per-device
  tokens on the LAN Listener.

### Machine safety

- Run one heavy command at a time: a merge, a full proof, a build or an app launch.
- Check free disk before every heavy step (`df -g /System/Volumes/Data` on macOS, `df -BG /` on
  Linux). **Stop under 12 GiB** and report it. A full proof wants 15 GiB or more, a release build 20.
- Never touch the human's real `~/.ao` data. Use a copy through `AO_DATA_DIR`.
- Don't add, change or remove git remotes in a worktree (the remotes are shared). Fetch upstream by URL.

## Who does what

| Step | Who | Output |
|---|---|---|
| 1. Snapshot and report | a worker | `upstream/snapshot-<sha>` on origin; a Markdown report in the session artifacts |
| 2. Picks | the orchestrator, with the human | one decision per question, recorded in the report |
| 3. Merge and opt-outs | a worker | a draft PR with the merge, the opt-outs and `FORK_DECISIONS.md` rows |
| 4. Proof | that worker | `scripts/fork-proof.sh` passing on the merged branch |
| 5. Try and approve | the human | the human merges, or says to; a release is a separate approval |

## Step 1: snapshot and incoming-changes report

Nothing is merged in this step.

1. **Find the heads.**

   ```bash
   git fetch origin
   git fetch https://github.com/OrchestratorInc/agent-orchestrator.git main
   UP=$(git rev-parse FETCH_HEAD)            # record it; FETCH_HEAD moves on the next fetch
   MB=$(git merge-base origin/main "$UP")    # normally the upstream head of the last sync
   git rev-list --count "$MB..$UP"           # incoming commits
   git diff --shortstat "$MB" "$UP"
   ```

   Never pass `FETCH_HEAD` to `checkout` or `switch`. Use the SHA.

2. **Check workflow triggers before pushing.** A push to origin starts any workflow whose `push`
   trigger matches the branch, and Actions is enabled on the fork. List every `on:` block at `$UP`
   (`git show "$UP:.github/workflows/<file>"`). Push only if each `push` trigger is limited to `main` or
   tags. Otherwise stop and ask.

3. **Push the snapshot.** Use the first 12 characters of the SHA:

   ```bash
   git push origin "$UP:refs/heads/upstream/snapshot-${UP:0:12}"
   gh run list -R biz-direct/agent-orchestrator --branch "upstream/snapshot-${UP:0:12}"   # expect none
   ```

4. **Measure conflicts (optional) in a throwaway worktree** under the system temp directory, never in
   the session workspace, and remove it afterwards:

   ```bash
   git worktree add --detach "$TMP/trial" origin/main
   git -C "$TMP/trial" -c user.name=trial -c user.email=trial@local merge --no-commit --no-ff "$UP"
   git -C "$TMP/trial" diff --name-only --diff-filter=U          # conflicted files
   # count hunks per file with grep -c '^<<<<<<< '
   git -C "$TMP/trial" merge --abort
   git worktree remove --force "$TMP/trial" && git worktree prune
   ```

5. **Investigate the risky parts**, at least:
   - **Migrations:** list new files under `backend/internal/storage/sqlite/migrations` on both sides
     since `$MB`. goose runs with `WithAllowMissing`, so an upstream version older than the fork's
     newest still applies on an existing database. Look for the same table created, altered or
     **rebuilt** on both sides. A rebuild that copies rows into a table with a `CHECK (type IN (...))`
     list fails, or drops values, when the other side widened that list. Also check
     `migrate_burned_versions_test.go` and anything that deletes data.
   - **Cloud stays off:** look for new Cloud surfaces upstream adds or reopens: a new sign-in entry point
     (button, menu item, onboarding step, deep link, `aoBridge.cloud.signIn` caller), a new Cloud
     settings page or catalog entry, a new screen that reads the cloud session, a new default for the
     control-plane address or the WorkOS client, and any new call to the control plane or WorkOS from
     the daemon, the main process or the renderer (grep added `aoagents.dev`, `orchestrator.inc` and
     `workos`). For each, say whether an existing gate (`forkPolicy.cloud`, `isCloudSignInConfigured()`,
     `cloudEnabled`, the empty address) already hides it or it needs a new one.
   - **Rows in `FORK_DECISIONS.md`:** every upstream change that touches a file or area named in a
     row's `Re-check` cell is called out, even when it looks harmless.
   - **Standing-default surfaces:** telemetry events and new network hosts (grep added `https://` hosts),
     updater and installer URLs, app name and bundle id, signing and `forge.config.ts`, billing and Cloud
     promotion, permission or approval-mode changes, new loopback servers.
   - **Fork features:** worker hosts, Smart Routing, account limits, parking, Prompts and global rules,
     pipelines and crews, and anything planned on the roadmap. Name upstream features that duplicate
     or overlap them.
   - **Workflows:** new or changed files under `.github/workflows`.
   - **Electron and key dependencies:** `frontend/package.json`.

6. **Write the report** to the session artifact directory, never into the repository, and register it.
   Name it `upstream-<sha12>-incoming.md`. Sections, in order:
   1. A short summary: snapshot branch, heads, merge base, counts, the biggest themes and risks.
   2. Features grouped by area, in plain language: what the human gains, a recommendation
      (take / override / revert / flag-off) and the risk flags. Mark items already settled by
      `FORK_DECISIONS.md` or a standing default as `decided:`. Always include a **Cloud surfaces** group
      listing every new Cloud surface found above and how it stays off and hidden, or "none found".
   3. Expected conflict areas from the trial merge, especially with fork features, and upstream
      features that duplicate ours.
   4. New migrations and their ordering risk against the fork's.
   5. A rough size for the merge (worker-days, opt-out count, proof).
   6. The decisions that need the human, most important first, each with a recommendation.

## Step 2: the human's picks

The orchestrator takes the report to the human:

- First the grouped feature summary from the report. The human must approve it before anything merges.
- Then **one question at a time**, each with a recommendation, most important first. Never send a batch
  of questions.
- Record each answer in the report under "Decisions taken", with the date. These become rows in
  `FORK_DECISIONS.md` in step 3.

## Step 3: merge on a draft PR and apply the opt-outs

A worker on a branch inside its session namespace, from `origin/main`:

1. Check the disk, then `git merge --no-ff upstream/snapshot-<sha12>` (fetch it from origin first). Keep
   the merge commit: never squash, rebase or cherry-pick upstream commits.
2. Resolve conflicts keeping both sides' features. Regenerate rather than hand-merge generated files:
   `npm run api` (OpenAPI and `frontend/src/api/schema.ts`) and `npm run sqlc` (`gen/`). Locale files
   take the union of keys. Merged migrations are never edited (`AGENTS.md`); new fork migrations use
   `npm run migration:create` and are appended to `shippedMigrations`.
3. Strip any `push`, `pull_request` or `pull_request_target` trigger upstream brought back and gate new
   upstream-only workflows. `scripts/fork-ci-manual-only.test.mjs` fails until this is done.
4. Apply each opt-out as its own commit: `override` or `flag-off` first, `revert(upstream): ...` only
   when needed. Add a `FORK_DECISIONS.md` row for each, newest first, with the upstream PR numbers.
5. Open the PR as a **draft** with a description that follows `.agents/skills/pr-description/SKILL.md`.
   Link the report and list every decision. Keep it draft until the proof passes.
6. Ask the orchestrator or the human before starting a review. When the sync touches security-type
   changes (permissions, network listeners, telemetry, credentials), recommend Orchestrator's built-in
   reviewer.

## Step 4: proof on this machine

```bash
df -g /System/Volumes/Data     # 15 GiB or more for a full proof; stop under 12
scripts/fork-proof.sh          # guards, Go format/build/vet/tests/lint, frontend typecheck and unit tests
```

`scripts/fork-proof.sh backend`, `frontend` or `guards` runs one part while fixing. Run the full proof
once before the final push. Tests do not run on GitHub.

## Step 5: the human tries it and approves

- Launch the merged branch with `.agents/skills/ao-desktop-dev/SKILL.md` against a **copy** of the
  human's data (`AO_DATA_DIR` pointing at the copy), never the real `~/.ao`. This also exercises every
  new migration on a real fork database.
- Before handing it over, check in that copy that Cloud is still off and hidden: no Sign in in the
  sidebar, onboarding or Settings, no Cloud settings pages, `GET /api/v1/settings` reports
  `cloudEnabled: false` and no `cloudControlPlaneUrl`, and direct pairing (Settings → Mobile) still works.
- Hand it over with what to check: each opt-out, the fork features named in the report, and the
  migrations.
- The human approves the merge personally. Merge with a merge commit, never a squash. Do not bump
  `FORK_VERSION`; a release needs its own approval.
- After the merge, the next sync starts from this upstream head. Snapshot branches may be deleted once
  merged.

## Where the docs are out of date

Leave these for a separate docs change; don't rewrite unrelated docs during a sync.

- `docs/fork-ci.md`, "Upstream sync": describes `sync-upstream.yml` opening the draft PR and one
  Pullfrog pass writing the triage list into the PR body, with the human ticking rejects there. That
  is no longer the preferred route: Orchestrator's own reviewer replaced Pullfrog, the `Pullfrog` and
  `Sync upstream gate` workflows are disabled, and syncs follow the five steps above, with the triage in a report in the session artifacts
  and the picks taken one question at a time. The workflow still exists and still runs only on manual
  dispatch.
- `docs/fork-ci.md`, "Workflow audit": the `sync-upstream.yml` and `sync-upstream-gate.yml` rows still
  describe the Pullfrog triage path.
- `docs/fork-ci.md`, step 4 of "Upstream sync" ("You merge the PR once the local proof passes and the
  hands-on check is done"): also needs the hands-on check to use a copy of the data and the grouped
  feature summary to be approved first.
- `FORK_DECISIONS.md`: "A sync PR triage pre-fills any item…" refers to the Pullfrog triage list in the
  PR body; the report from step 1 does this now. The `ci / release` row lists Pullfrog among the
  fork-only workflows. The `db / migrations` row's "Next free fork number: 0255" predates timestamp
  migration names (`npm run migration:create`).
