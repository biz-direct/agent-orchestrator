#!/usr/bin/env bash
# FORK ONLY: tests scripts/provision-worker-host.sh without a network, root or
# a real server: stub apt-get, dpkg-query, sudo, systemctl, ufw, loginctl, ip,
# gpg, id, getent and curl (served from local fixtures), a scratch home and a
# scratch system root per case. Never touches the real ~/.ao or /etc.
#   bash scripts/provision-worker-host.test.sh
# shellcheck disable=SC2016 # the stubs are single-quoted on purpose
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/provision-worker-host.sh"
root="$(mktemp -d)"
trap 'rm -rf -- "$root"' EXIT
fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }
pass() { printf 'ok: %s\n' "$1"; }
sha() { if command -v sha256sum >/dev/null; then sha256sum "$1" | awk '{print $1}'; else shasum -a 256 "$1" | awk '{print $1}'; fi; }

# Only these real tools are on PATH, so a gh, claude, codex or ufw installed on
# the machine running the test cannot leak in.
mkdir -p "$root/sys" "$root/bin" "$root/fixtures"
for tool in bash sh env true false basename awk sed grep tr cut head tail mktemp chmod rm mkdir cat python3 tar gzip git install cp touch ln sort wc dirname perl shasum sha256sum; do
	path="$(PATH=/usr/bin:/bin:/usr/sbin:/sbin type -P "$tool" || true)"
	[[ -z "$path" ]] || ln -s "$path" "$root/sys/$tool"
done
[[ -e "$root/sys/sha256sum" ]] || { printf '#!/bin/sh\nexec shasum -a 256 "$@"\n' > "$root/bin/sha256sum"; chmod +x "$root/bin/sha256sum"; }

stub() { printf '#!/bin/sh\n%s\n' "$2" > "$root/bin/$1"; chmod +x "$root/bin/$1"; }
log='printf "%s\n" "$(basename "$0") $*" >> "$FAKE_STATE/calls"'
stub id 'if [ -n "$FAKE_ROOT" ]; then case "$1" in -u) echo 0;; -un) echo root;; esac; else case "$1" in -u) echo 1000;; -un) echo alice;; esac; fi'
stub getent 'case "$2" in alice) echo "alice:x:1000:1000::$FAKE_STATE/home:/bin/bash";; root) echo "root:x:0:0::/root:/bin/bash";; daemon) echo "daemon:x:1:1::$FAKE_STATE/home:/bin/sh";; *) exit 2;; esac'
stub sudo "$log"'
while [ $# -gt 0 ]; do case "$1" in -n|-H) shift;; -u) shift 2;; --) shift; break;; *) break;; esac; done
exec "$@"'
stub systemctl "$log"
stub dpkg-query 'for last; do :; done; grep -qx "$last" "$FAKE_STATE/dpkg" 2>/dev/null && printf "install ok installed"'
stub apt-get "$log"'
[ "$1" = install ] || exit 0
for arg; do case "$arg" in -*|install) ;; *) echo "$arg" >> "$FAKE_STATE/dpkg";; esac; done
case " $* " in *" gh "*) echo 2.80.0 > "$FAKE_STATE/gh-version"; cp "$FAKE_STATE/../gh-stub" "$FAKE_STATE/sysbin/gh";; esac'
stub loginctl "$log"'
mkdir -p "$AO_PROVISION_SYSROOT/var/lib/systemd/linger"; touch "$AO_PROVISION_SYSROOT/var/lib/systemd/linger/$2"'
stub ufw "$log"'
[ "$1" = status ] && [ -f "$FAKE_STATE/ufw-unreadable" ] && exit 1
if [ "$1" = status ]; then
	if [ -f "$FAKE_STATE/ufw-active" ]; then printf "Status: active\n\nTo                         Action      From\n--                         ------      ----\n"; cat "$FAKE_STATE/ufw-rules" 2>/dev/null; else echo "Status: inactive"; fi
	exit 0
