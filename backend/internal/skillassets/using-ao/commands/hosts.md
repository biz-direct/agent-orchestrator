# ao remote, ao login, ao hosts

Let the user's other devices reach this machine with no account, and pair them
with a one-time code.

This build ships with Orchestrator Cloud off. `login`, `hosts`, `--host` and
`session move --to` / `project move --to` then exit `1` with "Orchestrator Cloud
is off in this build" and point at **Settings → Remote hosts**. Do not suggest
signing in or adding a machine to an account; to operate another computer, the
user adds it in the desktop app under **Settings → Remote hosts → Add host**
with its address and a pairing code. The account rows below apply only when an
Orchestrator Cloud connection is configured (`ao remote --json` then has no
`"cloudOff": true`).

## Syntax

```
ao login [--no-qr]
ao logout
ao hosts
ao <task|session|project|send|orchestrator|pr|review|automation|search|artifact> ... --host NAME
ao <session|send|task|project|artifact> ... --host cloud [--org ORG]
ao remote [--show-password]
ao remote on [--tunnel]
ao remote on [--lan | --lan-only] [--label NAME] [--no-qr]   (Orchestrator Cloud configured)
ao remote off
ao remote pair
ao remote devices
ao remote devices revoke <ID> | --all
```

## Commands

| Command | What it does |
|---|---|
| `login` | With Orchestrator Cloud configured: print a sign-in link and a QR code, and wait up to 5 minutes for the user to sign in from any device. Then `hosts` and `--host` work. It does not add this machine to the account; `remote on` does. |
| `logout` | Forget this machine's sign-in. The machine stays on the account. |
| `hosts` | List the account's machines with `online` or `offline`. Needs `login` first. |
| `--host NAME` | Run the command on one of the account's machines, by name or ID from `hosts`. |
| `--host cloud` | Run the command on Orchestrator Cloud with the `login` sign-in: session `ls`, `get` (with `--transcript`), `history`, `wait`, `interrupt`, `answer` and `kill`; subagent `start` (with `--session`), `ls` and `wait`; `send` without `--steer`; task `start` (`--project` required, no `--base`), `status` and `wait`; project `ls` and `get`; artifact `ls` and `get`. Other actions fail with "not available on Orchestrator Cloud yet". `artifact add` runs only on this machine, with any `--host` it fails with "AO_SESSION_ID is required". `--org` picks the organization by ID, slug or name; the default is the one the desktop uses. |
| `remote` | Show whether remote access is on, this machine's host ID and addresses, and whether the address is fixed. `--show-password` also prints the pairing password. `--json` has `"cloudOff": true` when Orchestrator Cloud is off. |
| `remote on` | Open this machine's LAN listener with no account and print the host ID, the addresses it opened and a one-time pairing code. Starts no public tunnel: it stops one that runs beside the LAN listener, and refuses on a tunnel-only host until `remote off`. `--tunnel` instead serves it through a Cloudflare quick tunnel, with the listener bound only to loopback unless a LAN listener is already on (`--lan` opens one): Cloudflare can read its traffic, and the address changes on restart. Never run plain `remote on` on a VM with a public address: its LAN listener is plain HTTP on every interface. Safe to run again. With Orchestrator Cloud configured, it instead serves the machine through a tunnel and adds it to the account, signing in first when needed; `--lan-only` then skips the account and `--label` names the machine. |
| `remote off` | Turn off remote access. Sessions keep running. |
| `remote pair` | Print the address and a one-time pairing code. One device can use the code, within 10 minutes; it gets its own token. |
| `remote devices` | List what can reach this machine: devices with their own token, phones still on the pairing password, and the linked account's devices as one shared row. Its first line says whether only paired devices may connect (the pairing password refused); `--json` has `requireDeviceCredentials`. |
| `remote devices revoke` | Revoke one device by its ID, or with `--all` every device and the pairing password. With Orchestrator Cloud configured, a signed-in machine is added back to the account after `--all`. |

Releases before these commands name them `ao remote-host status`, `enable`,
`disable`, `link`, `pair` and `devices`, and have no `ao login` or `ao hosts`.
On a machine where `ao remote --help` fails, use those names; there
`remote-host link` also turns on tunnel-only access. Newer releases still accept
`ao remote-host` for now and print the new name.

## Rules

- Never write anywhere the `Pairing code:` line from `remote on`, `pair` or the
  installer, or a `Password:` line from an older release. Give a pairing code
  only to the user who asked to pair a device. `status` does not print the
  password; do not pass `--show-password`.
- With Orchestrator Cloud configured, the user must open the sign-in link
  themselves. Give them the link and the code it shows; never sign in for them.
  `login` and `remote on` then block until the sign-in finishes; without a
  terminal, run them in the background and read the log.
