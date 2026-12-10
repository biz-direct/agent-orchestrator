# Self-hosted remote hosts (experimental)

Sessions stay on the machine that started them. Desktop and mobile are clients.
AO account sign-in is required for desktop remote hosts; Cloud sandbox execution is separate.

## Install on Ubuntu

On a fresh Ubuntu 24.04 x64 machine, SSH in as a non-root user with `sudo`:

```bash
ssh -i /path/to/private-key USER@HOST_ADDRESS
```

Run **one** command on the VM. Each installs AO, prerequisites, a persistent
user service, and a Cloudflare quick tunnel, then prints the connection details.

**Nightly users** (installs the newest published nightly without building from source):

```bash
bash -c 'set -o pipefail; sudo apt-get update && sudo apt-get install -y curl && curl -fsSL https://raw.githubusercontent.com/Untrivial-ai/agent-orchestrator/main/scripts/bootstrap-self-hosted.sh | bash -s -- --nightly'
```

Use a nightly desktop app with a nightly host. Updating your laptop alone does
not update the VM. Until stable includes account linking, use this command for
the pair-once, automatic-discovery flow below. Nightlies are experimental.

**Testing an unreleased branch** (builds from that branch): replace
`codex/your-pr-branch` with the branch name published on GitHub.

```bash
SOURCE_REF=codex/your-pr-branch bash -c 'set -o pipefail; sudo apt-get update && sudo apt-get install -y curl && curl -fsSL "https://raw.githubusercontent.com/Untrivial-ai/agent-orchestrator/${SOURCE_REF}/scripts/bootstrap-self-hosted.sh" | bash -s -- --source-ref "${SOURCE_REF}"'
```

**Stable users** (installs the latest published stable binary, not nightly):

```bash
bash -c 'set -o pipefail; sudo apt-get update && sudo apt-get install -y curl && curl -fsSL https://raw.githubusercontent.com/Untrivial-ai/agent-orchestrator/main/scripts/bootstrap-self-hosted.sh | bash'
```

For a trusted LAN/VPN instead, append `--lan` to the script arguments
(`bash -s -- --lan` for the release command). This uses plaintext HTTP; never
expose the port publicly. The VM must stay powered on.

Re-run the command to upgrade without deleting sessions. The installer uses
`~/.ao/host`; it does not copy agent or GitHub credentials from your laptop.

## Check and connect

On the VM, get the current address and password (keep it private):

```bash
~/.local/bin/ao remote-host status
```

If the HTTPS address is not ready, rerun the command after a few seconds.

For private Git clones, pushes, or PRs, authenticate on the VM as the AO user:

```bash
gh auth login
gh auth setup-git
gh auth status
```

Pairing does not copy GitHub credentials from your laptop.

1. On one laptop, turn on **Developer mode** in **Settings → General** and sign
   in to AO Cloud. In **Settings → Remote hosts**, add the VM's name, exact
   `Address:` and `Password:`. Alternatively, sign in on mobile under
   **Settings → Account** and pair it once under **Settings → Machines**.
2. Sign in to the same AO account on your other laptops and phones. Hosts,
   projects, and sessions load automatically; enable **Developer mode** on each
   desktop client. A running client may take up to 30 seconds to find a newly
   linked host.
3. Use **Projects +** to clone or import a project on the VM. In desktop
   **Settings → Harness**, select the VM to install/sign in to an agent there.

The host publishes a changed quick-tunnel address to AO Cloud automatically.
Desktop connections saved before account linking keep their original pairing
password and are not attributed to whichever account signs in next. Re-pair
only if you want to replace that local credential with an account-scoped one.

## Status and other hosts

On the host, use `~/.local/bin/ao status` for daemon status,
`systemctl --user status ao-self-hosted.service --no-pager` for the service,
or `journalctl --user -u ao-self-hosted.service -n 100 --no-pager` for logs.
Run `~/.local/bin/ao remote-host disable` to stop remote access.

For macOS or another service manager, use the
[lower-level installer](../scripts/setup-self-hosted.sh); pass `--nightly` to
select the nightly channel. On macOS it installs
a LaunchAgent that runs only while the user is logged in; for a container,
use `--install-only` and supervise `ao daemon` yourself. Windows is not a
native host. Projects still need their own build dependencies on the host.

Removing a saved connection on desktop/mobile does not stop the host or its
sessions.

## Run workers on a host from this computer (experimental, fork only)

The steps above move a whole project to the host. `ao worker-host` instead keeps
the orchestrator on this computer and runs only worker sessions on the host. It
is CLI-only and needs no AO Cloud account.

On the host, enable remote access and read the address and password with
`ao remote-host status`. Then, on this computer:

```sh
ao worker-host add vm --url http://<host-address>:3011 --password-stdin
ao worker-host spawn vm --project <project-id> --name "task" --prompt "..."
ao worker-host sessions vm
ao worker-host send vm <session> --message "..."
ao worker-host kill vm <session>      # the branch is kept on the host
ao worker-host restore vm <session>
ao worker-host rm vm                  # forgets the host; its sessions keep running
```

- The password is exchanged for a scoped credential stored in
  `worker-hosts.json` in the AO data directory with owner-only access; the
  password itself is not stored. A host holds one scoped credential at a time,
  so pairing it from another computer or account replaces this one.
- The first spawn for a project clones its `origin` repository on the host under
  `~/ao-projects`. The host needs its own Git credentials and a signed-in agent.
  A remote worker branches from `origin`: commits that exist only on this
  computer are not visible to it.
- Reports the worker files with `ao report` are delivered, about every ten
  seconds, as a message to the project's newest live orchestrator on this
  computer. They wait while the project has no orchestrator or the host is
  unreachable.
- Remote workers do not appear in the desktop app, are not destroyed
  automatically, and are only placed on a host when named explicitly.
- For a host whose listener is bound to loopback (`enable --tunnel-only`), forward
  it over SSH and pair with the forwarded address:
  `ssh -N -L 127.0.0.1:3911:127.0.0.1:3011 <host>`, then `--url http://127.0.0.1:3911`.

## Security and limits

- AO's unauthenticated listener stays on `127.0.0.1`. The opt-in remote
  endpoint requires a password; `--lan` is plain HTTP, so use only a trusted
  LAN/VPN and never expose its port publicly.
- AO sign-in gates desktop discovery, not the VM's direct pairing endpoint.
  Pairing on one device issues a separate 256-bit host credential that AO Cloud
  stores encrypted and shares only with the signed-in account's devices. The
  original VM password is not uploaded. AO Cloud and signed-in devices can use
  the scoped credential to reach the VM; removing a saved host from an account
  does not invalidate a credential already imported on another device until it
  syncs. Pairing the VM to another account rotates the scoped credential.
  Regenerating the VM connection password revokes the scoped credential, so
  re-pair the host with the account afterward.
- Host-ID checks prevent connecting to the wrong host, but not an active
  network attacker or a copied AO data directory. Desktop passwords are stored
  in `~/.ao/remotes.json` (or `AO_DATA_DIR/remotes.json`) with owner-only access.
- Cloudflare terminates tunnel TLS and can see traffic. Quick tunnels have no
  uptime guarantee and change hostname on restart.
- AO can edit host files; opening them in a client-side external editor needs
  a separate remote workspace connection.
