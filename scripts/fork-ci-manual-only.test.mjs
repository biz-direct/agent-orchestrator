// Fork rule: tests run locally (scripts/fork-proof.sh), not on GitHub runners.
// No workflow may start on a push or a pull request, except fork-release.yml,
// which releases when FORK_VERSION changes on main.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const dir = join(dirname(fileURLToPath(import.meta.url)), '..', '.github', 'workflows');
const ALLOWED = new Set(['fork-release.yml']);
const FORBIDDEN = ['push', 'pull_request', 'pull_request_target'];

function triggers(text) {
  const lines = text.split('\n');
  const start = lines.findIndex(line => line.startsWith('on:'));
  assert.notEqual(start, -1, 'workflow has no on: block');
  const keys = [];
  for (const line of lines.slice(start + 1)) {
    if (/^\S/.test(line)) break;
    const match = /^ {2}([a-z_]+):/.exec(line);
    if (match) keys.push(match[1]);
  }
  return keys;
}

test('no workflow starts on a push or a pull request', () => {
  const files = readdirSync(dir).filter(name => /\.ya?ml$/.test(name));
  assert.ok(files.length > 0);
  for (const name of files) {
    if (ALLOWED.has(name)) continue;
    const found = triggers(readFileSync(join(dir, name), 'utf8')).filter(key => FORBIDDEN.includes(key));
    assert.deepEqual(found, [], `${name} must be manual-only on the fork`);
  }
});

// Self-hosted runners are our own machines and this repository is public, so
// a workflow that can reach one must never start from an event someone outside
// the repository controls (a fork's pull request, a comment, an issue...).
// Allow-list: a manual dispatch, a call from another such workflow, and
// fork-release.yml's push to main (FORK_VERSION) or of a v* tag, which only
// a maintainer can make. Every job must also check that the repository owner
// both started and (re-)ran it.
const OWNER = 'luis-cortina';
const SELF_HOSTED_TRIGGERS = new Set(['workflow_dispatch', 'workflow_call']);
const PUSH_ALLOWED = new Set(['fork-release.yml']);
const ACTOR_GUARD = [`github.actor == '${OWNER}'`, `github.triggering_actor == '${OWNER}'`];

function workflows() {
  return readdirSync(dir)
    .filter(name => /\.ya?ml$/.test(name))
    .map(name => ({ name, text: readFileSync(join(dir, name), 'utf8') }));
}

// Reusable workflows this one calls, by file name.
function calls(text) {
  return [...text.matchAll(/uses:\s*\.\/\.github\/workflows\/([\w.-]+)/g)].map(match => match[1]);
}

