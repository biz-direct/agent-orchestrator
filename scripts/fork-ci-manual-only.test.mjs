// Fork rule: tests run locally (scripts/fork-proof.sh), not on GitHub runners.
// No workflow may start on a push or a pull request, except fork-release.yml,
// which releases when FORK_VERSION changes on main.
import assert from 'node:assert/strict';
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
