#!/usr/bin/env bash
# FORK ONLY: install or update an AO worker host (a "server") from a fork release.
#
#   curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/main/scripts/install-worker-host.sh | bash -s -- --version 1.2.3
#
# Downloads ao-host-linux-x64.tar.gz (on an Apple Silicon Mac
# ao-host-darwin-arm64.tar.gz) and its .sha256 from the named release of
# github.com/biz-direct/agent-orchestrator (the latest one without --version),
# refuses it unless the checksum matches, then installs it with
# scripts/setup-self-hosted.sh taken from the same release tag:
#   - a server without AO gets the release, a user service (a LaunchAgent on a
#     Mac) and remote access;
#   - a server installed by setup-self-hosted.sh is updated in place: the
#     service restarts on the new release (it rolls back if the daemon does not
#     come up) and running sessions are kept (the service uses KillMode=process;
#     on a Mac sessions run in their own process sessions, which launchd leaves).
# Nothing is built on the server. Arguments after `--` go to setup-self-hosted.sh.
#
# Options:
#   --version X.Y.Z   the fork release to install (default: the latest release)
#   --force           reinstall even when that version is already installed
#   -h, --help        show this help
#
# Environment (for mirrors and tests):
#   AO_WORKER_HOST_RELEASES_URL  default https://github.com/biz-direct/agent-orchestrator/releases
#   AO_WORKER_HOST_RAW_URL       default https://raw.githubusercontent.com/biz-direct/agent-orchestrator
#   AO_WORKER_HOST_SETUP         a local setup-self-hosted.sh to use instead of the release's
#   AO_HOST_SERVICE_LABEL        on a Mac, the LaunchAgent label (default dev.aoagents.self-hosted)
set -euo pipefail

# Everything runs from main, called on the last line, so a download cut off
# partway defines a function that never runs instead of running half a script.
main() {
releases_url="${AO_WORKER_HOST_RELEASES_URL:-https://github.com/biz-direct/agent-orchestrator/releases}"
raw_url="${AO_WORKER_HOST_RAW_URL:-https://raw.githubusercontent.com/biz-direct/agent-orchestrator}"
host_root="${AO_HOST_INSTALL_DIR:-${HOME:?HOME is not set}/.ao/host}"

say() { printf '==> %s\n' "$1" >&2; }
die() { printf 'error: %s\n' "$1" >&2; exit 1; }

version=""
force=false
setup_args=()
while (($#)); do
	case "$1" in
		--version) [[ $# -ge 2 && -n "$2" ]] || die "--version needs a value"; version="$2"; shift ;;
		--version=*) version="${1#--version=}"; [[ -n "$version" ]] || die "--version needs a value" ;;
		--force) force=true ;;
		--) shift; setup_args=("$@"); break ;;
		-h|--help)
			printf '%s\n' 'Usage: install-worker-host.sh [--version X.Y.Z] [--force] [-- setup-self-hosted.sh options]' \
				'Installs or updates the AO worker host from a biz-direct/agent-orchestrator release, verifying its SHA-256.'
			return 0 ;;
		*) die "unknown option: $1 (see --help)" ;;
	esac
	shift
done
version="${version#v}"
if [[ -n "$version" ]] && ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
	die "--version must look like 1.2.3 or 1.2.3-rc.1, not $version"
fi

# Test hook: the platform as `uname -s` and `uname -m` would print it.
read -r os arch <<<"${AO_WORKER_HOST_UNAME:-$(uname -s) $(uname -m)}"
case "$os:$arch" in
	Linux:x86_64|Linux:amd64)
		asset=ao-host-linux-x64.tar.gz
		service="$HOME/.config/systemd/user/ao-self-hosted.service"
		sha256() { sha256sum "$1"; }
		sum_tool=sha256sum ;;
	Darwin:arm64)
		asset=ao-host-darwin-arm64.tar.gz
		service="$HOME/Library/LaunchAgents/${AO_HOST_SERVICE_LABEL:-dev.aoagents.self-hosted}.plist"
		sha256() { shasum -a 256 "$1"; }
		sum_tool=shasum ;;
	*) die "worker host packages are published for Linux x64 and Apple Silicon macOS only (this is $os $arch)" ;;
