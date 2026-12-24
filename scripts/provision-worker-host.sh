#!/usr/bin/env bash
# FORK ONLY: prepare a fresh Ubuntu server to run AO workers for this computer,
# then install the AO worker host. Run it as the user who will own the worker
# sessions, from the release tag that matches the version this computer runs:
#
#   curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/v1.2.3/scripts/provision-worker-host.sh | bash -s -- --version 1.2.3
#
# Ubuntu 22.04 or 24.04 on x86_64 only. It lists every change first and asks on
# the terminal (without one it needs --yes), then, skipping what is already there:
#   1. apt prerequisites (ca-certificates curl git gnupg python3 tar bubblewrap);
#   2. gh 2.73.0 or newer from GitHub's signed apt repository (key fingerprints pinned);
#   3. Claude Code with Anthropic's installer (https://claude.ai/install.sh);
#   4. Codex from its GitHub release binary, checked against its SHA-256 (no Node);
#   5. loginctl enable-linger, so the worker host keeps running after logout;
#   6. only when ufw is already active: allow 3011/tcp from the local subnet when
#      it is private (10/8, 172.16/12, 192.168/16), else stop and ask for a range;
#   7. gh auth setup-git, only when gh is already signed in;
#   8. this release's install-worker-host.sh, unless that version is installed.
# It never downgrades gh, Claude Code, Codex or the worker host, never enables
# ufw and never signs in for you: the sign-in commands are printed at the end.
# A failed step stops the script and names the step; run it again to continue.
#
# Options:
#   --version X.Y.Z          the fork release to install (required)
#   --yes                    make the changes without asking
#   --user NAME              when run as root: the normal user who owns the sessions
#   --firewall-source CIDR   allow 3011/tcp from this range instead of the local subnet (a VPN, say)
#   -h, --help               show this help
set -euo pipefail

