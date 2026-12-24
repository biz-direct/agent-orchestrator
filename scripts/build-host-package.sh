#!/usr/bin/env bash
# Build the headless AO host package (the worker host package) from this
# checkout on a Linux x64 machine or an Apple Silicon Mac. The fork release
# workflow runs this same script, so a local run proves the release build.
#
#   scripts/build-host-package.sh                       # version from FORK_VERSION
#   AO_PACKAGE_VERSION=1.2.3 scripts/build-host-package.sh
#
# Writes frontend/dist-host/ao-host-linux-x64.tar.gz (on a Mac
# ao-host-darwin-arm64.tar.gz) and its .sha256, the names
# scripts/install-worker-host.sh downloads from a release.
# `ao version` in the package reports the version. Install a local build with:
#   scripts/setup-self-hosted.sh --bundle frontend/dist-host/ao-host-<os>-<arch>.tar.gz
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
case "$(uname -s):$(uname -m)" in
	Linux:x86_64)
		target=linux-x64
		go_sha256=63d339f0da5ab53635a56f2490a7984dfe12dfcff22ad749f63edaf590168445
		build_tools="curl git python3 gcc make pkg-config xz sha256sum yacc"
		sha256() { sha256sum "$@"; } ;;
	Darwin:arm64)
		target=darwin-arm64
		go_sha256=ee215d57e0ec269c60cc9ceca68e6bda321ba9ee5afe24f4b0988703c2d87d12
		build_tools="curl git python3 clang make yacc shasum"
		sha256() { shasum -a 256 "$@"; } ;;
	*) printf '%s\n' 'This build supports Linux x64 and Apple Silicon macOS only.' >&2; exit 1 ;;
esac
go_os="${target%-*}"
go_arch="${target#*-}"
[[ "$go_arch" == x64 ]] && go_arch=amd64
# yacc is needed by the bundled tmux build (Ubuntu: apt-get install bison;
# macOS ships it with the Xcode command line tools).
for tool in $build_tools; do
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
	curl -fsSL "https://go.dev/dl/go1.27.1.$go_os-$go_arch.tar.gz" -o "$stage/go.tar.gz"
	printf '%s  %s\n' "$go_sha256" "$stage/go.tar.gz" | sha256 -c -
	tar -xzf "$stage/go.tar.gz" -C "$tools"
fi
node_dir="node-v22.23.2-$target"
if [[ ! -x "$tools/$node_dir/bin/node" ]]; then
	curl -fsSL "https://nodejs.org/dist/v22.23.2/$node_dir.tar.xz" -o "$stage/node.tar.xz"
	curl -fsSL https://nodejs.org/dist/v22.23.2/SHASUMS256.txt -o "$stage/SHASUMS256.txt"
	expected="$(awk -v name="$node_dir.tar.xz" '$2 == name { print $1 }' "$stage/SHASUMS256.txt")"
	[[ "$expected" =~ ^[0-9a-f]{64}$ ]] || { printf '%s\n' 'Node checksum missing.' >&2; exit 1; }
	printf '%s  %s\n' "$expected" "$stage/node.tar.xz" | sha256 -c -
	tar -xJf "$stage/node.tar.xz" -C "$tools"
fi
export PATH="$tools/go/bin:$tools/$node_dir/bin:$PATH"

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

package="$root/frontend/dist-host/ao-host-$target.tar.gz"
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

(cd "$(dirname "$package")" && sha256 "$(basename "$package")" > "$(basename "$package").sha256")
printf '%s\n' "$package"