esac
[[ "$(id -u)" != 0 ]] || die "run this as the user who will own the worker sessions, not as root"
for tool in curl "$sum_tool" tar python3 git; do
	command -v "$tool" >/dev/null || die "$tool is required but was not found"
done
# gh before 2.73.0 still asks GitHub for Projects (classic) fields, so
# `gh pr create` and `gh pr view` fail with GraphQL errors on every repository.
gh_min=2.73.0
if command -v gh >/dev/null; then
	gh_version="$(gh --version 2>/dev/null | awk 'NR == 1 {print $3}')"
	if [[ -n "$gh_version" && "$(printf '%s\n%s\n' "$gh_min" "$gh_version" | sort -V | head -n1)" != "$gh_min" ]]; then
		say "warning: gh $gh_version is older than $gh_min; workers' gh pr create/view will fail with GraphQL errors. Install gh from https://cli.github.com/ (the distro package is too old)"
	fi
elif [[ "$os" == Darwin ]]; then
	say "warning: gh was not found; workers need it for pull requests (brew install gh, then gh auth login and gh auth setup-git)"
fi

stage="$(mktemp -d)"
trap 'rm -rf -- "$stage"' EXIT
fetch() { # url output
	local tls=()
	[[ "$1" != https://* ]] || tls=(--proto "=https" --proto-redir "=https" --tlsv1.2)
	curl ${tls[@]+"${tls[@]}"} -fsSL --retry 3 --connect-timeout 20 --speed-limit 1024 --speed-time 60 -o "$2" "$1"
}

if [[ -n "$version" ]]; then
	tag="v$version"
else
	# The latest release's tag, from the redirect GitHub answers /releases/latest with.
	latest="$(curl -fsSIL -o /dev/null -w '%{url_effective}' --retry 3 --connect-timeout 20 "$releases_url/latest")" \
		|| die "could not look up the latest release at $releases_url"
	tag="${latest##*/}"
	[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "could not tell the latest release's version from $latest"
	version="${tag#v}"
fi

# A worker host set up by setup-self-hosted.sh: a release, its runner and its
# user service. `ao` alone (from install.sh or --install-only) is not one yet.
host_set_up=false
[[ -L "$host_root/current" && -x "$host_root/run-daemon.sh" && -f "$service" ]] && host_set_up=true
installed=""
if [[ -x "$host_root/current/resources/daemon/ao" ]]; then
	installed="$("$host_root/current/resources/daemon/ao" version 2>/dev/null | awk 'NR == 1 {print $1}')" || installed=""
fi
if "$host_set_up" && [[ "$installed" == "$version" ]] && ! "$force"; then
	say "AO $version is already installed; nothing to do (--force reinstalls it)"
	return 0
fi

base="$releases_url/download/$tag"
say "Downloading the worker host package from release $tag"
fetch "$base/$asset" "$stage/$asset" || die "could not download $asset from $base; does release $tag carry a worker host package?"
fetch "$base/$asset.sha256" "$stage/$asset.sha256" || die "release $tag has no $asset.sha256; refusing to install an unverified package"
expected="$(awk 'NR == 1 {print tolower($1)}' "$stage/$asset.sha256")"
[[ "$expected" =~ ^[0-9a-f]{64}$ ]] || die "$asset.sha256 in release $tag holds no SHA-256; refusing to install"
actual="$(sha256 "$stage/$asset" | awk '{print $1}')"
[[ "$actual" == "$expected" ]] || die "SHA-256 mismatch for $asset (expected $expected, got $actual); nothing was installed"
say "Checksum OK ($actual)"

if [[ -n "${AO_WORKER_HOST_SETUP:-}" ]]; then
	setup="$AO_WORKER_HOST_SETUP"
else
	setup="$stage/setup-self-hosted.sh"
	fetch "$raw_url/$tag/scripts/setup-self-hosted.sh" "$setup" || die "could not download setup-self-hosted.sh for $tag from $raw_url"
fi

args=(--bundle "$stage/$asset")
if "$host_set_up"; then
	say "Updating AO ${installed:-(unknown version)} to $version; the service restarts and sessions are kept"
	args+=(--upgrade)
else
	say "Installing AO $version as a worker host"
fi
bash "$setup" "${args[@]}" ${setup_args[@]+"${setup_args[@]}"}
}

main "$@"
