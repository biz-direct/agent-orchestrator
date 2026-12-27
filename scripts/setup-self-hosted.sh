#!/usr/bin/env bash
# Install AO's daemon resources from a release (the desktop app, or the Linux
# arm64 host package) or a locally built host bundle.
set -euo pipefail

usage() {
	printf '%s\n' 'Usage: setup-self-hosted.sh [--nightly | --bundle PATH] [--tunnel | --lan] [--install-only | --upgrade]'
	printf '%s\n' 'Installs Orchestrator under ~/.ao/host, starts a user service, and links it to your Orchestrator account (or prints pairing details).'
	printf '%s\n' 'Downloads stable by default; --nightly downloads the newest published nightly.'
	printf '%s\n' '--upgrade replaces the release of an installed systemd or launchd host and restarts it, keeping its service, access and pairing.'
	printf '%s\n' '--lan serves the authenticated listener on the local network (the default for a new install); with --upgrade it moves a loopback-only listener to the LAN and prints new pairing details.'
}

bundle=""
nightly=false
tunnel=false
lan=false
install_only=false
upgrade=false
while (($#)); do
	case "$1" in
		--nightly) nightly=true; shift ;;
		--bundle) bundle="${2:?--bundle needs a path}"; shift 2 ;;
		--tunnel) tunnel=true; shift ;;
		--lan) lan=true; shift ;;
		--install-only) install_only=true; shift ;;
		--upgrade) upgrade=true; shift ;;
		-h|--help) usage; exit 0 ;;
		*) usage >&2; exit 2 ;;
	esac
done
if "$nightly" && [[ -n "$bundle" ]]; then
	printf '%s\n' '--nightly cannot be combined with --bundle.' >&2; exit 2
fi
if "$lan" && { "$tunnel" || "$install_only"; }; then
	printf '%s\n' '--lan cannot be combined with --tunnel or --install-only.' >&2; exit 2
fi
if "$upgrade" && { "$install_only" || "$tunnel"; }; then
	printf '%s\n' '--upgrade cannot be combined with --install-only or --tunnel.' >&2; exit 2
fi

if [[ "$(id -u)" == 0 ]]; then
	printf '%s\n' 'Run this as the user who will own Orchestrator sessions, not as root.' >&2
	exit 1
fi

host_root="${AO_HOST_INSTALL_DIR:-$HOME/.ao/host}"
umask 077
mkdir -p "$host_root/releases"
command -v python3 >/dev/null || { printf '%s\n' 'python3 is required for host setup.' >&2; exit 1; }
# FORK: standard library only, without site: a Mac's own Python can put a folder macOS guards
# (~/Documents) on sys.path through a .pth file, and under launchd reading it waits on a privacy prompt.
python3() { command python3 -I -S "$@"; }

# Python locks Bash's inherited fd; the lock remains while Bash holds fd 9 and
# the kernel releases it after SIGKILL. This also works when piped to bash.
lock_path="$host_root/.install.lock"
if [[ -d "$lock_path" ]]; then
	printf 'Legacy install lock directory at %s; confirm no older setup is running before removing it.\n' "$lock_path" >&2
	exit 1
fi
exec 9>> "$lock_path"
lock_state="$(python3 -c '
import fcntl, os, stat, sys
path = sys.argv[1]
opened = os.fstat(9)
named = os.lstat(path)
if not stat.S_ISREG(opened.st_mode) or not stat.S_ISREG(named.st_mode) or (opened.st_dev, opened.st_ino) != (named.st_dev, named.st_ino) or opened.st_uid != os.geteuid() or opened.st_mode & 0o077:
    print("unsafe")
else:
    try:
        fcntl.flock(9, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        print("held")
    else:
        print("ready")
' "$lock_path")"
case "$lock_state" in
	ready) ;;
	held) printf 'Install lock is held at %s/.install.lock; another setup is running.\n' "$host_root" >&2; exit 1 ;;
	unsafe) printf 'Install lock at %s/.install.lock is not a private file owned by this user.\n' "$host_root" >&2; exit 1 ;;
	*) printf 'Cannot acquire install lock: %s\n' "$lock_state" >&2; exit 1 ;;
