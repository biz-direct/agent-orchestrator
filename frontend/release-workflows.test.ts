import { readdir, readFile, stat } from "node:fs/promises";
import path from "node:path";
import { describe, expect, it } from "vitest";

const repositoryRoot = path.resolve(import.meta.dirname, "..");
const releaseMutationPatterns = [
  /gh release (?:create|delete|edit|publish|upload)\b/,
  /gh api(?=[^\n]*(?:releases|git\/refs\/tags))(?=[^\n]*(?:(?:--method|-X)\s+(?:DELETE|PATCH|POST|PUT)))[^\n]*/,
  /curl(?=[^\n]*(?:releases|git\/refs\/tags))(?=[^\n]*(?:(?:--request|-X)\s*(?:DELETE|PATCH|POST|PUT)))[^\n]*/,
  /github\.rest\.repos\.(?:createRelease|deleteRelease|updateRelease|uploadReleaseAsset)\b/,
  /uses:\s*(?:actions\/create-release|ncipollo\/release-action|softprops\/action-gh-release)@/,
  /git tag\b(?![^\n]*(?:--list\b|-l\b|--contains\b|--no-contains\b|--points-at\b|--merged\b|--no-merged\b|--sort\b|--column\b|--ignore-case\b|--verify\b|-v\b|-n\d*\b))[^\n]*\S/,
  /git push\b[^\n]*(?:--tags\b|--follow-tags\b|refs\/tags\/|\btag\s+\S+|\bv?\d+\.\d+\.\d+(?:[-+][^\s]+)?\b)/,
  /electron-forge publish/,
  /npm run publish/,
];

type WorkflowSource = { name: string; contents: string };

// Steps allowed to set continue-on-error. Build, sign and publish steps must
// never hide a failure; only best-effort cleanup that runs after the job's
// real work may. Each entry names one step by its exact `name:`.
const continueOnErrorAllowlist = new Set([
  // Keychain removal is best-effort cleanup and must not fail a completed build.
  "Remove the job signing keychain",
  // Empties a self-hosted runner's workspace after the build; a leftover file
  // must not fail (and so skip) the release.
  "Clean self-hosted workspace",
]);