// A `self-hosted` runner label (quoted, or in a [list]), or a runs-on whose
// labels come from a variable or an input, which could name one. Script names
// such as setup-self-hosted.sh are not labels.
function runsSelfHosted(text) {
  return /(["'[,]\s*|runs-on:\s*)self-hosted\b/.test(text) || /runs-on:.*\b(vars|inputs)\./.test(text);
}

// Workflows that can run a job on a self-hosted runner, directly or through
// a workflow they call or that calls them.
function selfHostedCapable(all) {
  const byName = new Map(all.map(wf => [wf.name, wf]));
  const capable = new Set(all.filter(wf => runsSelfHosted(wf.text)).map(wf => wf.name));
  let grew = true;
  while (grew) {
    grew = false;
    for (const wf of all) {
      const linked = calls(wf.text).filter(name => byName.has(name));
      const touches = capable.has(wf.name) || linked.some(name => capable.has(name));
      for (const name of touches ? [wf.name, ...linked] : []) {
        if (!capable.has(name)) {
          capable.add(name);
          grew = true;
        }
      }
    }
  }
  return all.filter(wf => capable.has(wf.name));
}

// Each job under `jobs:` with its `if:` condition (empty when it has none).
function jobs(text) {
  const lines = text.split('\n');
  const start = lines.findIndex(line => line.startsWith('jobs:'));
  assert.notEqual(start, -1, 'workflow has no jobs: block');
  const found = [];
  for (const line of lines.slice(start + 1)) {
    if (/^\S/.test(line)) break;
    const job = /^ {2}([\w-]+):\s*$/.exec(line);
    if (job) {
      found.push({ id: job[1], condition: '' });
      continue;
    }
    const condition = /^ {4}if:\s*(.+)$/.exec(line);
    if (condition && found.length > 0) found.at(-1).condition = condition[1];
  }
  return found;
}

test('workflows that can run on self-hosted runners start only from trusted events', () => {
  const capable = selfHostedCapable(workflows());
  assert.ok(capable.some(wf => wf.name === 'fork-release.yml'), 'fork-release.yml should be self-hosted capable');
  for (const { name, text } of capable) {
    const allowed = new Set(SELF_HOSTED_TRIGGERS);
    if (PUSH_ALLOWED.has(name)) allowed.add('push');
    const bad = triggers(text).filter(key => !allowed.has(key));
    assert.deepEqual(bad, [], `${name} can run on self-hosted runners, so it may not trigger on ${bad.join(', ')}`);
  }
});

test('fork-release.yml pushes only from main or a v* tag', () => {
  const text = readFileSync(join(dir, 'fork-release.yml'), 'utf8');
  assert.match(text, /\n {2}push:\n {4}branches: \[main\]\n {4}paths: \[FORK_VERSION\]\n {4}tags: \["v\*"\]\n/);
});

test('every job that can run on self-hosted runners checks the repository owner started it', () => {
  for (const { name, text } of selfHostedCapable(workflows())) {
    const found = jobs(text);
    assert.ok(found.length > 0, `${name} has no jobs`);
    for (const { id, condition } of found) {
      for (const guard of ACTOR_GUARD) {
        assert.ok(condition.includes(guard), `${name} job ${id} must check ${guard}`);
      }
    }
  }
});

// #166: the Mac signing smoke test reaches ao-mac, so it may only be
// dispatched by hand, by the owner, from main.
test('mac-sign-smoke.yml is a manual, owner-only, main-only ao-mac job', () => {
  const text = readFileSync(join(dir, 'mac-sign-smoke.yml'), 'utf8');
  assert.deepEqual(triggers(text), ['workflow_dispatch']);
  assert.match(text, /runs-on: \["self-hosted", "macOS", "ARM64", "ao-mac"\]/);
  const found = jobs(text);
  assert.ok(found.length > 0, 'mac-sign-smoke.yml has no jobs');
  for (const { id, condition } of found) {
    for (const guard of [...ACTOR_GUARD, "github.ref == 'refs/heads/main'"]) {
      assert.ok(condition.includes(guard), `mac-sign-smoke.yml job ${id} must check ${guard}`);
    }
  }
  assert.doesNotMatch(text, /notarytool|stapler/, 'the smoke test must not notarize');
  assert.match(text, /mac-signing-keychain\.sh cleanup/);
});

// The per-job signing keychain must leave the user's own keychains alone: it
// never changes the default keychain, never names the login keychain, and both
// Mac signing workflows always clean it up.
test('the per-job signing keychain leaves the login keychain alone', () => {
  const script = join(dirname(fileURLToPath(import.meta.url)), 'mac-signing-keychain.sh');
  const text = readFileSync(script, 'utf8');
  assert.doesNotMatch(text, /default-keychain/);
  assert.doesNotMatch(text, /login\.keychain/);
  assert.doesNotMatch(text, /list-keychains\s+-s|-d\s+(system|common|dynamic)/, 'only the user search list may change');
  const syntax = spawnSync('bash', ['-n', script], { encoding: 'utf8' });
  assert.equal(syntax.status, 0, syntax.stderr);
  for (const name of ['build-artifacts.yml', 'mac-sign-smoke.yml']) {
    const steps = readFileSync(join(dir, name), 'utf8').split(/\n(?= +- (?:name|uses):)/);
    const uses = command => steps.filter(step => new RegExp(`mac-signing-keychain\\.sh"? ${command}\\b`).test(step));
    assert.ok(uses('create').length > 0, `${name} must sign from the job keychain`);
    const cleanups = uses('cleanup');
    assert.ok(cleanups.length > 0, `${name} must remove the job keychain`);
    for (const step of cleanups) assert.match(step, /\n\s+if: always\(\)/, `${name} must remove the job keychain even when the job fails`);
  }
});