esac

stage="$(mktemp -d "$host_root/.setup.XXXXXX")"
linger_warning=""
cleanup() {
	rm -rf "$stage"
	exec 9>&-
	# FORK: the linger warning (see enable_linger) ends the output on every exit.
	[[ -z "$linger_warning" ]] || printf '\n%s\n' "$linger_warning" >&2
}
trap cleanup EXIT

platform="$(uname -s)"
arch="$(uname -m)"
case "$platform:$arch" in
	# FORK: a Mac installs this fork's server package, never upstream's app (fork#77).
	Darwin:arm64) asset='ao-host-darwin-arm64.tar.gz' ;;
	Darwin:x86_64) printf '%s\n' 'This fork publishes a macOS server package for Apple Silicon only; build one with scripts/build-host-package.sh and pass --bundle.' >&2; exit 1 ;;
	Linux:x86_64) asset='agent-orchestrator-linux-x64.AppImage' ;;
	# No arm64 Linux desktop app: releases carry the headless host package instead.
	Linux:aarch64|Linux:arm64) asset='ao-host-linux-arm64.tar.gz' ;;
	*) printf 'Unsupported host platform: %s/%s\n' "$platform" "$arch" >&2; exit 1 ;;
esac
command -v git >/dev/null || { printf '%s\n' 'git is required for Orchestrator projects and worktrees.' >&2; exit 1; }
service_file="$HOME/.config/systemd/user/ao-self-hosted.service"
# FORK: AO_HOST_SERVICE_LABEL names the LaunchAgent, so a second instance can be installed beside another.
launchd_label="${AO_HOST_SERVICE_LABEL:-dev.aoagents.self-hosted}"
[[ "$launchd_label" =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || { printf 'AO_HOST_SERVICE_LABEL is not a launchd label: %s\n' "$launchd_label" >&2; exit 1; }
[[ "$platform" == Darwin ]] && service_file="$HOME/Library/LaunchAgents/$launchd_label.plist"
if "$upgrade" && [[ ! -L "$host_root/current" || ! -x "$host_root/run-daemon.sh" || ! -f "$service_file" ]]; then
	printf '%s\n' '--upgrade needs a host installed as a service by this script.' >&2; exit 1
fi

extract_host_package() {
	python3 - "$1" <<'PY'
import posixpath, sys, tarfile
with tarfile.open(sys.argv[1], 'r:gz') as archive:
    for entry in archive:
        name = entry.name
        if (name != 'resources' and not name.startswith('resources/')) or '..' in name.split('/'):
            raise SystemExit(f'Unsafe host bundle path: {name}')
        if entry.issym():
            target = posixpath.normpath(posixpath.join(posixpath.dirname(name), entry.linkname))
            if posixpath.isabs(entry.linkname) or not target.startswith('resources/'):
                raise SystemExit(f'Unsafe host bundle link: {name}')
        elif not (entry.isfile() or entry.isdir()):
            raise SystemExit(f'Unsafe host bundle entry: {name}')
PY
	tar -xzf "$1" -C "$stage"
	resources="$stage/resources"
}

if [[ -n "$bundle" ]]; then
	[[ -f "$bundle" ]] || { printf 'Bundle not found: %s\n' "$bundle" >&2; exit 1; }
	extract_host_package "$bundle"
else
	command -v curl >/dev/null || { printf '%s\n' 'curl is required.' >&2; exit 1; }
	metadata="$stage/release.json"
	release_repo=OrchestratorInc/agent-orchestrator
	if [[ "$platform" == Darwin ]]; then
		"$nightly" && { printf '%s\n' 'This fork publishes no nightly; install a release.' >&2; exit 1; }
		release_repo=biz-direct/agent-orchestrator
	fi
	release_api="https://api.github.com/repos/$release_repo/releases/latest"
	"$nightly" && release_api="https://api.github.com/repos/$release_repo/releases?per_page=100"
	curl -fsSL --retry 3 --connect-timeout 20 --speed-limit 1024 --speed-time 60 "$release_api" -o "$metadata"
	asset_info="$(python3 - "$metadata" "$asset" "$nightly" <<'PY'
import json, re, sys
release = json.load(open(sys.argv[1]))
if sys.argv[3] == 'true':
    candidates = [r for r in release if r.get('prerelease') and not r.get('draft')
                  and '-nightly.' in r.get('tag_name', '') and r.get('published_at')]
    if not candidates:
        raise SystemExit('No published nightly release found.')
    release = max(candidates, key=lambda r: r['published_at'])
item = next((a for a in release.get('assets', []) if a['name'] == sys.argv[2]), None)
if not item or not re.fullmatch(r'sha256:[0-9a-f]{64}', item.get('digest') or ''):
    hint = ('; this release predates Linux arm64 support: build from source with'
            ' bootstrap-self-hosted.sh --source-ref main, or pass --bundle') if sys.argv[2].startswith('ao-host-linux-') else ''
    if sys.argv[2].startswith('ao-host-darwin-'):
        hint = '; this release predates macOS server packages: build one with scripts/build-host-package.sh and pass --bundle'
    raise SystemExit(f'No verified release asset: {sys.argv[2]}{hint}')
print(f"Downloading Orchestrator release: {release['tag_name']}", file=sys.stderr)
print(item['browser_download_url'])
print(item['digest'][7:])
PY
)"
	url="${asset_info%%$'\n'*}"
	digest="${asset_info#*$'\n'}"
	archive="$stage/$asset"
	curl -fL --retry 3 --connect-timeout 20 --speed-limit 1024 --speed-time 60 "$url" -o "$archive"
	if command -v shasum >/dev/null; then
		actual="$(shasum -a 256 "$archive" | awk '{print $1}')"
	else
		actual="$(sha256sum "$archive" | awk '{print $1}')"
	fi
	[[ "$actual" == "$digest" ]] || { printf '%s\n' 'Release SHA-256 mismatch.' >&2; exit 1; }
	if [[ "$asset" == *.tar.gz ]]; then
		extract_host_package "$archive"
	else
		if [[ "$platform" == Darwin ]]; then
			ditto -x -k "$archive" "$stage/extracted"
		else
			mkdir "$stage/extracted"
			(cd "$stage/extracted" && chmod +x "$archive" && "$archive" --appimage-extract >/dev/null)
		fi
		mapfile_path="$(find "$stage/extracted" \( -path '*/resources/daemon/ao' -o -path '*/Resources/daemon/ao' \) -type f -print -quit)"
		[[ -n "$mapfile_path" ]] || { printf '%s\n' 'Orchestrator daemon missing from release artifact.' >&2; exit 1; }
		resources="$(dirname "$(dirname "$mapfile_path")")"
	fi
fi

ao="$resources/daemon/ao"
node="$resources/acp-runtime/node/bin/node"
adapter="$resources/acp-runtime/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"
tmux="$resources/tmux/bin/tmux"
for required in "$ao" "$node" "$adapter"; do
	[[ -f "$required" ]] || { printf 'Incomplete Orchestrator host package: %s\n' "$required" >&2; exit 1; }
done
[[ -f "$tmux" ]] || {
	printf '%s\n' 'Orchestrator host package is missing its bundled tmux.' >&2; exit 1;
}
[[ -x "$tmux" ]] || {
	printf '%s\n' 'Orchestrator host package bundled tmux is not executable.' >&2; exit 1;
}
"$ao" version >/dev/null
if "$ao" remote --help >/dev/null 2>&1; then
	status=(remote)
	pair=(remote pair)
	share=(remote on --lan-only)
	off=(remote off)
	login=(remote on)
elif "$ao" remote-host --help >/dev/null; then
	status=(remote-host status)
	pair=(remote-host pair)
	share=(remote-host enable)
	off=(remote-host disable)
	login=(remote-host link)
else
	printf '%s\n' 'This Orchestrator build predates self-hosted remote support; use --bundle from this PR.' >&2
	exit 1
fi
"$node" --version >/dev/null

# Do not attach a second service to a daemon owned by another AO installation.
status="$("$ao" status --json)"
state="$(printf '%s' "$status" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("state", ""))')"
if [[ "$state" == ready ]]; then
	current_exe="$(printf '%s' "$status" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("executablePath", ""))')"
	real_root="$(cd "$host_root" 2>/dev/null && pwd -P || printf '%s' "$host_root")"
	[[ "$current_exe" == "$real_root"/* ]] && current_exe="$host_root/${current_exe#"$real_root"/}"
	case "$current_exe" in
		"$host_root"/releases/*/resources/daemon/ao|"$host_root"/current/resources/daemon/ao) ;;
		*) printf 'Another Orchestrator daemon is already running: %s. Stop it before setting up this host.\n' "$current_exe" >&2; exit 1 ;;
	esac
elif [[ "$state" != stopped && "$state" != stale ]]; then
	printf 'An Orchestrator daemon is already present but not ready (%s); resolve it before host setup.\n' "$state" >&2
	exit 1
fi

if [[ "$platform" == Linux ]] && ! "$install_only"; then
	command -v systemctl >/dev/null || { printf '%s\n' 'systemd user services are required; use --install-only for another service manager.' >&2; exit 1; }
	systemctl --user show-environment >/dev/null 2>&1 || { printf '%s\n' 'systemd user services are unavailable; use --install-only for another service manager.' >&2; exit 1; }
fi
if [[ -e "$host_root/current" && ! -L "$host_root/current" ]]; then
	printf 'Refusing to replace non-symlink: %s/current\n' "$host_root" >&2
	exit 1
fi
previous_target="$(readlink "$host_root/current" 2>/dev/null || true)"
previous_release="$previous_target"
prune_allowed=true
if [[ "$previous_release" == releases/* && "${previous_release#releases/}" =~ ^[0-9]{14}-[0-9]+$ ]]; then
	previous_release="$host_root/$previous_release"
elif [[ -n "$previous_release" ]]; then
	previous_name="${previous_release#"$host_root"/releases/}"
	[[ "$previous_name" != "$previous_release" && "$previous_name" =~ ^[0-9]{14}-[0-9]+$ ]] || prune_allowed=false
fi
running_release=""
if [[ "$state" == ready ]]; then
	case "$current_exe" in
		"$host_root"/releases/*/resources/daemon/ao) running_release="${current_exe%/resources/daemon/ao}" ;;
		"$host_root"/current/resources/daemon/ao) running_release="$previous_release" ;;
	esac
fi

release="$host_root/releases/$(date +%Y%m%d%H%M%S)-$$"
mkdir -p "$release/resources"
cp -R "$resources/daemon" "$resources/acp-runtime" "$resources/tmux" "$release/resources/"
prune_old_releases() {
	[[ "$prune_allowed" == true ]] || return 0
	for old in "$host_root"/releases/*; do
		[[ -d "$old" && ! -L "$old" && "${old##*/}" =~ ^[0-9]{14}-[0-9]+$ ]] || continue
		[[ "$old" == "$release" || "$old" == "$previous_release" || "$old" == "$running_release" ]] && continue
		rm -rf -- "$old"
	done
}
printf 'Installed Orchestrator host at %s\n' "$release"