fi
[ "$1" = allow ] && printf "%s/tcp                   ALLOW       %s\n" "$9" "$5" >> "$FAKE_STATE/ufw-rules"'
stub ip 'case "$*" in "-4 route show default") echo "default via 192.168.64.1 dev eth0 proto dhcp src 192.168.64.5 metric 100";; "-4 route show dev eth0 proto kernel scope link") echo "${FAKE_SUBNET:-192.168.64.0/24} proto kernel scope link src 192.168.64.5";; esac'
stub gpg 'printf "pub:-:4096:1:23F3D4EA75716059:1:::-:::scESC::::::23::0:\nfpr:::::::::${FAKE_GPG_FPR:-2C6106201985B60E6C7AC87323F3D4EA75716059}:\nuid:-::::1::x::GitHub CLI::::::::::0:\nsub:-:4096:1:E5FAF19590714157:1:::::e::::::23:\nfpr:::::::::5700BAB26C8DE75F3EE323FEE5FAF19590714157:\n"'
stub curl "$log"'
out=""; url=""
while [ $# -gt 0 ]; do case "$1" in -o) out="$2"; shift 2;; --proto|--proto-redir|--retry|--connect-timeout) shift 2;; -*) shift;; *) url="$1"; shift;; esac; done
src="$FAKE_FIXTURES/$(printf %s "$url" | sed "s|^https://||; s|[/:]|_|g")"
[ -f "$src" ] || { echo "curl: (22) 404 $url" >&2; exit 22; }
cp "$src" "$out"'
printf '#!/bin/sh\ncase "$1" in\n--version) echo "gh version $(cat "$FAKE_STATE/gh-version") (test)";;\nauth) case "$2" in status) [ -f "$FAKE_STATE/gh-signed-in" ];; setup-git) echo "gh auth setup-git" >> "$FAKE_STATE/calls"; git config --global credential.https://github.com.helper "!/usr/bin/gh auth git-credential";; esac;;\nesac\n' > "$root/gh-stub"
chmod +x "$root/gh-stub"

# Fixtures behind the URLs the script downloads.
fixture() { printf '%s' "$1" | sed 's|^https://||; s|[/:]|_|g'; }
fx="$root/fixtures"
printf '#!/bin/sh\nmkdir -p "$HOME/.local/bin"\nprintf "#!/bin/sh\\necho \\"2.1.0 (Claude Code)\\"\\n" > "$HOME/.local/bin/claude"\nchmod +x "$HOME/.local/bin/claude"\n' > "$fx/$(fixture https://claude.ai/install.sh)"
printf 'fake keyring\n' > "$fx/$(fixture https://cli.github.com/packages/githubcli-archive-keyring.gpg)"
mkdir -p "$root/codex"
printf '#!/bin/sh\necho "codex-cli 0.180.0"\n' > "$root/codex/codex-x86_64-unknown-linux-musl"
chmod +x "$root/codex/codex-x86_64-unknown-linux-musl"
codex_url=https://github.com/openai/codex/releases/download/rust-v0.180.0/codex-x86_64-unknown-linux-musl.tar.gz
tar -czf "$fx/$(fixture "$codex_url")" -C "$root/codex" codex-x86_64-unknown-linux-musl
codex_json() { printf '{"tag_name": "rust-v0.180.0", "assets": [{"name": "codex-x86_64-unknown-linux-musl.tar.gz", "browser_download_url": "%s", "digest": "sha256:%s"}]}\n' "$codex_url" "$1" > "$fx/$(fixture https://api.github.com/repos/openai/codex/releases/latest)"; }
codex_json "$(sha "$fx/$(fixture "$codex_url")")"
cat > "$fx/$(fixture https://raw.githubusercontent.com/biz-direct/agent-orchestrator/v9.9.9/scripts/install-worker-host.sh)" <<'EOF'
#!/bin/sh
echo "install-worker-host.sh $*" >> "$FAKE_STATE/calls"
mkdir -p "$HOME/.ao/host/releases/r1/resources/daemon" "$HOME/.config/systemd/user"
printf '#!/bin/sh\necho "9.9.9 (test)"\n' > "$HOME/.ao/host/releases/r1/resources/daemon/ao"
chmod +x "$HOME/.ao/host/releases/r1/resources/daemon/ao"
ln -sfn "$HOME/.ao/host/releases/r1" "$HOME/.ao/host/current"
printf '#!/bin/sh\n' > "$HOME/.ao/host/run-daemon.sh"; chmod +x "$HOME/.ao/host/run-daemon.sh"
printf '[Service]\n' > "$HOME/.config/systemd/user/ao-self-hosted.service"
EOF

box() { # name [os-release VERSION_ID] -> a fresh server: Ubuntu, 8 GiB, ufw inactive
	local b="$root/$1"
	mkdir -p "$b/home" "$b/sysbin" "$b/sys/etc/ufw" "$b/sys/etc/apt/sources.list.d" "$b/sys/proc"
	printf 'NAME="Ubuntu"\nID=ubuntu\nVERSION_ID="%s"\n' "${2:-24.04}" > "$b/sys/etc/os-release"
	printf 'MemTotal:        8131200 kB\n' > "$b/sys/proc/meminfo"
	printf 'ENABLED=no\n' > "$b/sys/etc/ufw/ufw.conf"
	: > "$b/calls"
	printf '%s\n' "$b"
}
run() { # box, args... (TTY, UNAME, FAKE_ROOT, FAKE_GPG_FPR from the caller)
	local b="$1"; shift
	env -i PATH="$root/bin:$b/sysbin:$root/sys" HOME="$b/home" FAKE_STATE="$b" FAKE_FIXTURES="$fx" \
		FAKE_ROOT="${FAKE_ROOT:-}" FAKE_GPG_FPR="${FAKE_GPG_FPR:-}" FAKE_SUBNET="${FAKE_SUBNET:-}" \
		AO_PROVISION_SYSROOT="$b/sys" AO_PROVISION_TTY="${TTY:-$b/no-terminal}" \
		AO_WORKER_HOST_UNAME="${UNAME:-Linux x86_64}" \
		bash "$script" "$@" 2>&1
}
changed() { grep -Ev '^(dpkg-query|ip|gpg|id|getent) ' "$1/calls" | grep -Ev '^ufw status' || true; }

# 1. A fresh server: every step installs, nothing touches ufw, sign-ins are listed.
b="$(box fresh)"
out="$(run "$b" --version 9.9.9 --yes)" || { printf '%s\n' "$out"; fail "fresh run"; }
for want in "installed ca-certificates curl git gnupg python3 tar bubblewrap" "GitHub CLI apt key fingerprints match" "installed gh 2.80.0" \
	"no published checksum or signature" "installed Claude Code 2.1.0" "checksum OK" "installed Codex 0.180.0" \
	"installed: linger is on for alice" "ufw is not active; nothing changed" "installed AO 9.9.9" "gh auth login" "codex login --device-auth"; do
	[[ "$out" == *"$want"* ]] || { printf '%s\n' "$out"; fail "fresh run did not print: $want"; }
done
grep -q "^install-worker-host.sh --version 9.9.9$" "$b/calls" || fail "fresh run did not run install-worker-host.sh --version 9.9.9"
grep -q "signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg" "$b/sys/etc/apt/sources.list.d/github-cli.list" || fail "gh apt source not written"
[[ -x "$b/home/.local/bin/codex" ]] || fail "codex not installed into ~/.local/bin"
grep -q '^ufw ' "$b/calls" && fail "fresh run called ufw while ufw is inactive"
grep -q '^systemctl ' "$b/calls" && fail "fresh run called systemctl itself"
pass "a fresh server gets every step"

# 2. The same command again changes nothing.
: > "$b/calls"
out="$(run "$b" --version 9.9.9)" || { printf '%s\n' "$out"; fail "re-run"; }
[[ "$out" == *"Everything is already in place"* && -z "$(changed "$b")" ]] || { printf '%s\n%s\n' "$out" "$(changed "$b")"; fail "re-run changed something"; }
[[ "$(grep -c "already present" <<<"$out")" -ge 6 ]] || { printf '%s\n' "$out"; fail "re-run did not report each step as already present"; }
pass "a re-run reports already present and changes nothing"

# 3. Unsupported systems and bad arguments stop before anything changes.
b="$(box focal 20.04)"
out="$(run "$b" --version 9.9.9 --yes)" && fail "Ubuntu 20.04 accepted"
[[ "$out" == *"Ubuntu 22.04 and 24.04 only"* && -z "$(changed "$b")" ]] || fail "20.04: $out"
b="$(box arm)"
out="$(UNAME="Linux aarch64" run "$b" --version 9.9.9 --yes)" && fail "aarch64 accepted"
[[ "$out" == *"x86_64 only"* && -z "$(changed "$b")" ]] || fail "aarch64: $out"
printf 'ID=debian\nVERSION_ID="12"\n' > "$b/sys/etc/os-release"
out="$(run "$b" --version 9.9.9 --yes)" && fail "Debian accepted"
[[ "$out" == *"Ubuntu 22.04 and 24.04 only"* ]] || fail "debian: $out"
b="$(box args)"
out="$(run "$b" --yes)" && fail "a missing --version was accepted"
[[ "$out" == *"--version is required"* ]] || fail "missing version: $out"
out="$(run "$b" --version 'x; rm -rf /' --yes)" && fail "a bad version was accepted"
[[ "$out" == *"--version must look like"* && -z "$(changed "$b")" ]] || fail "bad version: $out"
pass "unsupported OS, architecture and bad arguments are refused"

# 4. Root: refused without a normal target user, before anything changes.
b="$(box root)"
out="$(FAKE_ROOT=1 run "$b" --version 9.9.9 --yes)" && fail "root without --user accepted"
[[ "$out" == *"do not run this as root"* && -z "$(changed "$b")" ]] || fail "root: $out"
for who in root daemon; do
	out="$(FAKE_ROOT=1 run "$b" --version 9.9.9 --yes --user "$who")" && fail "root with --user $who accepted"
	[[ "$out" == *"must name a normal user"* && -z "$(changed "$b")" ]] || fail "root --user $who: $out"
done
out="$(FAKE_ROOT=1 run "$b" --version 9.9.9 --yes --user alice)" || { printf '%s\n' "$out"; fail "root with --user alice"; }
[[ "$out" == *"user alice"* && "$out" == *"installed AO 9.9.9"* && -x "$b/home/.local/bin/codex" ]] || fail "root --user alice: $out"
grep -q '^sudo .*-u alice' "$b/calls" || fail "root --user alice did not run user steps as alice"
pass "root needs a normal --user and then runs user steps as that user"

# 5. A download cut off anywhere runs nothing.
b="$(box cut)"
size="$(wc -c < "$script")"
for keep in 200 $((size / 3)) $((size / 2)) $((size * 9 / 10)) $((size - 10)) $((size - 6)) $((size - 3)); do
	: > "$b/calls"
	head -c "$keep" "$script" | env -i PATH="$root/bin:$b/sysbin:$root/sys" HOME="$b/home" FAKE_STATE="$b" FAKE_FIXTURES="$fx" \
		AO_PROVISION_SYSROOT="$b/sys" AO_PROVISION_TTY="$b/no-terminal" AO_WORKER_HOST_UNAME="Linux x86_64" \
		bash -s -- --version 9.9.9 --yes >/dev/null 2>&1 || true
	[[ -z "$(changed "$b")" && ! -e "$b/home/.local/bin/codex" ]] || fail "a download cut at $keep of $size bytes changed: $(changed "$b")"
done
pass "a cut-off download changes nothing"

# 6. Asking: no terminal needs --yes; "n" on the terminal changes nothing; "y" goes ahead.
b="$(box ask)"
out="$(run "$b" --version 9.9.9)" && fail "ran without a terminal or --yes"
[[ "$out" == *"These changes will be made"* && "$out" == *"--yes"* && -z "$(changed "$b")" ]] || fail "no terminal: $out"
printf 'n\n' > "$b/answer"
out="$(TTY="$b/answer" run "$b" --version 9.9.9)" || fail "answer n: $out"
[[ "$out" == *"Nothing was changed"* && -z "$(changed "$b")" ]] || fail "answer n: $out"
printf 'y\n' > "$b/answer"
out="$(TTY="$b/answer" run "$b" --version 9.9.9)" || { printf '%s\n' "$out"; fail "answer y"; }
[[ "$out" == *"installed AO 9.9.9"* ]] || fail "answer y: $out"
pass "changes are listed and asked for; without a terminal --yes is needed"

# 7. Firewall: only when ufw is active, only from the local subnet or a named range.
fw_box() { local b; b="$(box "$1")"; printf 'ENABLED=yes\n' > "$b/sys/etc/ufw/ufw.conf"; touch "$b/ufw-active"; printf '%s\n' "$b"; }
b="$(fw_box fw-subnet)"
out="$(run "$b" --version 9.9.9 --yes)" || { printf '%s\n' "$out"; fail "ufw active"; }
[[ "$out" == *"sudo ufw allow proto tcp from 192.168.64.0/24 to any port 3011 comment 'AO worker host'"* ]] || fail "ufw rule not printed: $out"
grep -q '^ufw allow proto tcp from 192.168.64.0/24 to any port 3011 comment AO worker host$' "$b/calls" || fail "ufw rule not added: $(cat "$b/calls")"
grep -Eq '^ufw (enable|default|--force)' "$b/calls" && fail "ufw was enabled or its defaults changed"
: > "$b/calls"
out="$(run "$b" --version 9.9.9)" || fail "ufw re-run: $out"
grep -q 'ufw allow' "$b/calls" && fail "ufw re-run added the rule again"
b="$(fw_box fw-existing)"
printf '3011/tcp                   ALLOW       Anywhere\n' > "$b/ufw-rules"
out="$(run "$b" --version 9.9.9 --yes)" || fail "existing rule: $out"
[[ "$out" == *"already has a rule for port 3011; left as it is"* ]] || fail "existing rule not reported: $out"
grep -q 'ufw allow' "$b/calls" && fail "an existing rule for 3011 was changed"
b="$(fw_box fw-vpn)"
out="$(run "$b" --version 9.9.9 --yes --firewall-source 10.8.0.0/24)" || fail "vpn source: $out"
grep -q 'ufw allow proto tcp from 10.8.0.0/24 to any port 3011' "$b/calls" || fail "vpn source not used: $(cat "$b/calls")"
for everyone in 0.0.0.0/0 any ::/0 10.0.0.0/0 300.1.1.1; do
	b="$(fw_box "fw-bad-${everyone//[^0-9a-z]/_}")"
	out="$(run "$b" --version 9.9.9 --yes --firewall-source "$everyone")" && fail "--firewall-source $everyone accepted"
	[[ "$out" == *"never all addresses"* && -z "$(changed "$b")" ]] || fail "--firewall-source $everyone: $out"
done
for public in 203.0.113.0/24 172.15.0.0/16 172.32.0.0/16 11.0.0.0/8 10.0.0.0/7; do
	b="$(fw_box "fw-public-${public//[^0-9]/_}")"
	out="$(FAKE_SUBNET="$public" run "$b" --version 9.9.9 --yes)" && fail "public subnet $public accepted"
	[[ "$out" == *"network ($public) is public"* && -z "$(changed "$b")" ]] || fail "public subnet $public: $out"
done
b="$(fw_box fw-172-31)"
out="$(FAKE_SUBNET=172.31.0.0/16 run "$b" --version 9.9.9 --yes)" || fail "172.31.0.0/16: $out"
grep -q '^ufw allow proto tcp from 172.31.0.0/16 to any port 3011' "$b/calls" || fail "172.31.0.0/16 not allowed: $(cat "$b/calls")"
b="$(fw_box fw-public-named)"
out="$(FAKE_SUBNET=203.0.113.0/24 run "$b" --version 9.9.9 --yes --firewall-source 10.8.0.0/24)" || fail "named range on a public server: $out"
grep -q '^ufw allow proto tcp from 10.8.0.0/24 to any port 3011' "$b/calls" || fail "named range on a public server not used: $(cat "$b/calls")"
b="$(fw_box fw-unreadable)"; touch "$b/ufw-unreadable"
out="$(run "$b" --version 9.9.9 --yes)" && fail "an unreadable ufw status was accepted"
[[ "$out" == *"unless ufw already has a rule for port 3011"* && "$out" == *"could not read the firewall rules"* && "$out" == *'the step "firewall" failed'* ]] || fail "unreadable ufw: $out"
grep -q 'ufw allow' "$b/calls" && fail "a rule was added while ufw status could not be read"
pass "ufw: a rule from the subnet or a named range only when active; existing rules, everyone-ranges, public subnets and unreadable states are left alone"

# 8. Never downgrade: a newer gh and a newer worker host stay; an old gh is replaced.
b="$(box newer)"
cp "$root/gh-stub" "$b/sysbin/gh"; echo 2.90.1 > "$b/gh-version"
mkdir -p "$b/home/.ao/host/current/resources/daemon"
printf '#!/bin/sh\necho "10.0.0 (test)"\n' > "$b/home/.ao/host/current/resources/daemon/ao"
chmod +x "$b/home/.ao/host/current/resources/daemon/ao"
out="$(run "$b" --version 9.9.9 --yes)" || { printf '%s\n' "$out"; fail "newer tools"; }
[[ "$out" == *"already present (gh 2.90.1)"* && "$out" == *"newer than 9.9.9; not downgraded"* ]] || fail "newer tools: $out"
grep -Eq 'apt-get install .* gh$|install-worker-host' "$b/calls" && fail "a newer gh or host was replaced"
b="$(box old-gh)"
cp "$root/gh-stub" "$b/sysbin/gh"; echo 2.45.0 > "$b/gh-version"
out="$(run "$b" --version 9.9.9 --yes)" || fail "old gh: $out"
[[ "$out" == *"replacing gh 2.45.0"* && "$out" == *"installed gh 2.80.0"* ]] || fail "old gh: $out"
host_at() { # box version: an installed, set-up worker host reporting version
	mkdir -p "$1/home/.ao/host/releases/r0/resources/daemon" "$1/home/.config/systemd/user"
	printf '#!/bin/sh\necho "%s (test)"\n' "$2" > "$1/home/.ao/host/releases/r0/resources/daemon/ao"
	chmod +x "$1/home/.ao/host/releases/r0/resources/daemon/ao"
	ln -sfn "$1/home/.ao/host/releases/r0" "$1/home/.ao/host/current"
	printf '#!/bin/sh\n' > "$1/home/.ao/host/run-daemon.sh"; chmod +x "$1/home/.ao/host/run-daemon.sh"
	printf '[Service]\n' > "$1/home/.config/systemd/user/ao-self-hosted.service"
}
b="$(box rc-installed)"; host_at "$b" 9.9.9-rc.1
out="$(run "$b" --version 9.9.9 --yes)" || { printf '%s\n' "$out"; fail "rc to final"; }
grep -q '^install-worker-host.sh --version 9.9.9$' "$b/calls" || fail "9.9.9-rc.1 was not updated to 9.9.9: $out"
b="$(box final-installed)"; host_at "$b" 9.9.9
out="$(run "$b" --version 9.9.9-rc.1 --yes)" || fail "final to rc: $out"
[[ "$out" == *"AO 9.9.9, newer than 9.9.9-rc.1; not downgraded"* ]] || fail "final to rc: $out"
grep -q install-worker-host "$b/calls" && fail "9.9.9 was downgraded to 9.9.9-rc.1"
pass "newer gh and worker host are kept; gh older than 2.73.0 is replaced; a prerelease is older than its release"

# 9. A failed step stops, names the step, and a re-run continues.
b="$(box failing)"
codex_json "$(printf '%064d' 0)"
out="$(run "$b" --version 9.9.9 --yes)" && fail "a Codex checksum mismatch was accepted"
[[ "$out" == *"SHA-256 mismatch"* && "$out" == *'the step "Codex" failed'* && ! -e "$b/home/.local/bin/codex" ]] || fail "mismatch: $out"
grep -q '^install-worker-host' "$b/calls" && fail "steps after the failed one ran"
codex_json "$(sha "$fx/$(fixture "$codex_url")")"
: > "$b/calls"
out="$(run "$b" --version 9.9.9 --yes)" || { printf '%s\n' "$out"; fail "re-run after failure"; }
[[ "$out" == *"installed Codex 0.180.0"* ]] || fail "re-run after failure: $out"
grep -q '^sudo apt-get install' "$b/calls" && fail "the re-run repeated finished steps"
b="$(box bad-key)"
out="$(FAKE_GPG_FPR=0123456789ABCDEF0123456789ABCDEF01234567 run "$b" --version 9.9.9 --yes)" && fail "an unexpected gh key was trusted"
[[ "$out" == *"unexpected key"* && ! -e "$b/sys/etc/apt/keyrings/githubcli-archive-keyring.gpg" ]] || fail "bad key: $out"
pass "a failed step stops and names itself; checksums and key fingerprints are enforced; re-runs continue"

# 10. gh already signed in: git uses it; low memory warns.
b="$(box signed-in)"
cp "$root/gh-stub" "$b/sysbin/gh"; echo 2.80.0 > "$b/gh-version"; touch "$b/gh-signed-in"
printf 'MemTotal:        2014000 kB\n' > "$b/sys/proc/meminfo"
out="$(run "$b" --version 9.9.9 --yes)" || { printf '%s\n' "$out"; fail "signed in"; }
grep -q '^gh auth setup-git' "$b/calls" || fail "gh auth setup-git did not run"
[[ "$out" == *"gets 0 workers"* && "$out" != *"gh auth login"* ]] || fail "signed in / low memory: $out"
: > "$b/calls"
out="$(run "$b" --version 9.9.9)" || fail "signed-in re-run: $out"
grep -q 'setup-git' "$b/calls" && fail "setup-git ran again"
pass "git uses gh's sign-in only when gh is signed in; low memory warns"

printf 'provision-worker-host.test.sh: all checks passed\n'