// Returns the `name:` of the step holding each continue-on-error key, or
// "<unnamed step at line N>" when the step has no name.
function continueOnErrorSteps(contents: string): string[] {
  const lines = contents.split(/\r?\n/);
  const indentOf = (line: string) => line.length - line.trimStart().length;
  const steps: string[] = [];
  lines.forEach((line, index) => {
    if (!/^\s*continue-on-error\s*:/.test(line)) return;
    const keyIndent = indentOf(line);
    let start = index;
    while (start >= 0 && !(/^\s*-\s/.test(lines[start]) && indentOf(lines[start]) < keyIndent)) {
      start -= 1;
    }
    if (start < 0) {
      steps.push(`<no step at line ${index + 1}>`);
      return;
    }
    // The step's own keys sit where its first key starts, right after "- ".
    const itemIndent = indentOf(lines[start]);
    const stepKeyIndent = /^\s*-\s+/.exec(lines[start])![0].length;
    let name: string | undefined;
    for (let cursor = start; cursor < lines.length; cursor += 1) {
      const current = cursor === start ? lines[cursor].replace(/-/, " ") : lines[cursor];
      if (cursor > start && current.trim() !== "" && indentOf(current) <= itemIndent) break;
      const match = /^\s*name:\s*(.+?)\s*$/.exec(current);
      if (match && indentOf(current) === stepKeyIndent) {
        name = match[1].replace(/^(["'])(.*)\1$/, "$2");
        break;
      }
    }
    steps.push(name ?? `<unnamed step at line ${start + 1}>`);
  });
  return steps;
}

function findReleaseMutationViolations(workflows: WorkflowSource[]) {
  return workflows.flatMap(({ name, contents }) => {
    const logicalCommands = contents.replace(/\\\r?\n[ \t]*/g, " ");
    const violations = releaseMutationPatterns
      .filter((pattern) => pattern.test(logicalCommands))
      .map((pattern) => `${name}: ${pattern.source}`);

    if (
      /contents:\s*write/.test(contents) &&
      /(?:\brelease\b|git\/refs\/tags)/i.test(contents)
    ) {
      violations.push(`${name}: write-enabled release workflow`);
    }

    return violations;
  });
}

describe("desktop release workflows", () => {
  const workflowsDirectory = path.join(repositoryRoot, ".github", "workflows");
  const artifactBuilder = path.join(workflowsDirectory, "build-artifacts.yml");
  // Fork-only: the one workflow allowed to publish a GitHub Release.
  const forkReleaseWorkflow = "fork-release.yml";

  async function readWorkflows() {
    const names = (await readdir(workflowsDirectory)).filter((name) =>
      /\.ya?ml$/.test(name),
    );
    return Promise.all(
      names.map(async (name) => ({
        name,
        contents: await readFile(path.join(workflowsDirectory, name), "utf8"),
      })),
    );
  }

  it("removes obsolete public release mutation workflows", async () => {
    for (const name of [
      "frontend-release.yml",
      "feature-release-cleanup.yml",
    ]) {
      await expect(
        stat(path.join(workflowsDirectory, name)),
      ).rejects.toMatchObject({ code: "ENOENT" });
    }
  });

  it("prevents a public desktop tag publisher from returning", async () => {
    const workflows = await readWorkflows();

    expect(workflows.map(({ contents }) => contents).join("\n")).not.toContain(
      "desktop-v*",
    );
  });

  it("prevents public workflows from mutating releases or release tags", async () => {
    const workflows = (await readWorkflows()).filter(
      ({ name }) => name !== forkReleaseWorkflow,
    );

    expect(findReleaseMutationViolations(workflows)).toEqual([]);
  });

  it("recognizes multiline mutations without rejecting allowed workflows", () => {
    const forbidden = [
      {
        name: "multiline-gh-api.yml",
        contents: String.raw`gh api \
          --method DELETE \
          repos/o/r/releases/123`,
      },
      {
        name: "multiline-curl.yml",
        contents: String.raw`curl \
          -X POST \
          https://api.github.com/repos/o/r/releases`,
      },
      {
        name: "write-enabled-release.yml",
        contents: "name: Release publisher\npermissions:\n  contents: write\n",
      },
      {
        name: "direct-tag-publisher.yml",
        contents:
          "permissions: { contents: write }\nrun: git tag v1.2.3 && git push origin v1.2.3\n",
      },
      {
        name: "tag-ref-publisher.yml",
        contents:
          "permissions: { contents: write }\nrun: git push origin HEAD:refs/tags/v1.2.3\n",
      },
      {
        name: "annotated-tag-publisher.yml",
        contents:
          'permissions: { contents: write }\nrun: git tag -m "release" v1.2.3 && git push origin --follow-tags\n',
      },
      {
        name: "combined-annotated-tag-publisher.yml",
        contents:
          'permissions: { contents: write }\nrun: git tag -am "release" v1.2.3 && git push origin --follow-tags\n',
      },
      {
        name: "flow-write-release.yml",
        contents: "name: Release publisher\npermissions: { contents: write }\n",
      },
    ];
    const allowed = [
      {
        name: "release-monitor.yml",
        contents: String.raw`permissions:
  contents: read
run: |
  gh api \
    repos/o/r/releases/latest
  curl \
    -X GET \
    https://api.github.com/repos/o/r/releases/latest
  gh release view v1.2.3`,
      },
      {
        name: "unrelated-write.yml",
        contents:
          "name: Label issue\npermissions:\n  contents: write\nrun: gh api -X POST repos/o/r/issues/1/labels\n",
      },
      {
        name: "unrelated-git-push.yml",
        contents:
          "permissions: { contents: write }\nrun: |\n  git tag --list\n  git push origin HEAD:automation-results\n",
      },
    ];

    for (const workflow of forbidden) {
      expect(findReleaseMutationViolations([workflow])).not.toEqual([]);
    }
    expect(findReleaseMutationViolations(allowed)).toEqual([]);
  });

  it("keeps the conductor artifact builder dispatchable and read-only", async () => {
    const contents = await readFile(artifactBuilder, "utf8");

    expect(contents).toContain("workflow_dispatch:");
    expect(contents).toMatch(/permissions:\s*\n\s*contents:\s*read/);
    expect(contents).not.toContain("contents: write");
    expect(contents).not.toMatch(
      /(?:gh release|electron-forge publish|npm run publish)/,
    );
  });

  it("signs the mac build only when the full Apple secret set is present", async () => {
    const contents = await readFile(artifactBuilder, "utf8");
    const names = [
      "CSC_LINK",
      "CSC_KEY_PASSWORD",
      "APPLE_SIGNING_IDENTITY",
      "APPLE_API_KEY_BASE64",
      "APPLE_API_KEY_ID",
      "APPLE_API_ISSUER",
    ];
    for (const name of names) {
      // Optional workflow_call secret, forwarded by the release workflow.
      expect(contents).toMatch(new RegExp(`${name}:\\s*\\n\\s*required: false`));
      expect(contents).toContain(`secrets.${name}`);
    }
    // Reuses the existing composite action, only when signing is enabled.
    expect(contents).toContain("uses: ./.github/actions/macos-signing-setup");
    expect(contents).toContain("if: steps.signing.outputs.enabled == 'true'");
    // Absent secrets warn; partial secrets fail.
    expect(contents).toContain("::warning::macOS signing secrets are not configured");
    expect(contents).toContain("::error::macOS signing is partially configured");
    // Verification gates.
    expect(contents).toContain("codesign --verify --deep --strict");
    expect(contents).toContain("spctl --assess --type execute");
    expect(contents).toContain("xcrun stapler validate");
    // Only allowlisted cleanup steps may swallow a failure.
    const steps = continueOnErrorSteps(contents);
    expect(steps.filter((step) => !continueOnErrorAllowlist.has(step))).toEqual([]);
    expect(contents.match(/continue-on-error/g)?.length ?? 0).toBe(steps.length);
  });

  it("finds the step that sets continue-on-error", () => {
    const workflow = [
      "jobs:",
      "  build:",
      "    steps:",
      "      - name: Build",
      "        continue-on-error: true",
      "        run: make",
      "      - uses: actions/checkout@v4",
      "        continue-on-error: true",
      "      - name: 'Clean self-hosted workspace'",
      "        if: always()",
      "        continue-on-error: true",
      "        with:",
      "          name: not-the-step",
    ].join("\n");

    expect(continueOnErrorSteps(workflow)).toEqual([
      "Build",
      "<unnamed step at line 7>",
      "Clean self-hosted workspace",
    ]);
  });

  it("requires the WorkOS client ID for unsigned artifacts", async () => {
    const contents = await readFile(artifactBuilder, "utf8");

    expect(contents).toContain(
      "VITE_WORKOS_CLIENT_ID: ${{ vars.VITE_WORKOS_CLIENT_ID }}",
    );
    expect(contents).toContain(
      "Repository variable VITE_WORKOS_CLIENT_ID is required",
    );
  });

  it("builds only Apple Silicon macOS and Linux x64", async () => {
    const contents = await readFile(artifactBuilder, "utf8");

    expect(contents).toContain("platform: darwin-arm64");
    expect(contents).toContain("platform: linux-x64");
    expect(contents).not.toMatch(/win32|windows-latest|darwin-x64|macos-15-intel/);
    expect(contents).not.toMatch(/\.deb|\.rpm/);
    expect(contents).toContain("workflow_call:");
  });

  it("splits the runner choice per OS with a linux_runners input", async () => {
    const builder = await readFile(artifactBuilder, "utf8");
    const release = await readFile(path.join(workflowsDirectory, forkReleaseWorkflow), "utf8");

    // The input exists on both entry points, defaulting to the old behavior.
    for (const contents of [builder, release]) {
      expect(contents).toMatch(/linux_runners:\n\s+description:[^\n]*\n\s+type: choice\n\s+options: \[same-as-runners, self-hosted, github-hosted\]\n\s+default: same-as-runners/);
    }
    expect(builder).toMatch(/workflow_call:[\s\S]*linux_runners:[\s\S]*default: ""/);
    expect(release).toContain("linux_runners: ${{");
    // The Mac follows only `runners`; Linux (build and host-package) also honors linux_runners.
    expect(builder).toContain(
      `os: \${{ (inputs.runners || vars.AO_RUNNERS) == 'github-hosted' && '"macos-latest"'`,
    );
    const linuxCondition =
      "inputs.linux_runners == 'github-hosted' || (inputs.linux_runners != 'self-hosted' && (inputs.runners || vars.AO_RUNNERS) == 'github-hosted')";
    expect(builder).toContain(linuxCondition);
    expect(release).toContain(`github.ref_type == 'tag' || ${linuxCondition}`);
  });

  it("does not pipe into head under pipefail (SIGPIPE, exit 141)", async () => {
    const builder = await readFile(artifactBuilder, "utf8");
    const release = await readFile(path.join(workflowsDirectory, forkReleaseWorkflow), "utf8");

    for (const contents of [builder, release]) {
      expect(contents).not.toMatch(/ldd --version \| head/);
      expect(contents).toContain("ldd --version | sed -n 1p");
    }
  });

  it("trusts the workspace in the container Linux jobs and keeps VCS stamping", async () => {
    const builder = await readFile(artifactBuilder, "utf8");
    const release = await readFile(path.join(workflowsDirectory, forkReleaseWorkflow), "utf8");

    for (const contents of [builder, release]) {
      const checkout = contents.indexOf("uses: actions/checkout@v4");
      const trust = contents.indexOf('git config --global --add safe.directory "$GITHUB_WORKSPACE"');
      const build = contents.indexOf("Build worker host package") >= 0
        ? contents.indexOf("Build worker host package")
        : contents.indexOf("Build (signed + notarized");
      expect(checkout).toBeGreaterThan(-1);
      expect(trust).toBeGreaterThan(checkout);
      expect(trust).toBeLessThan(build);
      expect(contents).not.toMatch(/-buildvcs=false/);
    }
    // One build matrix must not cancel another (a Linux failure may not kill the Mac).
    expect(builder).toMatch(/strategy:\n\s+fail-fast: false/);
  });

  it("limits the fork release publisher to unsigned v* tag builds", async () => {
    const contents = await readFile(
      path.join(workflowsDirectory, forkReleaseWorkflow),
      "utf8",
    );

    expect(contents).toContain('tags: ["v*"]');
    expect(contents).toContain("workflow_dispatch:");
    expect(contents).toMatch(/version:[\s\S]*required: true/);
    expect(contents).toContain("--prerelease");
    // Updater feeds must be generated and required before publishing.
    expect(contents).toContain("frontend/scripts/feed.mjs");
    expect(contents).toContain("latest-mac.yml");
    expect(contents).toContain("latest-linux.yml");
    // Fails when the release or tag already exists.
    expect(contents).toContain("already exists");
    expect(contents).toContain("uses: ./.github/workflows/build-artifacts.yml");
    // Only main, and only when FORK_VERSION changes, may release from a branch.
    expect(contents).toContain("branches: [main]");
    expect(contents).toContain("paths: [FORK_VERSION]");
    expect(contents).not.toMatch(/schedule:|pull_request/);
    // Apple secrets are forwarded to the reusable build and nowhere else.
    expect(contents).toContain("APPLE_API_KEY_BASE64: ${{ secrets.APPLE_API_KEY_BASE64 }}");
    expect(contents).not.toMatch(/secrets\.(?!GITHUB_TOKEN|CSC_|APPLE_)/);
    expect(contents).not.toMatch(/git (?:tag|push)\b/);
    // Only the publish job may write.
    expect(contents.match(/contents:\s*write/g)).toHaveLength(1);
  });

  it("gates upstream-only workflows off the fork", async () => {
    for (const name of [
      "release-latest-guard.yml",
      "pr-review-leaderboard.yml",
      "deploy-docs.yml",
      "mac-update-e2e.yml",
      "e2e-gate-tests.yml",
      "mobile.yml",
      "optional-private-submodule.yml",
      "pricing-catalog-validate.yml",
      "version-floor-guard.yml",
    ]) {
      const contents = await readFile(path.join(workflowsDirectory, name), "utf8");
      expect(contents, name).toMatch(/if:.*github\.repository == '(?:OrchestratorInc|Untrivial-ai)\/agent-orchestrator'/);
    }
  });

  it("opens upstream sync PRs as drafts and never merges them", async () => {
    const sync = await readFile(path.join(workflowsDirectory, "sync-upstream.yml"), "utf8");
    const gate = await readFile(path.join(workflowsDirectory, "sync-upstream-gate.yml"), "utf8");
    const prompt = await readFile(path.join(repositoryRoot, ".github/scripts/sync-upstream-prompt.sh"), "utf8");
    const executable = (text: string) =>
      text
        .split("\n")
        .filter((line) => !/^\s*#/.test(line))
        .join("\n");

    // Always draft, clean or conflicted.
    expect(sync).toMatch(/gh pr create[^\n]*--draft/);
    expect(sync).not.toMatch(/draft=\(\)/);
    // No merge, ready or auto-merge path, in the workflows or the gate scripts.
    for (const [name, text] of [
      ["sync-upstream.yml", sync],
      ["sync-upstream-gate.yml", gate],
    ]) {
      expect(executable(text), name).not.toMatch(/gh pr (?:merge|ready)\b/);
      expect(executable(text), name).not.toMatch(/--auto\b|enablePullRequestAutoMerge/);
    }
    expect(executable(sync)).not.toMatch(/sync-upstream-gate\.sh/);
    // The agent is told to keep the PR a draft and to write the triage list.
    expect(prompt).toMatch(/stay a DRAFT/);
    expect(prompt).not.toMatch(/gh pr ready/);
    expect(prompt).toMatch(/FORK_DECISIONS\.md/);
    expect(prompt).toMatch(/- \[ \] /);
    expect(prompt).toMatch(/sync-triage:done/);
    expect(prompt).toMatch(/bundle id/);
    expect(prompt).toMatch(/telemetry/);
    // One agent dispatch per sync, finished passes are not repeated.
    expect(sync.match(/gh workflow run pullfrog\.yml/g)).toHaveLength(1);
    expect(sync).toMatch(/sync-triage:done/);
    // The marker check must not pipe into an early-exiting grep (SIGPIPE under pipefail).
    expect(sync).not.toMatch(/\|\s*grep -q/);
    // The upstream endpoint is the pinned sha, not the branch tip's second parent.
    expect(prompt).not.toMatch(/\^2\b/);
  });

  it("keeps the upstream sync manual-only", async () => {
    const sync = await readFile(path.join(workflowsDirectory, "sync-upstream.yml"), "utf8");
    expect(sync).toMatch(/workflow_dispatch:/);
    expect(sync).not.toMatch(/^\s*schedule:/m);
    expect(sync).not.toMatch(/cron:/);
  });
});