install_cli_link() {
	[[ -z "${AO_HOST_INSTALL_DIR:-}" ]] || return 0
	local link="$HOME/.local/bin/ao" target="$host_root/current/resources/daemon/ao"
	mkdir -p "$(dirname "$link")"
	if [[ ! -e "$link" && ! -L "$link" ]] || [[ -L "$link" && "$(readlink "$link")" == "$target" ]]; then
		ln -sfn "$target" "$link"
	else
		printf 'Existing %s left unchanged; use %s directly.\n' "$link" "$target" >&2
	fi
}

if "$install_only"; then
	ln -sfn "$release" "$host_root/current"
	install_cli_link
	prune_old_releases
	printf 'Start with: %s/resources/daemon/ao daemon\n' "$host_root/current"
	exit 0
fi

runner="$host_root/run-daemon.sh"
if ! "$upgrade"; then
# A daemon launched by a service must see the same harness tools as this shell.
service_path="$HOME/.local/bin:$HOME/.ao/bin:$host_root/current/resources/acp-runtime/node/bin:$PATH"
printf '#!/usr/bin/env bash\nexport PATH=%q\n' "$service_path" > "$runner"
for name in AO_DATA_DIR AO_RUN_FILE AO_PORT; do
	if [[ -n "${!name-}" ]]; then
		printf 'export %s=%q\n' "$name" "${!name}" >> "$runner"
	fi
