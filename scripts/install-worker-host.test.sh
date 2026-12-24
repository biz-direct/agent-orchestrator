#!/usr/bin/env bash
# FORK ONLY: tests scripts/install-worker-host.sh without a network or a real
# package: a file:// release mirror, a fake package and a stub
# setup-self-hosted.sh that records how it was called. Never touches the real ~/.ao.
#   bash scripts/install-worker-host.test.sh
set -euo pipefail

installer="$(cd "$(dirname "$0")" && pwd)/install-worker-host.sh"
root="$(mktemp -d)"
trap 'rm -rf -- "$root"' EXIT
fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }
pass() { printf 'ok: %s\n' "$1"; }
sha() { if command -v sha256sum >/dev/null; then sha256sum "$1" | awk '{print $1}'; else shasum -a 256 "$1" | awk '{print $1}'; fi; }

# A tool directory with sha256sum, so the test also runs where only shasum exists.
mkdir -p "$root/bin"
if ! command -v sha256sum >/dev/null; then
	printf '#!/bin/sh\nexec shasum -a 256 "$@"\n' > "$root/bin/sha256sum"
	chmod +x "$root/bin/sha256sum"
fi

# Release v9.9.9 with a package and its checksum; v9.9.8 with a wrong checksum;
# v9.9.7 with no checksum at all.
mirror="$root/releases"
pkg_dir="$root/pkg"
mkdir -p "$pkg_dir/resources/daemon" "$mirror/download/v9.9.9" "$mirror/download/v9.9.8" "$mirror/download/v9.9.7"
printf 'fake daemon\n' > "$pkg_dir/resources/daemon/ao"
tar -czf "$mirror/download/v9.9.9/ao-host-linux-x64.tar.gz" -C "$pkg_dir" resources
printf '%s  ao-host-linux-x64.tar.gz\n' "$(sha "$mirror/download/v9.9.9/ao-host-linux-x64.tar.gz")" > "$mirror/download/v9.9.9/ao-host-linux-x64.tar.gz.sha256"
cp "$mirror/download/v9.9.9/ao-host-linux-x64.tar.gz" "$mirror/download/v9.9.8/"
printf '%064d  ao-host-linux-x64.tar.gz\n' 0 > "$mirror/download/v9.9.8/ao-host-linux-x64.tar.gz.sha256"
cp "$mirror/download/v9.9.9/ao-host-linux-x64.tar.gz" "$mirror/download/v9.9.7/"