# Everything runs from main, called on the last line, so a download cut off
# partway defines a function that never runs instead of running half a script.
main() {
exec </dev/null

sysroot="${AO_PROVISION_SYSROOT:-}"
tty="${AO_PROVISION_TTY:-/dev/tty}"
raw_url="${AO_WORKER_HOST_RAW_URL:-https://raw.githubusercontent.com/biz-direct/agent-orchestrator}"
port=3011
gh_min=2.73.0
gh_keyring_url=https://cli.github.com/packages/githubcli-archive-keyring.gpg
gh_key_fprs="2C6106201985B60E6C7AC87323F3D4EA75716059 7F38BBB59D064DBCB3D84D725612B36462313325"
gh_list='deb [arch=amd64 signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main'
claude_installer_url=https://claude.ai/install.sh
codex_release_api=https://api.github.com/repos/openai/codex/releases/latest
codex_asset=codex-x86_64-unknown-linux-musl.tar.gz
codex_download_prefix=https://github.com/openai/codex/releases/download/
apt_packages="ca-certificates curl git gnupg python3 tar bubblewrap"
min_ram_kib=$((4 * 1024 * 1024))
current_step=""
stage=""

say() { printf '==> %s\n' "$*"; }
note() { printf '    %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

version=""
assume_yes=false
target_user=""
fw_source=""
while (($#)); do
	case "$1" in
		--version) [[ $# -ge 2 && -n "$2" ]] || die "--version needs a value"; version="$2"; shift ;;
		--version=*) version="${1#--version=}" ;;
		--yes|-y) assume_yes=true ;;
		--user) [[ $# -ge 2 && -n "$2" ]] || die "--user needs a value"; target_user="$2"; shift ;;
		--user=*) target_user="${1#--user=}" ;;
		--firewall-source) [[ $# -ge 2 && -n "$2" ]] || die "--firewall-source needs a value"; fw_source="$2"; shift ;;
		--firewall-source=*) fw_source="${1#--firewall-source=}" ;;
		-h|--help)
			printf '%s\n' 'Usage: provision-worker-host.sh --version X.Y.Z [--yes] [--user NAME] [--firewall-source CIDR]' \
				'Prepares an Ubuntu 22.04/24.04 x86_64 server (gh, Claude Code, Codex, linger, firewall) and installs the AO worker host of that biz-direct/agent-orchestrator release.'
			return 0 ;;
		*) die "unknown option: $1 (see --help)" ;;
	esac
	shift
done
version="${version#v}"
[[ -n "$version" ]] || die "--version is required: name the release this computer runs, for example --version 0.3.19"
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "--version must look like 1.2.3 or 1.2.3-rc.1, not $version"
if [[ -n "$fw_source" ]] && ! valid_source "$fw_source"; then
	die "--firewall-source must be one IPv4 or IPv6 address or range such as 10.8.0.0/24, and never all addresses"
fi

read -r os arch <<<"${AO_WORKER_HOST_UNAME:-$(uname -s) $(uname -m)}"
os_release="$sysroot/etc/os-release"
os_id="$(sed -n 's/^ID=//p' "$os_release" 2>/dev/null | tr -d '"' || true)"
os_ver="$(sed -n 's/^VERSION_ID=//p' "$os_release" 2>/dev/null | tr -d '"' || true)"
if [[ "$os" != Linux || "$os_id" != ubuntu || ( "$os_ver" != 22.04 && "$os_ver" != 24.04 ) ]]; then
	die "this script supports Ubuntu 22.04 and 24.04 only (this is ${os_id:-$os} ${os_ver}); on an Apple Silicon Mac or another Linux x64 server use install-worker-host.sh and install the tools yourself (docs/self-hosted-remote.md)"
fi
[[ "$arch" == x86_64 || "$arch" == amd64 ]] || die "this script supports x86_64 only (this server is $arch)"

if [[ "$(id -u)" == 0 ]]; then
	[[ -n "$target_user" ]] || die "do not run this as root: run it as the user who will own the worker sessions (it uses sudo where needed), or name that user with --user NAME"
	[[ "$target_user" =~ ^[a-z_][a-z0-9_-]*$ ]] || die "--user must be a user name, not $target_user"
	entry="$(getent passwd "$target_user" || true)"
	[[ -n "$entry" ]] || die "user $target_user does not exist"
	target_uid="$(cut -d: -f3 <<<"$entry")"
	target_home="$(cut -d: -f6 <<<"$entry")"
	((target_uid >= 1000)) || die "--user must name a normal user, not root or a system account ($target_user)"
	is_root=true
else
	me="$(id -un)"
	[[ -z "$target_user" || "$target_user" == "$me" ]] || die "--user names $target_user, but this runs as $me; run it as $target_user instead"
	target_user="$me"
	target_uid="$(id -u)"
	target_home="${HOME:?HOME is not set}"
	is_root=false
fi
[[ "$target_home" == /* && -d "$target_home" ]] || die "the home folder of $target_user was not found"
user_bin="$target_home/.local/bin"
host_root="$target_home/.ao/host"

stage="$(mktemp -d)"
chmod 0755 "$stage"
trap 'rc=$?; [[ -z "$stage" ]] || rm -rf -- "$stage"; if ((rc != 0)) && [[ -n "$current_step" ]]; then printf "error: the step \"%s\" failed; nothing after it ran. Fix the cause and run the same command again: finished steps are skipped.\n" "$current_step" >&2; fi' EXIT

missing_pkgs=""
for pkg in $apt_packages; do
	[[ "$(dpkg-query -W -f='${Status}' "$pkg" 2>/dev/null || true)" == "install ok installed" ]] || missing_pkgs="$missing_pkgs $pkg"
done
missing_pkgs="${missing_pkgs# }"
gh_have="$(tool_version gh 3)"
claude_have="$(tool_version claude 1)"
codex_have="$(tool_version codex 2)"
linger_file="$sysroot/var/lib/systemd/linger/$target_user"
ufw_active=false
grep -Eq '^ENABLED=yes' "$sysroot/etc/ufw/ufw.conf" 2>/dev/null && ufw_active=true
if "$ufw_active" && [[ -z "$fw_source" ]]; then
	fw_source="$(local_subnet)"
	if [[ -z "$fw_source" ]] || ! valid_source "$fw_source"; then
		die "ufw is active but this server's local subnet was not found; name the range to allow with --firewall-source CIDR"
	fi
	if ! private_ipv4_range "$fw_source"; then
		die "ufw is active and this server's network ($fw_source) is public, so allowing it would open port $port to other people on it; name the range to allow (your LAN or VPN) with --firewall-source CIDR"
	fi
fi
fw_rule="ufw allow proto tcp from $fw_source to any port $port comment 'AO worker host'"
fw_change="unknown"
if "$ufw_active"; then
	if "$is_root" || sudo -n true 2>/dev/null; then
		fw_change="$(firewall_change)"
	elif { : <"$tty"; } 2>/dev/null; then
		say "Reading the firewall rules needs sudo (read only; nothing is changed yet)"
		fw_change="$(firewall_change)"
	fi
fi
gh_signed_in=false
git_helper_set=false
if [[ -n "$gh_have" ]] && as_user gh auth status --hostname github.com >/dev/null 2>&1; then
	gh_signed_in=true
	as_user git config --global --get-all credential.https://github.com.helper 2>/dev/null | grep -q 'gh auth git-credential' && git_helper_set=true
fi
host_have="$(host_version)"
host_set_up=false
[[ -L "$host_root/current" && -x "$host_root/run-daemon.sh" && -f "$target_home/.config/systemd/user/ao-self-hosted.service" ]] && host_set_up=true

need_gh=true
[[ -n "$gh_have" ]] && version_ge "$gh_have" "$gh_min" && need_gh=false
need_host=true
if [[ -n "$host_have" ]]; then
	if [[ "$host_have" == "$version" ]] && "$host_set_up"; then need_host=false; fi
	version_newer "$host_have" "$version" && need_host=false
fi

mem_kib="$(awk '/^MemTotal:/ {print $2; exit}' "$sysroot/proc/meminfo" 2>/dev/null || true)"
if [[ "$mem_kib" =~ ^[0-9]+$ ]] && ((mem_kib < min_ram_kib)); then
	warn "this server has $((mem_kib / 1024)) MiB of memory, under 4 GiB. With the automatic worker limit's default floor of 4 GB free memory it gets 0 workers; lower that floor in Settings > Servers or give it a fixed worker limit."
fi

changes=()
needs_sudo=false
[[ -z "$missing_pkgs" ]] || { changes+=("apt: install $missing_pkgs (sudo)"); needs_sudo=true; }
if "$need_gh"; then
	changes+=("gh: install $gh_min or newer from GitHub's signed apt repository cli.github.com (key fingerprints pinned; sudo)${gh_have:+, replacing gh $gh_have}")
	needs_sudo=true
fi
[[ -n "$claude_have" ]] || changes+=("Claude Code: run Anthropic's installer $claude_installer_url as $target_user (into ~/.local/bin). That installer script has no published checksum or signature; it is trusted on its https download.")
[[ -n "$codex_have" ]] || changes+=("Codex: install the latest release binary from github.com/openai/codex into ~/.local/bin/codex, checked against the SHA-256 GitHub records for it")
[[ -e "$linger_file" ]] || { changes+=("keep $target_user's services running after logout: loginctl enable-linger $target_user (sudo)"); needs_sudo=true; }
fw_planned=false
if "$ufw_active" && [[ "$fw_change" == unknown ]]; then
	fw_planned=true
	changes+=("firewall (ufw is active): sudo $fw_rule, unless ufw already has a rule for port $port")
	needs_sudo=true
elif [[ "$fw_change" == add ]]; then
	fw_planned=true
	changes+=("firewall (ufw is active): sudo $fw_rule")
	needs_sudo=true
fi
if "$gh_signed_in" && ! "$git_helper_set"; then changes+=("git: let git use gh's GitHub sign-in (gh auth setup-git)"); fi
"$need_host" && changes+=("AO worker host $version: run install-worker-host.sh from release v$version, which checks the package's SHA-256${host_have:+ (now $host_have)}")

say "Server: Ubuntu $os_ver $arch, user $target_user"
if ((${#changes[@]} == 0)); then
	say "Everything is already in place; nothing to change."
else
	say "These changes will be made:"
	for change in "${changes[@]}"; do note "- $change"; done
	if "$assume_yes"; then
		:
	elif { : <"$tty"; } 2>/dev/null; then
		printf 'Make these changes? [y/N] '
		answer=""
		read -r answer <"$tty" || true
		[[ "$answer" =~ ^([yY]|[yY][eE][sS])$ ]] || { say "Nothing was changed."; return 0; }
	else
		die "there is no terminal to ask on; read the list above and run the same command with --yes to make these changes"
	fi
	if "$needs_sudo" && ! "$is_root" && ! sudo -n true 2>/dev/null && ! { : <"$tty"; } 2>/dev/null; then
		die "sudo needs a password and there is no terminal to type it on; run this in an interactive SSH session"
	fi
fi

current_step="apt prerequisites"
say "[1/8] apt prerequisites"
if [[ -z "$missing_pkgs" ]]; then
	note "already present"
else
	as_root apt-get update -q
	# shellcheck disable=SC2086
	as_root env DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends $missing_pkgs
	note "installed $missing_pkgs"
fi

current_step="gh"
say "[2/8] gh (GitHub CLI)"
gh_have="$(tool_version gh 3)"
if [[ -n "$gh_have" ]] && version_ge "$gh_have" "$gh_min"; then
	note "already present (gh $gh_have)"
else
	install_gh
	gh_have="$(tool_version gh 3)"
	if [[ -z "$gh_have" ]] || ! version_ge "$gh_have" "$gh_min"; then
		die "gh ${gh_have:-was not found} after the install; an older gh earlier on PATH may shadow it (check: command -v gh)"
	fi
	note "installed gh $gh_have"
fi

current_step="Claude Code"
say "[3/8] Claude Code"
claude_have="$(tool_version claude 1)"
if [[ -n "$claude_have" ]]; then
	note "already present (Claude Code $claude_have)"
else
	note "Anthropic's installer script has no published checksum or signature; it is trusted on its https download"
	fetch "$claude_installer_url" "$stage/claude-install.sh"
	as_user bash "$stage/claude-install.sh"
	claude_have="$(tool_version claude 1)"
	[[ -n "$claude_have" ]] || die "Claude Code's installer finished but claude does not run from $user_bin"
	note "installed Claude Code $claude_have"
fi

current_step="Codex"
say "[4/8] Codex"
codex_have="$(tool_version codex 2)"
if [[ -n "$codex_have" ]]; then
	note "already present (Codex $codex_have)"
else
	install_codex
	codex_have="$(tool_version codex 2)"
	[[ -n "$codex_have" ]] || die "codex was installed into $user_bin but does not run"
	note "installed Codex $codex_have"
fi

current_step="linger"
say "[5/8] keep services running after logout (linger)"
if [[ -e "$linger_file" ]]; then
	note "already present"
else
	as_root loginctl enable-linger "$target_user"
	note "installed: linger is on for $target_user"
fi

current_step="firewall"
say "[6/8] firewall"
fw_summary="ufw is not active; nothing changed (this script never enables it)"
if "$ufw_active"; then
	fw_change="$(firewall_change)"
	if [[ "$fw_change" == inactive ]]; then
		note "$fw_summary"
	elif [[ "$fw_change" == present ]]; then
		fw_summary="ufw already has a rule for port $port; left as it is"
		note "already present: $fw_summary"
	elif [[ "$fw_change" == unknown ]]; then
		die "could not read the firewall rules (sudo ufw status failed); nothing was changed in ufw"
	elif ! "$fw_planned"; then
		fw_summary="no rule added: it was not in the list of changes you confirmed; run the command again to add it"
		note "$fw_summary"
	else
		note "sudo $fw_rule"
		as_root ufw allow proto tcp from "$fw_source" to any port "$port" comment 'AO worker host'
		fw_summary="$port/tcp allowed from $fw_source"
		note "installed rule: $fw_summary"
	fi
else
	note "$fw_summary"
fi

current_step="git sign-in through gh"
say "[7/8] git sign-in through gh"
gh_signed_in=false
if as_user gh auth status --hostname github.com >/dev/null 2>&1; then
	gh_signed_in=true
	if as_user git config --global --get-all credential.https://github.com.helper 2>/dev/null | grep -q 'gh auth git-credential'; then
		note "already present"
	else
		as_user gh auth setup-git --hostname github.com >/dev/null
		note "installed: git uses gh's sign-in for github.com"
	fi
else
	note "gh is not signed in yet; the commands to sign in are listed at the end"
fi

current_step="AO worker host"
say "[8/8] AO worker host $version"
host_have="$(host_version)"
host_set_up=false
[[ -L "$host_root/current" && -x "$host_root/run-daemon.sh" && -f "$target_home/.config/systemd/user/ao-self-hosted.service" ]] && host_set_up=true
if [[ "$host_have" == "$version" ]] && "$host_set_up"; then
	note "already present (AO $host_have)"
elif [[ -n "$host_have" ]] && version_newer "$host_have" "$version"; then
	note "already present (AO $host_have, newer than $version; not downgraded)"
else
	fetch "$raw_url/v$version/scripts/install-worker-host.sh" "$stage/install-worker-host.sh"
	as_user bash "$stage/install-worker-host.sh" --version "$version"
	host_have="$(host_version)"
	[[ "$host_have" == "$version" ]] || die "install-worker-host.sh finished but the worker host reports ${host_have:-no version}"
	note "installed AO $host_have"
fi
current_step=""

say "Summary"
note "gh           $gh_have"
note "Claude Code  $claude_have"
note "Codex        $codex_have"
note "AO host      $host_have"
note "linger       on"
note "firewall     $fw_summary"
say "Sign in on this server as $target_user (interactive; skip what is already signed in):"
"$gh_signed_in" || note "gh auth login   then   gh auth setup-git"
note "claude auth login"
note "codex login --device-auth"
say "Then pair it: run ~/.local/bin/ao remote --show-password here, and in Settings > Servers > Add server enter this server's LAN address with port $port and that password."
}

valid_source() {
	local addr="${1%/*}" prefix="" octet
	[[ "$1" == */* ]] && prefix="${1##*/}"
	if [[ "$addr" =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ ]]; then
		local IFS=.
		for octet in $addr; do ((10#$octet <= 255)) || return 1; done
		[[ "$addr" != 0.0.0.0 ]] || return 1
		[[ -z "$prefix" ]] || { [[ "$prefix" =~ ^[0-9]{1,2}$ ]] && ((10#$prefix >= 1 && 10#$prefix <= 32)); } || return 1
		return 0
	fi
	if [[ "$addr" =~ ^[0-9A-Fa-f:]+$ && "$addr" == *:*:* && "$addr" != :: ]]; then
		[[ -z "$prefix" ]] || { [[ "$prefix" =~ ^[0-9]{1,3}$ ]] && ((10#$prefix >= 1 && 10#$prefix <= 128)); } || return 1
		return 0
	fi
	return 1
}

version_ge() {
	local a="${1%%[-+ ]*}" b="${2%%[-+ ]*}" i x y
	local IFS=.
	local -a pa pb
	read -r -a pa <<<"$a"
	read -r -a pb <<<"$b"
	for i in 0 1 2 3; do
		x="${pa[i]:-0}"; y="${pb[i]:-0}"
		[[ "$x" =~ ^[0-9]+$ ]] || x=0
		[[ "$y" =~ ^[0-9]+$ ]] || y=0
		((10#$x > 10#$y)) && return 0
		((10#$x < 10#$y)) && return 1
	done
	return 0
}

version_newer() {
	local pre_a="" pre_b=""
	[[ "$1" == *-* ]] && pre_a="${1#*-}"
	[[ "$2" == *-* ]] && pre_b="${2#*-}"
	version_ge "${2%%-*}" "${1%%-*}" || return 0
	version_ge "${1%%-*}" "${2%%-*}" || return 1
	[[ -n "$pre_b" ]] || return 1
	[[ -n "$pre_a" ]] || return 0
	[[ "$pre_a" != "$pre_b" ]] && version_ge "${pre_a//[!0-9.]/}" "${pre_b//[!0-9.]/}"
}

private_ipv4_range() {
	local prefix=32 a b rest
	[[ "$1" == */* ]] && prefix="${1##*/}"
	[[ "${1%/*}" =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ && "$prefix" =~ ^[0-9]{1,2}$ ]] || return 1
	IFS=. read -r a b rest <<<"${1%/*}"
	if ((10#$a == 10)); then ((10#$prefix >= 8)); return; fi
	if ((10#$a == 172 && 10#$b >= 16 && 10#$b <= 31)); then ((10#$prefix >= 12)); return; fi
	if ((10#$a == 192 && 10#$b == 168)); then ((10#$prefix >= 16)); return; fi
	return 1
}

as_root() {
	if "$is_root"; then "$@"; else sudo -- "$@"; fi
}

as_user() {
	if "$is_root"; then
		sudo -u "$target_user" -H -- env HOME="$target_home" PATH="$user_bin:$PATH" \
			XDG_RUNTIME_DIR="/run/user/$target_uid" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$target_uid/bus" "$@"
	else
		env PATH="$user_bin:$PATH" "$@"
	fi
}

tool_version() {
	local out
	out="$(as_user "$1" --version 2>/dev/null | awk -v f="$2" 'NR == 1 {print $f}' || true)"
	[[ "$out" =~ ^[0-9]+\.[0-9]+ ]] && printf '%s\n' "$out" && return 0
	if as_user sh -c "command -v $1" >/dev/null 2>&1; then printf 'unknown\n'; fi
	return 0
}

host_version() {
	local ao="$host_root/current/resources/daemon/ao"
	[[ -x "$ao" ]] || return 0
	as_user "$ao" version 2>/dev/null | awk 'NR == 1 {sub(/^v/, "", $1); print $1}' || true
}

firewall_change() {
	local status
	if ! status="$(as_root ufw status 2>/dev/null)" || [[ -z "$status" ]]; then
		printf 'unknown\n'
	elif [[ "$(head -n1 <<<"$status")" != "Status: active" ]]; then
		printf 'inactive\n'
	elif grep -Eq "(^|[[:space:]])$port(/(tcp|udp))?([[:space:]]|$)" <<<"$status"; then
		printf 'present\n'
	else
		printf 'add\n'
	fi
}

local_subnet() {
	local dev
	dev="$(ip -4 route show default 2>/dev/null | awk '{for (i = 1; i < NF; i++) if ($i == "dev") {print $(i + 1); exit}}' || true)"
	[[ -n "$dev" ]] || return 0
	ip -4 route show dev "$dev" proto kernel scope link 2>/dev/null | awk '$1 ~ /\// {print $1; exit}' || true
}

fetch() {
	curl --proto "=https" --proto-redir "=https" --tlsv1.2 -fsS -L --retry 3 --connect-timeout 20 -o "$2" "$1"
}

sha256_of() {
	sha256sum "$1" | awk '{print $1}'
}

install_gh() {
	local keyring="$stage/githubcli-archive-keyring.gpg" fprs fpr
	fetch "$gh_keyring_url" "$keyring"
	mkdir -m 0700 "$stage/gnupg"
	fprs="$(GNUPGHOME="$stage/gnupg" gpg --batch --show-keys --with-colons "$keyring" 2>/dev/null \
		| awk -F: '$1 == "pub" {want = 1; next} $1 == "fpr" && want {print $10; want = 0}' || true)"
	[[ -n "$fprs" ]] || die "GitHub CLI's apt key from $gh_keyring_url could not be read"
	for fpr in $fprs; do
		case " $gh_key_fprs " in
			*" $fpr "*) ;;
			*) die "GitHub CLI's apt key holds an unexpected key ($fpr); refusing to trust it" ;;
		esac
	done
	note "GitHub CLI apt key fingerprints match the pinned ones"
	printf '%s\n' "$gh_list" > "$stage/github-cli.list"
	as_root install -d -m 0755 "$sysroot/etc/apt/keyrings"
	as_root install -m 0644 "$keyring" "$sysroot/etc/apt/keyrings/githubcli-archive-keyring.gpg"
	as_root install -m 0644 "$stage/github-cli.list" "$sysroot/etc/apt/sources.list.d/github-cli.list"
	as_root apt-get update -q
	as_root env DEBIAN_FRONTEND=noninteractive apt-get install -y -q gh
}

install_codex() {
	local meta="$stage/codex-release.json" fields tag url digest actual bin
	fetch "$codex_release_api" "$meta"
	fields="$(python3 -I -c '
import json, sys
release = json.load(open(sys.argv[1]))
for asset in release.get("assets", []):
    if asset.get("name") == sys.argv[2]:
        print(release.get("tag_name", ""), asset.get("browser_download_url", ""), asset.get("digest") or "")
        break
' "$meta" "$codex_asset")"
	read -r tag url digest <<<"$fields"
	[[ -n "${url:-}" && "$url" == "$codex_download_prefix"*"/$codex_asset" ]] || die "Codex's latest release has no $codex_asset"
	[[ "${digest:-}" =~ ^sha256:[0-9a-f]{64}$ ]] || die "Codex release $tag has no SHA-256 for $codex_asset; refusing to install an unverified binary"
	note "downloading Codex $tag"
	fetch "$url" "$stage/$codex_asset"
	actual="$(sha256_of "$stage/$codex_asset")"
	[[ "sha256:$actual" == "$digest" ]] || die "SHA-256 mismatch for $codex_asset (expected ${digest#sha256:}, got $actual); nothing was installed"
	note "checksum OK ($actual)"
	mkdir "$stage/codex"
	tar -xzf "$stage/$codex_asset" -C "$stage/codex"
	bin="$stage/codex/${codex_asset%.tar.gz}"
	[[ -f "$bin" ]] || bin="$stage/codex/codex"
	[[ -f "$bin" ]] || die "$codex_asset holds no codex binary"
	as_user mkdir -p "$user_bin"
	as_user install -m 0755 "$bin" "$user_bin/codex"
}

main "$@"