done
if [[ "$platform" == Darwin ]]; then
	# FORK: launchd sets HOME from the user record, not from this shell, and the
	# daemon's update finds its LaunchAgent by this label.
	printf 'export HOME=%q AO_HOST_SERVICE_LABEL=%q\n' "$HOME" "$launchd_label" >> "$runner"
fi
printf 'exec %q daemon\n' "$host_root/current/resources/daemon/ao" >> "$runner"
chmod 700 "$runner"
fi

if [[ "$platform" == Linux ]]; then
	if ! "$upgrade"; then
	unit_dir="$HOME/.config/systemd/user"
	mkdir -p "$unit_dir"
	escaped_runner="${runner//%/%%}"
	escaped_runner="${escaped_runner//\\/\\\\}"
	escaped_runner="${escaped_runner//\"/\\\"}"
	# Intentional KillMode=process: a cgroup kill would stop sessions the next daemon must adopt.
	# FORK: UMask=0022, not the login default (0002 on Ubuntu): group-writable session folders
	# fail agents' writable-ancestor checks (#138).
	printf '[Unit]\nDescription=Orchestrator self-hosted daemon\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart="%s"\nKillMode=process\nUMask=0022\nRestart=on-failure\nRestartSec=3\n\n[Install]\nWantedBy=default.target\n' \
		"$escaped_runner" > "$unit_dir/ao-self-hosted.service"
	systemctl --user daemon-reload
	systemctl --user enable ao-self-hosted.service
	else
	# FORK: an upgrade keeps the installed unit; one written before UMask was set gets it from a
	# drop-in, loaded before the restart below (#138).
	unit_file="$HOME/.config/systemd/user/ao-self-hosted.service"
	if [[ $'\n'"$(<"$unit_file")" != *$'\nUMask='* ]]; then
		mkdir -p "$unit_file.d"
		printf '[Service]\nUMask=0022\n' > "$unit_file.d/umask.conf"
		systemctl --user daemon-reload
	fi
	fi
	restore_previous_service() {
		if [[ -z "$previous_target" ]]; then
			if ! systemctl --user disable --now ao-self-hosted.service; then
				printf '%s\n' 'Could not stop and disable the failed Orchestrator service.' >&2
			fi
			rm -- "$host_root/current"
			return
		fi
		ln -sfn "$previous_target" "$host_root/current"
		if ! systemctl --user restart ao-self-hosted.service; then
			printf 'Previous Orchestrator release restored at %s/current, but its service did not restart.\n' "$host_root" >&2
		fi
	}
	ln -sfn "$release" "$host_root/current"
	if ! systemctl --user restart ao-self-hosted.service; then
		restore_previous_service
		printf '%s\n' 'Orchestrator service restart failed; inspect the service logs.' >&2
		exit 1
	fi