- Do not run `ao remote on` to read a host's address: with Orchestrator Cloud
  off it opens only the LAN listener, stops a tunnel that runs beside it, and
  refuses on a tunnel-only host. Use `ao remote` for the address and
  `ao remote pair` for a code.

## Set up a fresh VM over SSH

The VM needs Linux on x64 with glibc 2.34 or newer (for example Ubuntu 22.04 or
24.04), `curl`, `git`, `python3` and `tar`, outbound internet, and a non-root
user with `sudo`. No inbound ports.

1. Check the machine. Expect `x86_64`, glibc 2.34 or newer, the four tool paths,
   and `sudo ok`:

   ```bash
   ssh USER@HOST 'uname -m; getconf GNU_LIBC_VERSION; command -v curl git python3 tar; sudo -n true && echo sudo ok'
   ```

   Without `sudo ok`, `sudo` needs a password you cannot type. Give the user the
   step 2 command without `ssh USER@HOST` to run in their own SSH session, then
   continue at step 3.

2. Install Orchestrator and its service. The installer prints pairing details;
   do not repeat its `Pairing code:` line. `pipefail` makes a failed download
   exit non-zero:

   ```bash
   ssh USER@HOST 'set -o pipefail; sudo loginctl enable-linger "$(id -un)" && curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/main/scripts/install-worker-host.sh | bash -s -- -- --tunnel'
   ```

   `enable-linger` keeps the host running after this SSH command returns. This
   installs the latest release of this fork after checking its SHA-256.
   Never use upstream's `bootstrap-self-hosted.sh`: it installs upstream's build.

   `--tunnel` serves the VM through a Cloudflare quick tunnel: Cloudflare can
   read its traffic, and the address changes when the VM restarts. If the
   user's network does not allow it, or the user reaches the VM over a VPN,
   Tailscale or a trusted LAN, end it with `bash -s -- -- --lan` instead.

3. Give the user the VM's `Address:` line from the installer's output, or from
   `ssh USER@HOST '~/.local/bin/ao remote'`. Ask them to add the VM in the
   desktop app under **Settings → Remote hosts → Add host** with that address
   and a code. When they are ready for one, the user runs
   `ssh USER@HOST '~/.local/bin/ao remote pair'` themselves; a code works once,
   within 10 minutes.

4. With Orchestrator Cloud configured only: the installer at a terminal instead
   offers a sign-in that adds the VM to the user's account. Without a terminal,
   run `ssh USER@HOST 'nohup ~/.local/bin/ao remote on --no-qr > ~/.ao/link.log 2>&1 < /dev/null & sleep 5; cat ~/.ao/link.log'`,
   give the user the `https://…/device?user_code=…` link and its code, read the
   log again once they signed in (success is `Linked "<name>" to <email>.`),
   then remove it with `ssh USER@HOST 'rm -f ~/.ao/link.log'`.

5. Make the VM ready for work. Run each check over SSH and fix what it reports:
   - `~/.local/bin/ao agent ls --refresh` must show the user's coding agent
     `installed` and `authorized`. You cannot install or sign in to an agent for
     them: ask them to open **Settings → Agents** in the desktop app, select
     the VM, and install and sign in there.
   - `gh auth status` must show a signed-in account, for private clones and pull
     requests. Otherwise ask the user to run `gh auth login` and then
     `gh auth setup-git` in their own SSH session; never handle their token.
   - Add their repository on the VM with steps 3 to 5 of [setup.md](setup.md):
     run `git clone` on the VM and each `ao` command as
     `ssh USER@HOST '~/.local/bin/ao …'`.

Tell the user that the VM's projects appear in the desktop app's sidebar once
they add it under **Settings → Remote hosts**.

## If it does not show up

| Symptom | Fix |
|---|---|
| The code is refused | It was used, or more than 10 minutes passed. Run `ao remote pair` on the host for a new one. |
| Added but does not connect | The address changed: a quick tunnel gets a new one when the host restarts. Read it with `ao remote` on the host, then remove the host in **Settings → Remote hosts** and add it again. |
| `Orchestrator Cloud is off in this build` | Expected for `login`, `hosts` and `--host`. Pair the machine in **Settings → Remote hosts** instead. |
| With Orchestrator Cloud configured: not listed on the user's desktop | The Orchestrator window must be open and signed in to the same account. On the host, `ao remote` shows `Fixed address`. |

Full guide: [docs/self-hosted-remote.md](https://github.com/biz-direct/agent-orchestrator/blob/main/docs/self-hosted-remote.md).
