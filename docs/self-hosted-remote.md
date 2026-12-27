# Self-hosted remote hosts (experimental)

Sessions stay on the machine that started them. Desktop and mobile are clients.
Desktop remote hosts need no account: add one in **Settings → Remote hosts → Add host** with its address and a one-time pairing code from `ao remote pair`. Cloud sandbox execution is separate.

This fork's builds ship with Orchestrator Cloud off (`FORK_DECISIONS.md`, `cloud`), so the account
steps on this page (signing in, `ao login`, the account's machine list) do not work. Desktop remote
hosts pair with no account. `ao login`, `ao hosts` and
`--host` say that Orchestrator Cloud is off; the installer prints the address and a pairing code
instead of a sign-in link; and `ao remote on` opens only the LAN listener with no account (it stops
a tunnel beside it, and refuses on a tunnel-only host), with `--tunnel` for a tunnel-only quick
tunnel bound to loopback. Plain `ao remote on` serves plain HTTP on every interface, so do not run
it on a VM with a public address. Where a step below runs `ao remote on` to sign in or add a
tunnel, use `ao remote pair` for a code, or `ao remote on --tunnel` for the tunnel ([CLI guide](cli/README.md#remote-access)). Phones pair with no account
([Pair and revoke devices](#pair-and-revoke-devices)), and worker hosts ([Servers](#run-workers-on-a-host-from-this-computer-experimental-fork-only)) do not use it.

## Set up a VM

You need a fresh Linux x64 machine with glibc as new as Ubuntu 22.04 (this
fork publishes host packages for Linux x64 only), outbound internet, `curl`,
`git`, `python3` and `tar`, and a non-root user with `sudo`. On Ubuntu 22.04 or
24.04, [provision-worker-host.sh](#prepare-an-ubuntu-server) installs those and
the coding agents for you. No inbound ports: devices reach the VM through a
Cloudflare tunnel.

1. SSH in:

   ```bash
   ssh -i /path/to/private-key USER@HOST_ADDRESS
   ```

2. Install AO:

   ```bash
   sudo loginctl enable-linger "$(id -un)" && curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/main/scripts/install-worker-host.sh | bash -s -- -- --tunnel
   ```

   This keeps your user's services running after you log out (`loginctl
   enable-linger`), then installs the latest release of this fork after
   checking its SHA-256, a user service and the tunnel. Add
   `--version X.Y.Z` before the second `--` to install the release your
   desktop runs. Upstream's `bootstrap-self-hosted.sh` installs upstream's
   build, not this fork's: do not use it on a fork host.

3. Sign in. The installer ends with a sign-in link and a QR code. Open the link
   on any device, or scan the QR code with your phone, check that the page
   shows the same code as the terminal, and sign in to your AO account. The
   link expires after 5 minutes; run `~/.local/bin/ao remote on` for a new one. Press Ctrl-C to skip signing in; the installer then prints the
   address and a one-time pairing code for pairing by hand.

4. Check on the VM:

   ```bash
   ~/.local/bin/ao remote
   ```

   It shows `Fixed address: it stays the same after restarts.` and an
   `https://h-….useao.dev` address. To pair a device by hand, run
   `~/.local/bin/ao remote pair` for a one-time code.

5. On your laptop or phone, sign in to the same AO account. The VM appears
   within about 30 seconds, under the VM's hostname. The desktop app looks for
   new machines only while its window is open.

The VM keeps your sign-in, so `ao hosts` and `--host` work there;
`~/.local/bin/ao logout` removes it and the VM stays on your account. To upgrade without deleting sessions, re-run the install command without
`-- --tunnel` (an installed host keeps its access); a linked VM stays linked
and skips the sign-in. The
installer uses `~/.ao/host`; it does not copy agent or GitHub credentials from
your laptop.

Use the same channel on the VM and your desktop: stable with stable, nightly
with nightly. Updating your laptop alone does not update the VM, but the
desktop shows each host's version and flags a host that runs an older build of
its channel. Click **Update** next to the host in **Settings → Remote hosts**
to install the newest release of the VM's channel and restart its service;
sessions keep running. Turn on **Auto update remote hosts** there to have the
desktop start that update by itself whenever a saved host runs an older version
than this computer. On a Linux VM this fork installs the newest release of
this fork (not upstream's), after checking its SHA-256, with that release's
`setup-self-hosted.sh --upgrade` in the `ao-self-hosted-update` user unit;
read its output with
`journalctl --user -u ao-self-hosted-update.service --no-pager`. On a Mac
installed with the setup script it runs as the
`dev.aoagents.self-hosted-update` launchd job and logs to
`~/.ao/host/logs/update.log`. A remote Mac running the Orchestrator desktop
app updates after you confirm: your desktop first asks that Mac which version
its own update channel installs and names it in the confirm, then the app there
downloads the update, closes and relaunches. It refuses while a chat there has
an unsent message that Orchestrator couldn't save, or files still attaching to
one, so the relaunch doesn't lose them. Auto update updates these computers
too, without the confirm.
A host on a release from before desktop updates has to be updated by hand
once. Releases before `ao remote` name its commands `ao remote-host status`,
`enable`, `disable`, `link`, `pair`, `devices` and
`require-device-credentials`, and have no `ao login` or `ao hosts`. A release without `ao remote-host link` prints an address and password
instead of the sign-in link; pair it by hand, or install nightly. A release without
`ao remote-host pair` prints the pairing password where a newer one prints a
pairing code.

### Other install options

This fork publishes no nightly and no Linux arm64 host package; it does
publish one for Apple Silicon Macs (see [Use a Mac as a
server](#use-a-mac-as-a-server)). For a package you built yourself, use
`scripts/setup-self-hosted.sh --bundle <package>`.

**A trusted LAN/VPN** instead of the tunnel: end the command with
`bash -s -- -- --lan` (the default for a new install). This uses plaintext HTTP and pairing
by hand; never expose the port publicly. The VM must stay powered on.

## Set up a VM as an agent

An agent that runs commands over SSH has no terminal, so the installer skips
the sign-in step and prints pairing details instead. The sign-in link needs
the user, and `ao remote on` waits up to 5 minutes for them, so run it
in the background and read its output.

Check the machine first:

```bash
ssh USER@HOST 'uname -m; getconf GNU_LIBC_VERSION; command -v curl git python3 tar; sudo -n true && echo sudo ok'
```

It needs `x86_64`, glibc 2.34 or newer, `curl`, `git`, `python3` and `tar`,
and `sudo ok`. Without `sudo ok`, `sudo` needs a password the agent cannot type, so
the user runs the step 1 command (without `ssh USER@HOST`) in their own SSH
session.

1. Install:

   ```bash
   ssh USER@HOST 'set -o pipefail; sudo loginctl enable-linger "$(id -un)" && curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/main/scripts/install-worker-host.sh | bash -s -- -- --tunnel'
   ```

   `pipefail` makes a failed download exit non-zero. The output ends with a
   `Pairing code:` line (`Password:` from an older release). Do not write it
   anywhere.

2. Start the sign-in and read the link:

   ```bash
   ssh USER@HOST 'nohup ~/.local/bin/ao remote on --no-qr > ~/.ao/link.log 2>&1 < /dev/null & sleep 5; cat ~/.ao/link.log'
   ```

   Add `--label "Name"` to choose the name devices show; the default is the
   name the account already has for the VM, else its hostname.

3. Give the user the `https://…/device?user_code=…` link and its code. Ask them
   to open it, check the code, and sign in within 5 minutes.

4. When they confirm, run `ssh USER@HOST 'cat ~/.ao/link.log'` again. Success
   reads `Linked "<name>" to <email>.` (or `already linked`) followed by
   `Address: https://h-….useao.dev`. Do not repeat its `Pairing code:` line.
   If it says the link expired, repeat step 2.

5. Remove the log: `ssh USER@HOST 'rm -f ~/.ao/link.log'`.

Then make the VM ready for work, as in [Use the VM](#use-the-vm). Over SSH,
`~/.local/bin/ao agent ls --refresh` must show the user's coding agent installed
and signed in (they do that in **Settings → Agents** with the VM selected), and
`gh auth status` must show GitHub signed in (they run `gh auth login` and
`gh auth setup-git` themselves). Then clone the project on the VM and add it
with `~/.local/bin/ao project add`.

To check the host later, run `~/.local/bin/ao remote`. It does
not print the password unless you add `--show-password`.

## Pair and revoke devices

Each device that pairs by hand gets its own token, which you can revoke
without touching the others.

| Command | What it does |
| --- | --- |
| `ao remote pair` | Prints the address and a pairing code. One device can use the code, within 10 minutes. |
| `ao remote devices` | Lists the devices that can reach the host. Devices signed in to the linked account share one token and show as one row. |
| `ao remote devices revoke <ID>` | Revokes one device and closes its connections. |
| `ao remote devices revoke --all` | Revokes every device and rotates the pairing password. A host signed in with `ao login` stays on the account; otherwise the account is unlinked too. |

A device paired before pairing codes holds the pairing password. A current
desktop or phone swaps it for its own token the next time it connects, and
keeps the password in case the host goes back to an older release. A revoked
device that still holds the password can pair again until you run
`ao remote devices revoke --all`.

## Use the VM

To link a VM that is already installed, run `~/.local/bin/ao remote on` on the
VM and sign in as above. To move it to another account, first run
`~/.local/bin/ao login` and sign in to that account.

For private Git clones, pushes, or PRs, authenticate on the VM as the AO user:

```bash
gh auth login
gh auth setup-git
gh auth status
```

Pairing does not copy GitHub credentials from your laptop.

1. Link the VM with `ao remote on` as above. To pair by hand instead,
   with no sign-in, in **Settings → Remote hosts → Add host** on a laptop
   enter the VM's name, exact `Address:` and the code from
   `ao remote pair`; or sign in on mobile
   under **Settings → Account** and pair it once under **Settings → Machines**.
2. Sign in to the same AO account on your other laptops and phones. Hosts,
   projects, and sessions load automatically. A running client may take up to
   30 seconds to find a newly linked host.
3. Use **Projects +** to clone or import a project on the VM. In desktop
   **Settings → Agents**, select the VM to install/sign in to an agent there.

The host publishes a changed quick-tunnel address to AO Cloud automatically.
Desktop connections saved before account linking keep their own credential
and are not attributed to whichever account signs in next. Re-pair
only if you want to replace that local credential with an account-scoped one.

## If the VM does not show up

| Symptom | Check |
| --- | --- |
| Not listed on the laptop | Open the AO window: the desktop looks for new machines only while it is visible. Sign in to the same AO account as the VM. On the VM, `ao remote` shows `Fixed address`. |
| Listed but does not connect, after you paired it by hand | That desktop keeps the credential it paired with. If the VM revoked it or its password changed since, remove the host in **Settings → Remote hosts**; it comes back with the account's credential within 30 seconds. |
| The sign-in link expired | Run `~/.local/bin/ao remote on` again. |
| No sign-in link at the end of the install | You ran it without a terminal, pressed Ctrl-C, or used `--lan`. Run `~/.local/bin/ao remote on`; on a `--lan` machine it adds a Cloudflare tunnel next to the LAN listener. A release without `ao remote` or `ao remote-host link` needs an update, or nightly. |

## Status and other hosts

On the host, use `~/.local/bin/ao status` for daemon status,
`systemctl --user status ao-self-hosted.service --no-pager` for the service,
or `journalctl --user -u ao-self-hosted.service -n 100 --no-pager` for logs.
Run `~/.local/bin/ao remote off` to stop remote access.

For macOS or another service manager, use the
[lower-level installer](../scripts/setup-self-hosted.sh); pass `--nightly` to
select the nightly channel (Linux only in this fork). On macOS it installs this
fork's Apple Silicon package as a LaunchAgent that runs only while the user is
logged in (see [Use a Mac as a server](#use-a-mac-as-a-server)); for a container,
use `--install-only` and supervise `ao daemon` yourself. Windows is not a
native host. Projects still need their own build dependencies on the host.

Removing a saved connection on desktop/mobile does not stop the host or its
sessions.

## Run workers on a host from this computer (experimental, fork only)

The steps above move a whole project to the host. `ao worker-host` instead keeps
the orchestrator on this computer and runs only worker sessions on the host. It
is CLI-only and needs no AO Cloud account.

### Prepare an Ubuntu server

On a fresh Ubuntu 22.04 or 24.04 x86_64 server, one script installs what a
worker needs and then the worker host. **Settings → Servers → Add server**
shows the command for the release this computer runs, with a copy button. Run it
over SSH as the user who will own the sessions (not root):

```sh
curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/v<version>/scripts/provision-worker-host.sh | bash -s -- --version <version>
```

It first lists every change it would make and asks on the terminal; without a
terminal (an agent over SSH) it needs `--yes`. Then, skipping what is already
there and printing `already present` or `installed …` for each step:

1. apt prerequisites: `ca-certificates curl git gnupg python3 tar bubblewrap`.
2. `gh` 2.73.0 or newer from GitHub's signed apt repository
   (`cli.github.com`); the script checks the downloaded key's fingerprints
   against the two it pins before trusting it.
3. Claude Code with Anthropic's installer (`https://claude.ai/install.sh`).
   That installer script has no published checksum or signature; it is trusted
   on its https download, and the output says so.
4. Codex from its GitHub release binary
   (`codex-x86_64-unknown-linux-musl.tar.gz`, no Node), checked against the
   SHA-256 GitHub records for that asset, into `~/.local/bin/codex`.
5. `loginctl enable-linger` for the user, so the worker host keeps running after
   logout.
6. Firewall, only when ufw is already active: `ufw allow proto tcp from <local
   subnet> to any port 3011`, printed in full first. The local subnet is used
   only when it is private (10/8, 172.16/12, 192.168/16); on a public network,
   such as a cloud provider's shared range, the script stops before changing
   anything and asks for `--firewall-source`. It never enables ufw, never opens
   the port to every address and leaves an existing rule for 3011 alone.
   `--firewall-source 10.8.0.0/24` names the range to allow, such as a VPN.
7. `gh auth setup-git`, only when `gh auth status` already succeeds.
8. This release's `install-worker-host.sh --version <version>`, unless that
   version is installed.

It never downgrades `gh`, Claude Code, Codex or the worker host, and never signs
in for you: at the end it prints a version summary and the sign-in commands
(`gh auth login`, `claude auth login`, `codex login --device-auth`) to run
yourself. It warns when the server has less than 4 GiB of memory: with the
automatic worker limit's default floor of 4 GB free memory such a server gets 0
workers. A failed step stops the script and names the step; run the same
command again and finished steps are skipped. Run as root, it refuses unless
`--user NAME` names the normal user who owns the sessions. It never prints
tokens, the environment or home folder contents.

### Install or update a server

Every fork release carries the worker host packages for Linux x64
(`ao-host-linux-x64.tar.gz`) and, from the first release after 0.4.2, Apple
Silicon macOS (`ao-host-darwin-arm64.tar.gz`), each with its `.sha256`, for the
same version as the desktop app. On the server (Linux x64 with glibc as new as
Ubuntu 22.04, systemd user services, `git`, `curl` and `python3`; or an Apple
Silicon Mac, see [Use a Mac as a server](#use-a-mac-as-a-server)), as the user
who will own the sessions, run one command, naming the version your desktop runs:

```sh
curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/main/scripts/install-worker-host.sh | bash -s -- --version <version>
```

- It downloads the package from that release of
  `github.com/biz-direct/agent-orchestrator`, checks its SHA-256 and refuses a
  mismatch or a release without a checksum, then installs it with
  `scripts/setup-self-hosted.sh` from the same release tag. Nothing is built on
  the server. Without `--version` it installs the latest release.
- On a new server it installs AO under `~/.ao/host`, the
  `ao-self-hosted.service` user service and remote access.
- On a server that already runs AO from that installer, the same command
  updates it in place: the service restarts on the new release (and goes back
  to the old one if the daemon does not come up), and running sessions are kept.
  If that version is already installed it does nothing; `--force` reinstalls.
- Once the service runs it turns on linger for the user (`loginctl
  enable-linger`), so AO keeps running after logout and starts at boot. It
  tries without sudo first (systemd's default policy allows it for your own
  user from an active login), then `sudo -n`, then, only when you are at a
  terminal, asks for your sudo password (Ctrl-C skips it). An agent over SSH
  or an update from this computer never waits on a password. If linger stays off, the install still
  succeeds and the output ends with a warning and the command to run, `sudo
  loginctl enable-linger <user>`. Releases up to 0.3.20 only print that
  command, so the install commands above run it first.
- Arguments after `--` go to `setup-self-hosted.sh`.
- For a package you built yourself (`scripts/build-host-package.sh` on a
  Linux x64 machine or an Apple Silicon Mac), use
  `scripts/setup-self-hosted.sh --bundle <package>` (add `--upgrade` on an
  installed server).

### Use a Mac as a server

An Apple Silicon Mac can run workers for another computer the same way, from
the same releases (tested on macOS 26). Its service is a LaunchAgent,
`~/Library/LaunchAgents/dev.aoagents.self-hosted.plist`, and AO lives under
`~/.ao/host` as on Linux. Intel Macs are not supported.

On the Mac, signed in as the user who will own the sessions (an admin account
is not needed, and should not be the one you use day to day if others share
the Mac), in Terminal:

1. Install Apple's command line tools for `git`: `xcode-select --install`.
2. Install `gh` 2.73 or newer (`brew install gh`, or the package from
   https://cli.github.com/), Claude Code
   (`curl -fsSL https://claude.ai/install.sh | bash`) and, for Codex workers,
   Codex (`brew install codex`). `provision-worker-host.sh` is Ubuntu-only, so
   on a Mac these are installed by hand.
3. Sign in, each once: `gh auth login`, then `gh auth setup-git` so git uses
   that sign-in for https remotes; `claude auth login`; `codex login
   --device-auth`. Set the commit identity with `git config --global
   user.name` and `user.email`. Claude Code and `gh` keep their sign-ins in
   the login keychain.
4. Install the server, naming the version your desktop runs:

   ```sh
   curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/main/scripts/install-worker-host.sh | bash -s -- --version <version>
   ```

   It checks the package's SHA-256, installs it under `~/.ao/host`, loads the
   LaunchAgent, turns on remote access on the local network and prints the
   address and a pairing code. On your desktop, add the server with
   **Settings → Servers → Add server** (or `ao worker-host add`).

Keeping it running:

- **Sleep.** A new install turns on the daemon's keep-awake option, saved with
  its settings and applied at each start: while the daemon runs it holds
  `caffeinate -i`, so the Mac does not sleep when idle; the display may still
  turn off. To turn it off, run on the Mac `curl -fsS -X POST
  http://127.0.0.1:3001/api/v1/mobile/keep-awake -d '{"enabled":false}'`
  (an update keeps the choice). It does not stop a
  forced sleep (the Apple menu, or closing a laptop's lid without an external
  display). On a desktop Mac, also turn on **System Settings → Energy →
  Start up automatically after a power failure**, and keep a laptop on power
  with its lid open.
- **Logout.** A LaunchAgent runs inside the user's login session. A locked
  screen is fine, and so is switching to another user. Logging out stops the
  service and ends the user's processes, worker sessions included.
- **Reboot.** After a restart nothing runs until that user logs in; then
  launchd starts the service and the desktop reconnects. To have that happen
  unattended, turn on **System Settings → Users & Groups → Automatically log
  in as** that user. macOS offers it only while FileVault is off; with
  FileVault on, someone has to log in after each restart (for a planned one,
  `sudo fdesetup authrestart` unlocks the disk once). A system LaunchDaemon
  would start at boot without a login, but the login keychain holding the
  Claude Code and `gh` sign-ins stays locked until that user logs in, so
  workers could not sign in; the installer does not offer it.
- **Firewall.** With the macOS firewall on (it is off by default), macOS may
  ask on the Mac's screen to allow incoming connections for `ao`, and may ask
  again after an update, because each release is a new binary. Allow it, or
  keep the firewall off on a trusted network.

To look at it: `~/.local/bin/ao status`,
`launchctl print gui/$(id -u)/dev.aoagents.self-hosted` for the service, and
`~/.ao/host/logs/daemon.log` and `daemon.err` for its output. Updates from your
desktop work as on Linux (see the next section): the server runs the install in
the `dev.aoagents.self-hosted-update` launchd job and logs it to
`~/.ao/host/logs/update.log`. Running workers keep going during the restart,
because they run in their own process sessions, which launchd does not stop
with the service.

To remove it, first stop its workers from your desktop and remove the server
there, then on the Mac:

```sh
launchctl bootout gui/$(id -u)/dev.aoagents.self-hosted
launchctl bootout gui/$(id -u)/dev.aoagents.self-hosted-update 2>/dev/null
rm ~/Library/LaunchAgents/dev.aoagents.self-hosted.plist
rm -rf ~/.ao/host ~/.local/bin/ao
```

That leaves AO's data in `~/.ao` (projects, worktrees, logs); delete it too to
remove everything.

`AO_HOST_SERVICE_LABEL` names a different LaunchAgent, so a second instance can
run beside the first, for example to test a release with its own `HOME`,
`AO_DATA_DIR`, `AO_RUN_FILE` and `AO_PORT`. The update job is then named
`<label>-update`.

### Update a server from this computer

A paired server can be updated from this computer, with no shell on it:

```sh
ao worker-host update vm                   # install this computer's release
ao worker-host update vm --version 0.3.3   # or a named release of this fork
```

In the desktop app, **Settings → Servers** offers **Update server** in the
"needs update" notice and on any server whose release is older than this
computer's. The server row then shows "Updating to <version>…" and the step
under way, and afterwards the new release, or why the update failed with the
last lines of the update log. The route is `POST /api/v1/worker-hosts/{name}/update`;
`GET /api/v1/worker-hosts/{name}` reports progress in `update`.

- This computer tells the server, over the paired channel, to update itself.
  The server downloads that release's `ao-host-linux-x64.tar.gz` (on a Mac
  `ao-host-darwin-arm64.tar.gz`) and `.sha256`
  from `github.com/biz-direct/agent-orchestrator` only (the request names a
  version, never a URL), refuses a missing or mismatched checksum, and installs
  it with that release's `setup-self-hosted.sh --upgrade`, the same path as
  `install-worker-host.sh`. The install runs in the transient
  `ao-self-hosted-update` systemd user unit (on a Mac, the
  `dev.aoagents.self-hosted-update` launchd job, logged to
  `~/.ao/host/logs/update.log`), so it outlives the service restart it causes;
  read it with
  `journalctl --user -u ao-self-hosted-update.service --no-pager`. The
  package (about 100 MB) and script are downloaded to `~/.ao/host/updates`
  and removed once the install succeeds; a failed update's stay until the
  next update replaces them.
- The update is in place: the service restarts on the same address, running
  workers keep going (`KillMode=process`) and the pairing stays. A service
  whose restart would stop its sessions is refused, listing them; `--force`
  (**Update anyway** in the app) goes ahead. `--force` also reinstalls the
  release the server runs, or installs an older one, but never one before
  0.3.3 (`WORKER_HOST_UPDATE_RELEASE_TOO_OLD`, and `HOST_UPDATE_RELEASE_TOO_OLD`
  on the server itself): those releases have the update route that installs
  upstream's release, so the server could not be updated from here again.
- The restarted service runs with `UMask=0022`: new installs write it into the
  unit, and an update adds it to an older unit as a drop-in (#138).
- **A server from before this update route (0.3.2 and older)**: its own update
  route would install upstream's release, so it is never called. Instead this
  computer opens a shell terminal on the server over the same paired channel,
  types one command and closes the terminal. The command starts
  `install-worker-host.sh --version <version>` from this fork in the
  `ao-self-hosted-update` unit, which verifies the checksum and updates in
  place as above. It is written to `~/.ao/host/update-bootstrap.sh` on the
  server. The unit gets the server's `AO_DATA_DIR`, `AO_RUN_FILE` and
  `AO_PORT` when its shell has them, so a server set up with a custom data
  directory or port updates too; `--force` reinstalls through
  `install-worker-host.sh --force`. After that one update the server has the
  route and is updated through it. A server not installed as a service by the
  installer cannot be updated from here; the refusal gives the command to run
  on it. Neither can a macOS server from before the route (it predates the
  macOS server package, so it was not installed from this fork) or one without
  a systemd user service: the command checks first and nothing is written
  there; the refusal says why and gives the command to run on the server.

### Keep servers updated automatically

Off until switched on. **Settings → Servers → Updates → Keep servers
updated** (`ao worker-host auto-update on`) keeps every server on this
computer's release; a server's own choice in its **Edit** dialog
(`ao worker-host set vm --auto-update on|off|default`) overrides it. The routes
are `GET`/`PATCH /api/v1/worker-host-settings` and `autoUpdate` on
`PATCH /api/v1/worker-hosts/{name}`.

- When this computer updates (and so whenever its daemon starts), and on each
  30-second health check after that, every opted-in server on an older release
  is updated to this computer's own release through the update above.
- It never interrupts a turn: while any session on the server (whoever started
  it) is mid-turn, it waits. It is never forced, so a server that restarts in
  place (`KillMode=process`) is updated with its idle sessions kept, and one
  whose restart would stop its sessions waits until it has none.
- It never downgrades: a server on a newer release is left alone and the row
  says to update this computer instead.
- A failed update is retried after 5 minutes, then 15, 45 and so on, up to
  every 6 hours. The row shows why and when the next try is, and the
  orchestrators of the projects that ran workers on that server are told once
  per release. A release this computer cannot install there (before 0.3.3, or
  a server from before the update route that is not a Linux systemd service) is
  not retried until this computer's release changes. A Mac server asked for a
  release without a macOS package (0.4.2 and older) fails like any update that
  cannot download its package, and is retried as above.
- Each server row shows when it last updated, and to which release.
- Only a release build updates servers. A desktop run from a checkout updates
  nothing (it reports upstream's version, not a fork release), and before the
  first update to a release this computer confirms that release is published
  with its `ao-host-linux-x64.tar.gz.sha256` (published with the macOS one). A release that is not is shown as
  "No matching release", with no retries and no notice; this computer asks
  again after an hour, so a release published later is picked up. A check
  that gets no answer within 15 seconds waits for the next pass.

### Reset a server's copy of a project

The first spawn of a project on a server clones its `origin` there as the
project `<server>-<project>`, in `~/ao-projects/<server>-<project>`. When the
project's `origin` later moves to a different repository, spawns there are
refused with `WORKER_HOST_PROJECT_MISMATCH`. Remove the server's copy from this
computer, with no shell on the server, and the next spawn clones the current
`origin`:

```sh
ao worker-host project reset vm --project app
```

In the desktop app, **Settings → Servers** offers **Reset project copy** on a
server that has copies of this computer's projects (`projects` in
`GET /api/v1/worker-hosts/{name}`); pick the project and confirm. The route is
`POST /api/v1/worker-hosts/{name}/projects/{projectId}/reset`.

- It is refused with `WORKER_HOST_PROJECT_HAS_LIVE_WORKERS`, listing them,
  while a worker of the project that this computer started runs on the server
  (the server is read again first, so a worker that already finished does not
  block) or a spawn there is starting. The server refuses on its own while any
  session of that project is live there, whoever started it.
- The server unregisters `<server>-<project>` (as `ao project rm` does) and
  deletes `~/ao-projects/<server>-<project>`, through its
  `DELETE /api/v1/remote-host/projects/{id}` route. It removes only a project
  registered inside that folder, and only a folder that holds no other
  project (`HOST_PROJECT_NOT_MANAGED`), so a project added on the server itself
  is never touched.
- It is also refused with `WORKER_HOST_PROJECT_HAS_UNPUSHED_BRANCHES` while
  any local branch in the server's copy has commits that are on no remote, or
  cannot be checked (the same `git rev-list <branch> --not --remotes` check
  the retention clean-up uses). The refusal lists each branch with the
  sessions that worked on it, such as an ended worker that can still be
  restored: restore it and push its branch, then reset again.
- After a reset, this computer's ended workers of the project there are
  marked gone, with the reset as the reason, so they are no longer offered
  for restore (`WORKER_HOST_SESSION_GONE`). The reset lists them
  (`endedWorkers`). This computer keeps its link to the server's project, so
  the next spawn clones the current `origin` under the same id.
- The route came with worker-host protocol 2. A server on an older release is
  marked "needs update" and the reset is refused with
  `WORKER_HOST_NEEDS_UPDATE`; update it first (`ao worker-host update`).

### Automatic worker limits

On the controller, edit a server in **Settings > Servers** and set **Worker limit
mode** to **Auto**, or run:

```sh
ao worker-host set vm --worker-limit auto --memory-target 80 --min-free-gb 4
ao worker-host set vm --load-per-core 1.5 --max-workers 8
```

The controller reads the server's memory and five-minute load before each spawn
or restore. The default policy leaves 20% of RAM available, with at least 4 GB
available. Linux uses `MemAvailable` and macOS uses `vm_stat`, so reclaimable cache
contributes to available RAM. A start reserves 1.5 GB until it returns. After
three sampled workers, the controller uses the median RSS of up to 31 recently
observed worker process trees from the last 24 hours. Set
`--worker-footprint-gb N` to override the estimate, or set it to 0 to use learning
again. GB is decimal.

The optional CPU gate uses five-minute load per logical core and starts off.
The suggested threshold is 1.5. The optional hard cap counts live sessions, including parked workers, and pending starts. Set either `--load-per-core` or `--max-workers` to 0 to disable
that gate. `WORKER_HOST_AT_CAPACITY` includes the gate that refused the start and
the measurements used. `ao worker-host show` and `ao session top` report the latest
server measurements. Older compatible servers use their fixed limits. Update
them to enable Auto. A numeric `--worker-limit N` selects Fixed.

During a health check, a server above its used-memory target or below its
available-memory floor can park one delegated worker, oldest idle first. The
server remeasures before parking and stops as soon as memory recovers. Working,
waiting, pinned or visible workers and workers whose controller or project
turned off automatic parking are ineligible.

For pool placement, fixed servers rank by the share of their slots that are
free. Auto servers rank by available GB above the larger of the two memory
floors, after pending reservations. When eligible servers use both modes, Auto
uses the share of its allocatable memory budget available on the same basis
(headroom divided by total memory minus the larger floor). A server that
cannot admit the worker is skipped before ranking.

### Pair and use a server

The host serves its authenticated listener on the local network. A new install
does this by default; to move an installed host whose listener is bound to
loopback (a `--tunnel` install), re-run the installer on it with `--upgrade --lan`
(through `install-worker-host.sh`, add `-- --lan`). That rotates the pairing
password and prints the host's LAN address; running sessions are kept. On the
host, `ao remote --show-password` (`ao remote-host status --show-password` on
older releases) prints the password. Then, on this computer:

```sh
ao worker-host add vm --url 192.168.1.20:3011 --password-stdin   # --worker-limit 3 by default
ao worker-host ls                     # state, live workers / limit, and why
ao worker-host show vm
ao worker-host refresh vm             # check the state now (no name: every server)
ao worker-host set vm --worker-limit 2 --retention-days 30 --idle-notice 2h
ao spawn --worker-host vm --project <project-id> --name "task" --prompt "..."
ao session ls                         # remote workers show their server in HOST
ao send --session <session> --message "..."
ao session park <session>
ao session wake <session>
ao session kill <session>             # the branch is kept on the host
ao session restore <session>
ao worker-host rm vm                  # forgets the host; its sessions keep running
```

- AO connects straight to the host's LAN address; no tunnel is needed. Pairing
  pins the host's identity, every call checks it, and pairing this computer's
  own daemon is refused.
- Compatible servers park and wake workers started from this computer.
  The server applies this computer's global auto-park setting and project
  override when a worker is placed or restored, and this computer shows the
  parked state. A parked worker still holds a fixed-limit slot.
- Each host has a state, checked about every 30 seconds: **connected**,
  **unreachable** (no answer, a different machine at that address, or the host
  no longer accepts this computer's credential), **needs update** (see below),
  or **needs sign-in** (GitHub or a coding agent is not signed in on the host). `ls` also shows how many live
  worker sessions the host runs, whoever started them.
- **Refresh** (`ao worker-host refresh [name]`, the Refresh and Refresh all
  buttons in Settings > Servers, or `POST /api/v1/worker-hosts/{name}/refresh`
  and `POST /api/v1/worker-hosts/refresh`) runs that check now: use it right
  after signing in on the server, fixing its network or updating it. Needs
  sign-in names each missing sign-in and the command to run on the server:
  `gh auth login` for GitHub, `claude auth login` for Claude Code, `codex login
  --device-auth` for Codex (one signed-in coding agent is enough). Codex can
  also be signed in from this computer, with no shell on the server:
  `ao worker-host sign-in vm --agent codex`, or **Sign in from here** on the
  Codex line in Settings > Servers. This computer starts Codex's own device
  sign-in on the server over the paired channel, shows its link and one-time
  code, and opens the link in this computer's browser; after you approve, the
  server re-checks Codex and leaves needs sign-in. The Codex login is created
  on the server and never crosses the network, and this computer's own Codex
  login is never sent (Codex refresh tokens rotate, so one login file must not
  be shared between machines). It signs in the server's own Codex login, the
  one `codex login` there would; a server whose default Codex account is a
  saved account needs that account signed in on the server. The routes are
  `POST /api/v1/worker-hosts/{name}/agents/codex/sign-in` and
  `GET`/`DELETE .../sign-in/{operationId}`, loopback-only like every
  `/worker-hosts` route. Refreshes
  running at once share one check, and one within 5 seconds of the last shows
  the state that check recorded. `ao worker-host check` is the older name.
- Each host keeps a worker limit (fixed at 3 by default), a retention period (default 30
  days) and an idle-notice period (default 2 hours). The worker limit is
  enforced in fixed mode: every live worker session on the host counts, whoever started it.
  When the host is full, a new worker or a restore there is refused with
  `WORKER_HOST_FULL`, naming each worker holding a slot with its age, idle time
  and whether it has a PR; it is never started on this computer instead. Two
  spawns racing for the last slot start one worker. Lowering the limit below
  the live count stops nothing; it only refuses new workers until enough end.
  The retention and idle-notice periods are enforced in later releases.
- Placement can name a pool of servers instead of one, globally or per project
  (`ao worker-host placement set pool vm big [--project <id>]`, or Settings >
  Servers and project settings). Each new worker goes to the pool server with
  the most headroom according to the ranking below. Equally loaded servers take turns. Servers
  that are unreachable, need sign-in or an update, or are at capacity are skipped, and
  the spawn result and the session say which server was chosen and why. When
  no pool server can take the worker the spawn is refused with
  `WORKER_HOST_POOL_UNAVAILABLE`, giving every server's reason. A server
  that fails before any worker can exist there (it cannot clone the
  project or take the rules, or refuses the session request with an answer
  that proves nothing started, such as a rejected credential or a workspace
  it rolled back) is skipped for the next one and is picked only as a last
  resort for the next two minutes. Any other failure, including no answer,
  a server error, or a request the server says is already starting, is
  reported rather than retried elsewhere, so a worker is never doubled. A
  retried request with the same client request id returns the worker the
  first attempt started, or goes back to the same server. A restore
  always goes back to the server that holds the worker.
  `ao spawn --worker-host pool` uses the project's pool, else the global pool,
  else every server.
- Hosts live in the AO database. The password is exchanged for a scoped
  credential kept in `worker-host-credentials.json` in the AO data directory
  with owner-only access; it is never in the database, an API response or a log
  line, and the password itself is not stored. A host holds one scoped
  credential at a time, so pairing it from another computer or account replaces
  this one and this computer then sees it as unreachable. Hosts paired with the
  earlier `worker-hosts.json` are carried over on the first start; pair one
  again at its LAN address if it was reached through an SSH tunnel.
- A remote worker is an ordinary session: `ao send`, `ao session ls`,
  `ao session kill` and `ao session restore` work on its id, which is unique
  across this computer and every host (the host's project is named
  `<host>-<project-id>`). Only workers this computer started on a host can be
  reached through it. While a host cannot be reached, its workers are listed as
  unreachable with their last known status.
- The first spawn for a project clones its `origin` repository on the host under
  `~/ao-projects`. The host needs its own Git credentials and a signed-in agent.
  A remote worker branches from `origin`: commits that exist only on this
  computer are not visible to it.
- AO clones the project's current `origin`, read from its checkout at spawn
  time, so `git remote set-url origin ...` takes effect without adding the
  project again. The host is set up with https credentials (`gh auth login`,
  then `gh auth setup-git`) and usually has no SSH key, so an SSH origin on
  GitHub, GitLab or Bitbucket (`git@github.com:owner/repo.git` or
  `ssh://git@github.com/owner/repo.git`) is cloned over https first, and over
  the SSH URL only if that fails (for a host with an SSH key but no https
  credentials). Any other origin is cloned as it is, so an SSH origin on
  another server needs an SSH key on the host. A failed clone names each URL
  tried with git's reason, with credentials removed, and a hint at the fix; it
  leaves no folder on the host and no project link, so the spawn can simply
  be retried. A plain user name in an https origin (Bitbucket's and Azure
  DevOps' clone URLs) is dropped; the host's credential helper logs in.
- Once a host has cloned a project, a changed `origin` is accepted when it is
  the same repository: the same URL over another transport, or on GitHub the
  same repository id (a rename or transfer; the host's clone still reaches it
  through GitHub's redirect). Any other origin is refused with
  `WORKER_HOST_PROJECT_MISMATCH`, naming both URLs: set origin back, or, once
  no worker of the project runs there, reset the host's copy from this
  computer (`ao worker-host project reset <host> --project <project>`, or
  **Reset project copy** in Settings → Servers; see
  [Reset a server's copy of a project](#reset-a-servers-copy-of-a-project)),
  and the next spawn clones the new origin.
- Before a remote spawn AO checks what would otherwise fail later, and refuses
  with its own code and nothing started: `WORKER_HOST_UNREACHABLE` (the host
  does not answer), `WORKER_HOST_NEEDS_SIGN_IN` (naming GitHub or a coding
  agent), `WORKER_HOST_NEEDS_UPDATE`, `WORKER_HOST_PROJECT_HAS_NO_REMOTE` (the
  project has no `origin`), `WORKER_HOST_ORIGIN_HAS_CREDENTIALS` (the `origin`
  URL carries a password or token, which AO never sends to a host), and `WORKER_HOST_BRANCH_NOT_PUSHED` (the start
  branch is not on `origin` or has commits `origin/<branch>` lacks, or an
  existing worker branch has commits on no `origin` branch; push it yourself,
  AO pushes nothing). A host last seen unreachable or signed
  out is checked again first. A refused spawn never runs on this computer; a
  spawn forced local (`--local` or `--worker-host local`) skips these checks.
- Reports the worker files with `ao report` are delivered, about every ten
  seconds, as a message to the project's newest live orchestrator on this
  computer. They wait while the project has no orchestrator or the host is
  unreachable.
- A host announces a worker-host protocol version, which changes only when
  the contract between this computer and its hosts changes, not with every
  release; version 2 added the project reset route. A host on a version this
  computer does not support, or on a release
  from before protocol versions, is marked "needs update": new workers and
  restores there are refused with `WORKER_HOST_NEEDS_UPDATE`, while workers
  already running there can still be listed, messaged and killed. A host on an
  older version can be updated from here (`ao worker-host update`), and is
  also given the command to run on it. A host on a newer version is
  given none, because installing this computer's release there would downgrade
  it: update AO on this computer instead.
- Remote workers do not appear in the desktop app, are not destroyed
  automatically, and are only placed on a host when named explicitly.
- The `/api/v1/worker-hosts` routes are served on this computer's loopback
  listener only. The decision is recorded in
  [ADR 0009](adr/0009-controller-and-worker-host.md).

### Add a saved Codex account to a server

```bash
ao worker-host account ls vm
ao worker-host account add vm --account Work
```

The list shows each Codex account's email, whether it is signed in, whether it
is the default, and remaining usage where available. For `add`, choose one of
this computer's saved Codex subscription accounts by name, email, or ID. The
server starts its own device sign-in and the terminal prints the link and
one-time code when ready. Approve as the selected account in your browser.
An existing saved account with that email is signed in again instead of
duplicated. The server's main login is managed with `ao worker-host sign-in`.

No Codex login or refresh token is sent. If the approved email differs, the
controller removes the newly added account and reports
`WORKER_HOST_ACCOUNT_MISMATCH` with both emails. Ctrl-C cancels a pending
sign-in; an expired code requires a new attempt. If the server cannot be reached
to cancel, its pending code still expires on the server. Usage is shared across
machines signed in to the same OpenAI account.

## Security and limits

- AO's unauthenticated listener stays on `127.0.0.1`. The opt-in remote
  endpoint requires a credential: a device's own token, the linked account's
  token, or the pairing password, which `ao remote devices revoke --all`
  rotates. **Only allow paired devices** under Settings → Remote hosts → This
  computer refuses the pairing password; a host then can no longer be added
  under Settings → Servers, but one added before keeps working.
  `--lan` is plain HTTP, so use only a trusted LAN/VPN and never expose its
  port publicly.
- AO sign-in gates desktop discovery, not the VM's direct pairing endpoint.
  Pairing on one device issues a separate 256-bit host credential that AO Cloud
  stores encrypted and shares only with the signed-in account's devices. The
  original VM password is not uploaded. AO Cloud and signed-in devices can use
  the scoped credential to reach the VM; removing a saved host from an account
  does not invalidate a credential already imported on another device until it
  syncs. Pairing the VM to another account rotates the scoped credential.
  Revoking all devices rotates the VM connection password and revokes the
  scoped credential, so re-pair the host with the account afterward. Every
  device signed in to the account holds the same scoped credential, so one of
  them cannot be revoked alone; sign it out of the account.
- Host-ID checks prevent connecting to the wrong host, but not an active
  network attacker or a copied AO data directory. Desktop credentials are stored
  in `~/.ao/remotes.json` (or `AO_DATA_DIR/remotes.json`) with owner-only
  access, encrypted with the OS keychain where one is available.
- Cloudflare terminates tunnel TLS and can see traffic. Quick tunnels have no
  uptime guarantee and change hostname on restart. The desktop's Settings →
  Remote hosts shows this as a warning on a host saved at a quick tunnel's
  address, and asks before it saves an `http://` address that is not on a
  private network or Tailscale.
- AO can edit host files; opening them in a client-side external editor needs
  a separate remote workspace connection.