else
	plist="$service_file"
	mkdir -p "$(dirname "$plist")" "$host_root/logs"
	if ! "$upgrade"; then
	AO_HOST_PLIST="$plist" AO_HOST_RUNNER="$runner" AO_HOST_LOG_DIR="$host_root/logs" AO_HOST_LABEL="$launchd_label" python3 - <<'PY'
import os, plistlib
data = {
    'Label': os.environ['AO_HOST_LABEL'],
    'ProgramArguments': [os.environ['AO_HOST_RUNNER']],
    'RunAtLoad': True,
    'KeepAlive': True,
    'StandardOutPath': os.path.join(os.environ['AO_HOST_LOG_DIR'], 'daemon.log'),
    'StandardErrorPath': os.path.join(os.environ['AO_HOST_LOG_DIR'], 'daemon.err'),
}
with open(os.environ['AO_HOST_PLIST'], 'wb') as f:
    plistlib.dump(data, f)
PY
	fi
	restore_previous_launch_agent() {
		launchctl bootout "gui/$(id -u)" "$plist" >/dev/null 2>&1 || true
		if [[ -z "$previous_target" ]]; then
			rm -- "$host_root/current" "$plist"
			return
		fi
		ln -sfn "$previous_target" "$host_root/current"
		if ! launchctl bootstrap "gui/$(id -u)" "$plist"; then
			printf 'Previous Orchestrator release restored at %s/current, but its LaunchAgent did not start.\n' "$host_root" >&2
		fi
	}
	ln -sfn "$release" "$host_root/current"
	launchctl bootout "gui/$(id -u)" "$plist" >/dev/null 2>&1 || true
	if ! launchctl bootstrap "gui/$(id -u)" "$plist"; then
		restore_previous_launch_agent
		printf '%s\n' 'Orchestrator LaunchAgent start failed; inspect its logs.' >&2
		exit 1
	fi
