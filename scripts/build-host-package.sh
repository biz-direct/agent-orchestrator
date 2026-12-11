#!/usr/bin/env bash
# Build the headless AO host package (the worker host package) from this
# checkout on a Linux x64 machine. The fork release workflow runs this same
# script, so a local run proves the release build.
#
#   scripts/build-host-package.sh                       # version from FORK_VERSION
#   AO_PACKAGE_VERSION=1.2.3 scripts/build-host-package.sh
#
# Writes frontend/dist-host/ao-host-linux-x64.tar.gz and its .sha256, the names
# scripts/install.sh and scripts/install-worker-host.sh download from a release.
# `ao version` in the package reports the version. Install a local build with:
#   scripts/setup-self-hosted.sh --bundle frontend/dist-host/ao-host-linux-x64.tar.gz
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
[[ "$(uname -s):$(uname -m)" == Linux:x86_64 ]] || { printf '%s\n' 'This build supports Linux x64 only.' >&2; exit 1; }
# yacc is needed by the bundled tmux build (Ubuntu: apt-get install bison).
for tool in curl git python3 gcc make pkg-config xz sha256sum yacc; do
	command -v "$tool" >/dev/null || { printf 'Missing build tool: %s\n' "$tool" >&2; exit 1; }
done

# The version the package reports: the release's, else FORK_VERSION.
version="${AO_PACKAGE_VERSION:-$(tr -d '[:space:]' < "$root/FORK_VERSION")}"
version="${version#v}"
version="${version%%+*}"
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$ ]] || {
	printf 'Package version is missing or not semver: %s\n' "${version:-<empty>}" >&2; exit 1;
}

# Pinned toolchains, kept outside the checkout so rebuilds reuse them.
tools="${AO_BUILD_TOOLS_DIR:-$HOME/.local/ao-build-tools}"
stage="$(mktemp -d)"
package_json="$root/frontend/package.json"
cp "$package_json" "$stage/package.json.orig"
# The version is stamped into package.json for the build only.
cleanup() {
	cp "$stage/package.json.orig" "$package_json"
	rm -rf -- "$stage"
}
trap cleanup EXIT
mkdir -p "$tools"
if [[ ! -x "$tools/go/bin/go" ]]; then
	curl -fsSL https://go.dev/dl/go1.27.1.linux-amd64.tar.gz -o "$stage/go.tar.gz"
	printf '%s  %s\n' 63d339f0da5ab53635a56f2490a7984dfe12dfcff22ad749f63edaf590168445 "$stage/go.tar.gz" | sha256sum -c -
	tar -xzf "$stage/go.tar.gz" -C "$tools"
fi
if [[ ! -x "$tools/node-v22.23.2-linux-x64/bin/node" ]]; then
	curl -fsSL https://nodejs.org/dist/v22.23.2/node-v22.23.2-linux-x64.tar.xz -o "$stage/node.tar.xz"
	curl -fsSL https://nodejs.org/dist/v22.23.2/SHASUMS256.txt -o "$stage/SHASUMS256.txt"
	expected="$(awk '$2 == "node-v22.23.2-linux-x64.tar.xz" { print $1 }' "$stage/SHASUMS256.txt")"
	[[ "$expected" =~ ^[0-9a-f]{64}$ ]] || { printf '%s\n' 'Node checksum missing.' >&2; exit 1; }
	printf '%s  %s\n' "$expected" "$stage/node.tar.xz" | sha256sum -c -
	tar -xJf "$stage/node.tar.xz" -C "$tools"
fi
export PATH="$tools/go/bin:$tools/node-v22.23.2-linux-x64/bin:$PATH"

AO_PACKAGE_VERSION="$version" node -e '
const fs = require("fs");
const p = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
p.version = process.env.AO_PACKAGE_VERSION;
fs.writeFileSync(process.argv[1], JSON.stringify(p, null, "\t") + "\n");
' "$package_json"

# No `npm ci`: these build scripts use only Node built-ins (as upstream's
# host-packages.yml builds them).
(
	cd "$root/frontend"
	npm run build:daemon
	npm run build:tmux
	npm run build:acp-runtime
	npm run build:host
)

package="$root/frontend/dist-host/ao-host-linux-x64.tar.gz"
[[ -s "$package" ]] || { printf 'Build produced no package at %s\n' "$package" >&2; exit 1; }

# The package must run here and name its version, or a server could not tell
# which release it runs.
check="$stage/check"
mkdir "$check"
tar -xzf "$package" -C "$check"
reported="$("$check/resources/daemon/ao" version | awk 'NR == 1 {print $1}')"
[[ "$reported" == "$version" ]] || { printf 'Package reports version %s, expected %s\n' "${reported:-<none>}" "$version" >&2; exit 1; }
"$check/resources/acp-runtime/node/bin/node" --version >/dev/null
"$check/resources/tmux/bin/tmux" -V >/dev/null

(cd "$(dirname "$package")" && sha256sum "$(basename "$package")" > "$(basename "$package").sha256")
printf '%s\n' "$package"