# The stub records its arguments and the SHA-256 of the bundle it was given.
calls="$root/calls"
cat > "$root/setup-stub.sh" <<EOF
#!/usr/bin/env bash
bundle=""
while ((\$#)); do [[ "\$1" == --bundle ]] && bundle="\$2"; printf '%s ' "\$1" >> "$calls"; shift; done
printf '| %s\n' "\$(if command -v sha256sum >/dev/null; then sha256sum "\$bundle"; else shasum -a 256 "\$bundle"; fi | awk '{print \$1}')" >> "$calls"
EOF

run() { # home, args...
	local home="$1"; shift
	env -i PATH="$root/bin:/usr/bin:/bin:/usr/sbin:/sbin" HOME="$home" \
		AO_WORKER_HOST_RELEASES_URL="file://$mirror" \
		AO_WORKER_HOST_SETUP="$root/setup-stub.sh" \
		AO_WORKER_HOST_UNAME="Linux x86_64" \
		bash "$installer" "$@" 2>&1
}

# 1. A fresh server: verified package, installed without --upgrade.
fresh="$root/fresh"; mkdir -p "$fresh"; : > "$calls"
out="$(run "$fresh" --version 9.9.9)" || { printf '%s\n' "$out"; fail "fresh install"; }
[[ "$out" == *"Checksum OK"* ]] || fail "fresh install did not verify the checksum: $out"
want="$(sha "$mirror/download/v9.9.9/ao-host-linux-x64.tar.gz")"
line="$(cat "$calls")"
[[ "$line" == "--bundle "*" | $want" && "$line" != *--upgrade* ]] || fail "fresh install called setup as: $line"
pass "fresh install verifies and installs the named release"

# 2. A server installed by setup-self-hosted.sh: updated in place with --upgrade,
#    and arguments after -- are passed on.
old="$root/old"
mkdir -p "$old/.ao/host/releases/20260101000000-1/resources/daemon" "$old/.config/systemd/user"
printf '#!/bin/sh\necho "9.9.0 (test)"\n' > "$old/.ao/host/releases/20260101000000-1/resources/daemon/ao"
chmod +x "$old/.ao/host/releases/20260101000000-1/resources/daemon/ao"
ln -s "$old/.ao/host/releases/20260101000000-1" "$old/.ao/host/current"
printf '#!/bin/sh\n' > "$old/.ao/host/run-daemon.sh"; chmod +x "$old/.ao/host/run-daemon.sh"
printf '[Service]\n' > "$old/.config/systemd/user/ao-self-hosted.service"
: > "$calls"
out="$(run "$old" --version v9.9.9 -- --lan)" || { printf '%s\n' "$out"; fail "update"; }
line="$(cat "$calls")"
[[ "$line" == "--bundle "*" --upgrade --lan | $want" ]] || fail "update called setup as: $line"
[[ "$out" == *"Updating AO 9.9.0 to 9.9.9"* ]] || fail "update message: $out"
pass "an installed server is updated in place (--upgrade) and extra arguments pass through"

# 3. The same version again does nothing unless --force.
printf '#!/bin/sh\necho "9.9.9 (test)"\n' > "$old/.ao/host/releases/20260101000000-1/resources/daemon/ao"
: > "$calls"
out="$(run "$old" --version 9.9.9)" || fail "same version: $out"
[[ ! -s "$calls" && "$out" == *"already installed"* ]] || fail "same version reinstalled: $out"
out="$(run "$old" --version 9.9.9 --force)" || fail "--force: $out"
[[ -s "$calls" ]] || fail "--force did not reinstall"
pass "an up-to-date server is left alone unless --force"

# 3b. The same version installed without the worker host service (install.sh,
#     or setup-self-hosted.sh --install-only) still gets the initial setup.
bare="$root/bare"
mkdir -p "$bare/.ao/host/releases/20260101000000-1/resources/daemon"
printf '#!/bin/sh\necho "9.9.9 (test)"\n' > "$bare/.ao/host/releases/20260101000000-1/resources/daemon/ao"
chmod +x "$bare/.ao/host/releases/20260101000000-1/resources/daemon/ao"
ln -s "$bare/.ao/host/releases/20260101000000-1" "$bare/.ao/host/current"
: > "$calls"
out="$(run "$bare" --version 9.9.9)" || { printf '%s\n' "$out"; fail "same version without a service"; }
line="$(cat "$calls")"
[[ "$line" == "--bundle "*" | $want" && "$line" != *--upgrade* ]] || fail "same version without a service called setup as: ${line:-nothing}"
pass "the same version without the service still runs the initial setup"

# 4. A checksum mismatch is refused and nothing is installed.
: > "$calls"
if out="$(run "$fresh" --version 9.9.8)"; then fail "a checksum mismatch was accepted"; fi
[[ "$out" == *"SHA-256 mismatch"* && ! -s "$calls" ]] || fail "mismatch: $out"
pass "a checksum mismatch is refused"

# 5. A release without a checksum, or without the package, is refused.
if out="$(run "$fresh" --version 9.9.7)"; then fail "a package without a checksum was accepted"; fi
[[ "$out" == *"refusing to install an unverified package"* && ! -s "$calls" ]] || fail "missing checksum: $out"
if out="$(run "$fresh" --version 9.9.6)"; then fail "a missing release was accepted"; fi
[[ "$out" == *"could not download ao-host-linux-x64.tar.gz"* && ! -s "$calls" ]] || fail "missing release: $out"
pass "a release without a package or checksum is refused"

# 6. An Apple Silicon Mac gets the macOS package, and a host set up under its
#    LaunchAgent (a label of its own here) is updated in place.
tar -czf "$mirror/download/v9.9.9/ao-host-darwin-arm64.tar.gz" -C "$pkg_dir" resources
printf '%s  ao-host-darwin-arm64.tar.gz\n' "$(sha "$mirror/download/v9.9.9/ao-host-darwin-arm64.tar.gz")" > "$mirror/download/v9.9.9/ao-host-darwin-arm64.tar.gz.sha256"
mac_want="$(sha "$mirror/download/v9.9.9/ao-host-darwin-arm64.tar.gz")"
mac() { # home, args...
	local home="$1"; shift
	env -i PATH="$root/bin:/usr/bin:/bin:/usr/sbin:/sbin" HOME="$home" \
		AO_WORKER_HOST_RELEASES_URL="file://$mirror" AO_WORKER_HOST_SETUP="$root/setup-stub.sh" \
		AO_WORKER_HOST_UNAME="Darwin arm64" AO_HOST_SERVICE_LABEL=dev.example.ao-test \
		bash "$installer" "$@" 2>&1
}
macfresh="$root/macfresh"; mkdir -p "$macfresh"; : > "$calls"
out="$(mac "$macfresh" --version 9.9.9)" || { printf '%s\n' "$out"; fail "macOS install"; }
line="$(cat "$calls")"
[[ "$line" == "--bundle "*"/ao-host-darwin-arm64.tar.gz | $mac_want" && "$line" != *--upgrade* ]] || fail "macOS install called setup as: $line"
macold="$root/macold"
mkdir -p "$macold/.ao/host/releases/20260101000000-1/resources/daemon" "$macold/Library/LaunchAgents"
printf '#!/bin/sh\necho "9.9.0 (test)"\n' > "$macold/.ao/host/releases/20260101000000-1/resources/daemon/ao"
chmod +x "$macold/.ao/host/releases/20260101000000-1/resources/daemon/ao"
ln -s "$macold/.ao/host/releases/20260101000000-1" "$macold/.ao/host/current"
printf '#!/bin/sh\n' > "$macold/.ao/host/run-daemon.sh"; chmod +x "$macold/.ao/host/run-daemon.sh"
: > "$macold/Library/LaunchAgents/dev.example.ao-test.plist"
: > "$calls"
out="$(mac "$macold" --version 9.9.9)" || { printf '%s\n' "$out"; fail "macOS update"; }
[[ "$(cat "$calls")" == "--bundle "*" --upgrade | $mac_want" ]] || fail "macOS update called setup as: $(cat "$calls")"
pass "an Apple Silicon Mac installs the macOS package and updates its LaunchAgent host in place"

# 7. Only Linux x64 and Apple Silicon, and only valid versions.
if out="$(env -i PATH="$root/bin:/usr/bin:/bin" HOME="$fresh" AO_WORKER_HOST_UNAME="Darwin x86_64" bash "$installer" --version 9.9.9 2>&1)"; then fail "Intel macOS accepted"; fi
[[ "$out" == *"Linux x64 and Apple Silicon macOS only"* ]] || fail "platform message: $out"
if out="$(run "$fresh" --version 'latest; rm -rf /')"; then fail "a bad version was accepted"; fi
[[ "$out" == *"--version must look like"* ]] || fail "version message: $out"
pass "other platforms and malformed versions are refused"

printf 'install-worker-host.test.sh: all checks passed\n'