fi

ready_attempts=20
"$upgrade" && ready_attempts=180
for ((attempt = 1; attempt <= ready_attempts; attempt++)); do
	status="$("$host_root/current/resources/daemon/ao" status --json)"
	state="$(printf '%s' "$status" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("state", ""))')"
	[[ "$state" == ready ]] && break
	sleep 1
done
[[ "$state" == ready ]] || {
	if [[ "$platform" == Linux ]]; then
		restore_previous_service
	else
		restore_previous_launch_agent
	fi
	printf '%s\n' 'Orchestrator service did not become ready; inspect the service logs.' >&2
	exit 1
}
# FORK: without linger systemd stops the user service when the user's last
# session ends and does not start it at boot until they log in. Turn it on
# once the service runs: without sudo (logind lets an active session do this
# for its own user), then with sudo only when it needs no password or a person
# at this terminal can type one. An unattended update runs in a transient unit
# with no terminal, so it never waits on a prompt. Linger is never worth
# failing or rolling back the install for: when it stays off, the output ends
# with the command to run.
enable_linger() {
	local user
	user="$(id -un)"
	linger_on() { [[ "$(loginctl show-user "$user" -p Linger --value 2>/dev/null || true)" == yes ]]; }
	linger_on && return 0
	loginctl --no-ask-password enable-linger "$user" >/dev/null 2>&1 || true
	if ! linger_on && command -v sudo >/dev/null; then
		sudo -n loginctl enable-linger "$user" >/dev/null 2>&1 || true
		# A person can answer: errors go to a terminal and sudo can open one.
		if ! linger_on && [[ -t 2 ]] && (exec </dev/tty) 2>/dev/null; then
			printf '\nKeeping Orchestrator running after logout needs sudo: loginctl enable-linger %s\n' "$user" >&2
			printf '%s\n' 'Enter your password, or press Ctrl-C to skip.' >&2
			# Ctrl-C ends only sudo; the install goes on.
			trap ':' INT
			# shellcheck disable=SC2024 # sudo is to read the password from the terminal.
			sudo loginctl enable-linger "$user" </dev/tty || true
			trap - INT
		fi
	fi
	if linger_on; then
		printf 'Linger is on for %s: Orchestrator keeps running after logout and starts at boot.\n' "$user"
	else
		linger_warning="Warning: linger is off for $user, so Orchestrator stops when $user logs out and does not start after a reboot until $user logs in.
To keep it running, run on this server: sudo loginctl enable-linger $user"
	fi
}
if [[ "$platform" == Linux ]] && command -v loginctl >/dev/null; then
	enable_linger || true
