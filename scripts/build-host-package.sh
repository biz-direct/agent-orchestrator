#!/usr/bin/env bash
# Build the headless AO host package from this checkout on a Linux x64 machine.
# Install the result with: scripts/setup-self-hosted.sh --bundle <package>
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
[[ "$(uname -s):$(uname -m)" == Linux:x86_64 ]] || { printf '%s\n' 'This build supports Linux x64 only.' >&2; exit 1; }
# yacc is needed by the bundled tmux build (Ubuntu: apt-get install bison).
for tool in curl git python3 gcc make pkg-config xz sha256sum yacc; do
	command -v "$tool" >/dev/null || { printf 'Missing build tool: %s\n' "$tool" >&2; exit 1; }
done

# Pinned toolchains, kept outside the checkout so rebuilds reuse them.
tools="${AO_BUILD_TOOLS_DIR:-$HOME/.local/ao-build-tools}"
stage="$(mktemp -d)"
trap 'rm -rf -- "$stage"' EXIT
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

(
	cd "$root/frontend"
	npm ci
	npm run build:daemon
	npm run build:tmux
	npm run build:acp-runtime
	npm run build:host
)

# One versioned package plus its checksum, so an install can name what it runs.
version="$(tr -d '[:space:]' < "$root/FORK_VERSION")"
[[ "$version" =~ ^[0-9A-Za-z][0-9A-Za-z._-]*$ ]] || { printf '%s\n' 'FORK_VERSION is missing or invalid.' >&2; exit 1; }
label="${AO_PACKAGE_LABEL:-$version}"
[[ "$label" =~ ^[0-9A-Za-z][0-9A-Za-z._-]*$ ]] || { printf '%s\n' 'AO_PACKAGE_LABEL is invalid.' >&2; exit 1; }
package="$root/frontend/dist-host/ao-host-$label-linux-x64.tar.gz"
mv "$root/frontend/dist-host/ao-host-linux-x64.tar.gz" "$package"
(cd "$(dirname "$package")" && sha256sum "$(basename "$package")" > "$(basename "$package").sha256")
printf '%s\n' "$package"