fi
# listener_mode prints off, loopback or lan for the authenticated listener,
# read from the daemon's own loopback status API.
listener_mode() {
	local port
	port="$("$host_root/current/resources/daemon/ao" status --json | python3 -c 'import json,sys; print(json.load(sys.stdin).get("port", ""))')"
	[[ "$port" =~ ^[0-9]+$ ]] || { printf '%s\n' 'Could not read the daemon port.' >&2; return 1; }
	python3 - "$port" <<'PY'
import json, sys, urllib.request
with urllib.request.urlopen(f"http://127.0.0.1:{sys.argv[1]}/api/v1/mobile/status", timeout=10) as response:
    status = json.load(response)
print("off" if not status.get("enabled") else "loopback" if status.get("loopbackOnly") else "lan")
PY
}

# FORK: a new Mac server turns on the daemon's saved keep-awake option
# (caffeinate -i while it runs); an upgrade keeps the user's choice.
keep_awake() {
	local port
	port="$("$host_root/current/resources/daemon/ao" status --json | python3 -c 'import json,sys; print(json.load(sys.stdin).get("port", ""))')"
	[[ "$port" =~ ^[0-9]+$ ]] || return 1
	python3 - "$port" <<'PY'
import json, sys, urllib.request
request = urllib.request.Request(f"http://127.0.0.1:{sys.argv[1]}/api/v1/mobile/keep-awake", data=b'{"enabled":true}', headers={"Content-Type": "application/json"}, method="POST")
with urllib.request.urlopen(request, timeout=10) as response:
    if not json.load(response).get("keepAwake", {}).get("enabled"):
        raise SystemExit(1)
PY
}
if [[ "$platform" == Darwin ]] && ! "$upgrade"; then
	if keep_awake >/dev/null 2>&1; then
		printf '%s\n' 'Keep-awake is on: this Mac does not sleep when idle while Orchestrator runs.'
	else
		printf '%s\n' 'Warning: could not turn on keep-awake; set this Mac never to sleep when idle in System Settings → Energy.' >&2
	fi
fi

if "$upgrade"; then
	install_cli_link
	prune_old_releases
	printf 'Updated Orchestrator host to %s\n' "$("$host_root/current/resources/daemon/ao" version)"
	"$lan" || exit 0
	mode="$(listener_mode)"
	if [[ "$mode" == lan ]]; then
		printf '%s\n' 'The authenticated listener is already on the local network.'
		exit 0
	fi
	if [[ "$mode" == loopback ]]; then
		# A running loopback listener cannot change bind mode in place.
		printf '%s\n' 'Moving the authenticated listener from loopback to the local network.'
		"$host_root/current/resources/daemon/ao" "${off[@]}" >/dev/null
	fi
fi

args=("${share[@]}")
"$tunnel" && args=(remote-host enable --tunnel-only)
enable_output="$("$host_root/current/resources/daemon/ao" "${args[@]}")"
addresses=()
password=""
while IFS= read -r line; do
	case "$line" in
		"Address: "*) addresses+=("$line") ;;
		"Password: "*) password="${line#Password: }" ;;
		# A fresh code is printed with the pairing details at the end.
		"Pairing code: "* | "One device can use it"*) ;;
		*) printf '%s\n' "$line" ;;
	esac
done <<< "$enable_output"
install_cli_link
prune_old_releases
if "$tunnel" && [[ "$enable_output" != *"Address: https://"* ]]; then
	address=""
	for attempt in {1..60}; do
		[[ "$enable_output" == *"Tunnel unavailable:"* ]] && break
		if status_output="$("$host_root/current/resources/daemon/ao" "${status[@]}" 2>/dev/null)"; then
			while IFS= read -r line; do
				if [[ "$line" == "Address: https://"* ]]; then
					address="$line"
					break
				fi
			done <<< "$status_output"
			[[ "$status_output" == *"Tunnel unavailable:"* ]] && break
		fi
		[[ -n "$address" ]] && break
		sleep 1
	done
	if [[ -n "$address" ]]; then
		addresses+=("$address")
	else
		printf '\nTunnel address is not ready. On this host, run: %s %s\n' "$host_root/current/resources/daemon/ao" "${status[*]}"
		printf '%s\n' 'Add the host on your laptop once status shows its HTTPS address.'
		exit 1
	fi
fi
# At a terminal, sign in from any device instead of copying a password: the
# host then appears on every desktop and phone signed in to that AO account.
# A release without `link`, or a sign-in that does not finish, falls back to
# the pairing details below.
# Without a terminal (an agent over SSH), say how to link instead.
# A release without `link` exits 0 for it too, printing its parent's help, so
# look for a flag only `link` has.
link_help="$("$host_root/current/resources/daemon/ao" "${login[@]}" --help 2>/dev/null || true)"
# With Orchestrator Cloud off there is no account to link: pair by code.
cloud_off="$("$host_root/current/resources/daemon/ao" remote --json 2>/dev/null | python3 -c 'import json,sys; print("true" if json.load(sys.stdin).get("cloudOff") else "false")' 2>/dev/null || true)"
# An upgrade of a linked host keeps its account; its devices already list it.
if "$tunnel" && [[ "$enable_output" == *"Linked to an Orchestrator account"* || "$enable_output" == *"Linked to an AO account"* ]]; then
	printf '\n%s\n' "${addresses[@]}"
	exit 0
fi
if "$tunnel" && [[ "$cloud_off" != true && "$link_help" == *--no-qr* ]]; then
	if [[ -t 1 ]]; then
		printf '\n%s\n' 'Press Ctrl-C to skip signing in and see the pairing details instead.'
		# Ctrl-C ends only the sign-in; this script goes on to the details.
		trap ':' INT
		linked=true
		"$host_root/current/resources/daemon/ao" "${login[@]}" || linked=false
		trap - INT
		"$linked" && exit 0
	fi
	printf '\nThe host is not linked to an Orchestrator account. To link it, run: %s %s\n' "$host_root/current/resources/daemon/ao" "${login[*]}"
	printf '%s\n' 'Or pair it by hand with these details.'
fi
# A one-time pairing code, made now so its 10 minutes start here. A release
# without `pair` prints its parent's help, and the password is shown instead.
code=""
if pair_output="$("$host_root/current/resources/daemon/ao" "${pair[@]}" 2>/dev/null)"; then
	while IFS= read -r line; do
		[[ "$line" == "Pairing code: "* ]] && code="${line#Pairing code: }"
	done <<< "$pair_output"
fi
printf '\nPair this host\n\n'
printf '%s\n' "${addresses[@]}"
if [[ -n "$code" ]]; then
	printf '\nPairing code: %s\n' "$code"
	printf 'One device can use it, within 10 minutes. For another, run: %s %s\n\n' "$host_root/current/resources/daemon/ao" "${pair[*]}"
else
	printf '\nPassword: %s\n\n' "$password"
fi
printf 'On your laptop: Settings → Remote hosts → Add host.\n'
if ! "$tunnel"; then
	printf 'To use it as a server for workers: ao worker-host add <name> --url <LAN address and port>\n'
fi
