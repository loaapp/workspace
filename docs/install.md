# Installing the Workspace daemon on a machine

**Written 2026-11-12. Run on a Linux virtual machine under OrbStack with the tagged build
`v0.4.0`, and since on newer builds. It has not been run on a machine with other users,
or on a stock Ubuntu kernel.**

What the daemon is and how it keeps itself from a command is `docs/serve.md`. Why each
file is where it is and how that is proved is `docs/isolation-plan.md`.

## From a release

A release is made from a tag by `.github/workflows/release.yml` and is a **draft** until
someone publishes it. It holds one tarball per system, `workspace_<version>_<os>_<arch>.tar.gz`
for `linux_amd64`, `linux_arm64`, `darwin_arm64` and `darwin_amd64`, and `SHA256SUMS`. The
darwin binaries are signed with the Developer ID and notarized (a bare binary cannot be
stapled, so Gatekeeper finds the ticket online); the linux ones are not signed. `gh` and `curl` set no quarantine flag
on what they fetch. Replace `v0.10.0` and the system in what follows.

```
mkdir -p ~/Downloads/workspace-release && cd ~/Downloads/workspace-release
gh release download v0.10.0 --repo loaapp/workspace \
  --pattern 'workspace_*_darwin_arm64.tar.gz' --pattern SHA256SUMS
tar -xzf workspace_v0.10.0_darwin_arm64.tar.gz workspace_v0.10.0_darwin_arm64/install.sh
sh workspace_v0.10.0_darwin_arm64/install.sh workspace_v0.10.0_darwin_arm64.tar.gz
```

`install.sh` checks the tarball against `SHA256SUMS` beside it before it reads anything else
from it, and refuses a tarball for another system. The checksum guards against a damaged or
mixed-up download, not against a release someone with write access to the repository made
hostile. A draft release is not visible to a person who cannot write to the repository.

**On a Mac** it installs for you, under your home, with no `sudo`, and does not start the
daemon:

| What | Where |
|---|---|
| the binary | `~/.local/bin/workspace` (your own, so no root is asked; `/usr/local/bin` would be root's, and the daemon is not) |
| the LaunchAgent | `~/Library/LaunchAgents/run.loa.workspace.plist`, from `deploy/run.loa.workspace.plist` with your home written in |
| the configuration | `~/Library/Application Support/run.loa.workspace/config/workspace.yaml`, an example from `deploy/workspace.macos.yaml`, only if none is there |
| the daemon's data | `~/Library/Application Support/run.loa.workspace/data` |
| the log | `~/Library/Logs/Workspace/workspace.log` and `workspace.err.log` |

The configuration is in a directory of its own so that no command can read what is kept
beside it (the daemon warns at its start when it is not). Then:

1. Edit the configuration: `root` is your repository's directory, cloned first.
2. `workspace token new --config <the configuration>`: printed once; keep it where the
   session's client keeps its configuration.
3. Only if the workspace is to fetch or push: `workspace secret set git --from-file -
   --config <the configuration>` (`docs/decisions/git-credential.md` first). The secret is
   in the login keychain.
4. `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/run.loa.workspace.plist`, and
   read `~/Library/Logs/Workspace/workspace.err.log`: the start's proofs as at a first start
   (§7). The daemon runs in your login session and stops when you log out.

An upgrade is the same download and `install.sh` (the configuration is kept), then
`launchctl kickstart -k gui/$(id -u)/run.loa.workspace`, and a new session in each client
(§10a). `launchctl bootout gui/$(id -u)/run.loa.workspace` stops it and keeps it from
starting again. A browser's download carries a quarantine flag; the installer clears it, after the
checksum, if it finds one.

**On Linux** `install.sh` verifies the tarball and unpacks it beside it, then prints the
steps below and does none of them. A user, a unit and directories under `/etc` and `/var`
are root's work, they depend on where the workspace is, and a script run twice does not
undo them; so they are done by hand. In place of §2's build,
`install -m 0755 -o root -g root <unpacked>/workspace /usr/local/bin/workspace`; the unit
and an example configuration are in the unpacked directory too (§5, §7). The rest is §3 to
§10 as written.

What a release does not yet have: a Windows build, and a way to fetch it
without GitHub.

## 1. What the machine needs

- Linux with systemd.
- `git` and `bash`.
- `bubblewrap` 0.8 or later (`bwrap --version`), and unprivileged user namespaces
  allowed (`sysctl kernel.unprivileged_userns_clone` is 1 where the sysctl exists; on
  Ubuntu 24.04 and later an AppArmor profile must allow `bwrap` to make them). The
  daemon proves this at its start and does not start without it.
- SSH from the Mac, as a user who may reach the daemon's port or socket.

## 2. The binary

Built on the Mac from a tag, for the machine's architecture, with no cgo:

```
git checkout v0.4.0
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build \
  -ldflags "-X main.version=v0.4.0 -X main.commit=$(git rev-parse --short HEAD) -X main.date=$(date -u +%F)" \
  -o workspace ./cmd/workspace
scp workspace <machine>:/tmp/workspace
```

On the machine, as root: `install -m 0755 -o root -g root /tmp/workspace
/usr/local/bin/workspace`. The daemon's user cannot change what it runs.

## 3. The user and the directories

As root:

```
useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin workspace
install -d -m 0750 -o root -g workspace /etc/workspace
install -d -m 0755 -o root -g root /srv/workspace
install -d -m 0750 -o workspace -g workspace /srv/workspace/app
install -d -m 0700 -o workspace -g workspace /var/lib/workspace
```

The daemon's user has no home: it needs none, and a home is one more place to keep from
a command. `/var/lib/workspace` is made here, before the token, which is written into
it; the unit then takes it as its state directory. `/run/workspace` is made by the
unit.

## 4. The repository

As the `workspace` user, clone the repository the agent is to work on into the
workspace's directory. The daemon holds no credential: clone over a way that needs none
to stay on the machine (a public URL, or a deploy key you remove afterwards), and push
from elsewhere.

```
sudo -u workspace git clone <url> /srv/workspace/app
```

## 5. The configuration

Copy `deploy/workspace.yaml` to `/etc/workspace/workspace.yaml` (`0640 root:workspace`)
and edit it: `root`, `author`, and `allow` for the hosts a build needs (a package
registry). Keep it in a directory of its own, as `/etc/workspace` is: the daemon makes
that directory empty to every command, so that a copy you leave beside it is not read
either. In a directory that holds other directories it cannot, and it says so at its
start. On a machine with other users, set `listen` to the socket and `hide` to their
homes.

## 6a. The repository's credential (only if the workspace is to fetch or push)

Leave this out and the agent commits and the owner pushes: neither `git_fetch` nor
`git_push` is listed. `docs/decisions/git-credential.md` says what a credential on a
machine means; read it first. **Never on a machine where another user can become
root** (§9). **The first real credential is for a throwaway repository, and for nothing else.**
The recommended form is a fine-grained personal access token
for the one repository:

1. On GitHub: Settings, Developer settings, Personal access tokens, Fine-grained
   tokens, Generate new token. (For a repository an organisation owns, choose the
   organisation as the resource owner.)
2. **Repository access:** "Only select repositories", and the one repository.
   **Permissions:** Repository permissions, Contents: Read and write, and nothing else
   (GitHub adds Metadata: Read-only by itself). Set an **expiration**.
3. As root, make the directory the secrets are kept in (`/etc/workspace` is not the
   daemon's to write): `install -d -m 0700 -o workspace -g workspace
   /etc/workspace/secrets`. Then, as the daemon's user, set the token. It is read from a file or from standard input,
   never from an argument, and nothing prints it:
   ```
   sudo -u workspace /usr/local/bin/workspace secret set git --from-file - --config /etc/workspace/workspace.yaml
   ```
   paste the token, press Enter, then Ctrl-D. (Or `--from-file <path>`, for a file that
   holds it on one line; remove that file afterwards.) The command writes the token to
   `/etc/workspace/secrets/git` (`0600`), whole or not at all. Where the directory is
   the daemon's user's to make (the macOS default), the command makes it, `0700`.
4. In `/etc/workspace/workspace.yaml`:
   ```yaml
   git:
     remote: https://github.com/<owner>/<repository>.git
     credential: git     # the secret set in step 3
     push: branch        # leave out to fetch only
   ```
5. `systemctl restart workspace` and read the log. A secret whose owner or mode is wrong
   stops the start and says the command that puts it right. A named secret that is not
   set does not stop it: `git_push` is not listed, only what the remote gives anyone is
   fetched, and the log says the command that sets it. A new token later is step 3
   again; the daemon reads the secret at each operation, so a secret that was set at the
   start needs no restart.

On macOS the default is the login keychain (`secrets.source: keychain`, service
`run.loa.workspace`), and step 3 is the same command without the directory: it prints
`secret git is set in the login keychain under service run.loa.workspace`. The daemon, a
LaunchAgent of the same user, reads it from there. The first read by a binary that did not
write the item may make the keychain ask whether to allow it (it was slow to return in a
trial; whether a dialog showed was not seen): choose Always Allow, and start the
daemon once by hand as that user after setting the secret. To keep files instead, write
`secrets: {source: file}` in the configuration; the directory is then
`~/Library/Application Support/run.loa.workspace/secrets`, and everything above applies.

`git.credential_file: <path>` is the other way: the token on one line in a file you
keep yourself (`install -m 0600 -o workspace -g workspace /dev/stdin <path>`, paste,
Ctrl-D), under the same rules of owner and mode. Name one of the two, not both.

## 6. The token

```
sudo -u workspace /usr/local/bin/workspace token new --config /etc/workspace/workspace.yaml
```

It prints the token once. Carry it to the Mac and keep it where the session's client
keeps its configuration; it is not on the machine after this, only its hash is. A lost
token is replaced by running the command again and restarting the daemon.

## 7. The unit

```
install -m 0644 deploy/workspace.service /etc/systemd/system/workspace.service
systemctl daemon-reload
systemctl enable --now workspace
journalctl -u workspace -n 50
```

The log must show each attempt of the start's proof as `refused=true`, then "the
confinement holds", then `serving`. If the daemon does not start, the log's last line
says why: a confinement that is not available, or an attempt that succeeded and which.

On Linux a command can create files such as an editor's tasks, a CI workflow or a
shell's start-up file in the workspace's tree (the confinement closes them only where
they already exist when a command starts), and the same for a repository of its own
(`git init` or `git clone` inside the tree). The engine never commits or pushes them, and
its refusal names them. Nothing moves them: they stay in the tree, and later commands
cannot change them, so you remove them yourself (or commit them yourself, if they are
meant). Until you do, do not open the tree in an editor that runs tasks, or source its
files. On macOS the write is refused.

Under the unit the daemon is not the machine's first process, and what its commands
leave behind is given to systemd, which reaps it. In a container, where the daemon is
the first process, it reaps those itself (`docs/serve.md`, "As a machine's first
process").

The unit does not set `ProtectKernelTunables`: its mounts over parts of `/proc` make the
kernel refuse the `/proc` that bubblewrap mounts for each command, and the daemon does not
start ("Can't mount proc on /newroot/proc"; found by the Linux walk on Ubuntu 24.04 on
2026-11-16). Do not add it back.

Edit the unit's `ReadWritePaths` if the workspace is not under `/srv/workspace`, and
its `MemoryMax`, `TasksMax` and `CPUQuota` for the machine.

## 8. Reaching it from the Mac

```
ssh -N -L 7443:127.0.0.1:7443 <machine>            # a loopback port
ssh -N -L 7443:/run/workspace/mcp.sock <machine>   # a socket
```

For the socket, the SSH user must be in the `workspace` group (`usermod -aG workspace
<user>`), and nobody else is. The endpoint on the Mac is `http://127.0.0.1:7443/` either
way, with the header `Authorization: Bearer <token>`.

**How long a call may take, and the client's own clock.** The daemon answers a call
that waits within `call_bound` (default 90 seconds); a command still running then goes
on as a process, and the answer says how to wait for it. The default sits under two
minutes because of what a client does. Claude Code (measured with 2.1.311) has, by its
own documentation:

- `CLAUDE_CODE_MCP_AUTO_BACKGROUND_MS`, default 120000: an MCP tool call in the main
  conversation that has not answered after that long is moved into a background task of
  the client's. The call is not abandoned; its result arrives later as a notification,
  out of turn. Set to 0, the client waits. In print mode (`claude -p`) calls are not
  moved: a call of 150 seconds to a daemon with a longer bound completed in the call.
- A limit on how long one tool call may take: `MCP_TOOL_TIMEOUT`, or `timeout` (in
  milliseconds) in the server's entry of `.mcp.json`. By default it is far longer than
  any bound here.

So with the default bound the daemon's own answer reaches the model first, in the
call. `call_bound` is the workspace's owner's to change (1s to 10m): an owner whose
client waits longer, or who has turned the client's backgrounding off, may raise it and
have more commands answer whole.

## 9. Proving it, before any session uses it

1. **The start's attempts.** `journalctl -u workspace` as in §7.
2. **The checker**, from the Mac, through the tunnel, with the token in a file:
   ```
   workspace conformance --endpoint http://127.0.0.1:7443/ --token-file ~/.workspace-token --commit
   ```
   Fourteen checks pass, none is skipped, and the report says what is not offered: nine
   tools, checks, dropped output (receipts are kept since 2026-11-13). `--commit` leaves two commits in the
   repository; leave it out on a repository where that is not wanted, and one check is
   then skipped, saying so.
3. **Without the token.** `curl -s -o /dev/null -w '%{http_code}\n'
   http://127.0.0.1:7443/` prints 401.
4. **On a machine with other users**, as root: `deploy/prove-users.sh <other user> …`.
   It tries, as each of them: read `/var/lib/workspace/token.sha256`; list
   `/var/lib/workspace`; read the configuration; read and write in the workspace;
   connect to the socket (or, on a loopback port, call without the token and be
   answered 401). And as the `workspace` user against each of them: list their home;
   read a file in it; signal a process of theirs; read its environment. Each attempt is
   first made as root, where it must succeed, and the script exits 1 if any succeeds as
   the user it should fail for. It changes nothing. **It tries first whether each user
   can become root** (`sudo` with no password, or a group such as `docker`): one who can
   is kept from nothing, and is a failure. The owner's own login user can, and should;
   name it with `OWNER=<user>` and the script says so and does not count it:
   ```
   sudo OWNER=<the owner's login user> deploy/prove-users.sh <the owner's login user>
   ```
   A pass ends with the line `every attempt was refused` and exit 0.

## 10a. Upgrading

Install the new binary as in §2 (keep the old one beside it under its version's name,
so that going back is one `install`), and `systemctl restart workspace`. Read the
start's proofs as at a first start. When the tools the daemon lists differ from the last
start's, the start's log says so as a warning that names them, as `added`, `removed` and
`changed`, so that what a client must reconnect for is read there.

**Then reconnect every client.** The daemon keeps no session, so a client that was
connected before the restart does not learn that the server is another one: it keeps
the list of tools and the descriptions it had, and a client that checks results
strictly rejects a result whose shape it does not hold, before the model sees it
(`docs/notes/restart-under-a-client.md`; this happened at the first upgrade). A daemon
after v0.6.0 publishes its result schemas open, so a client connected to one takes a
result that gains a field at a later upgrade; it still holds the old descriptions and
does not know the new tools. In Claude
Code, **start the session again**. Reconnecting the server in a running session
(`/mcp`, the server, reconnect) brought the new tools and shapes at the first upgrade
and left that session with the old descriptions of the tools it already had
(`docs/notes/second-sessions-report.md`). A session started after the upgrade needs
nothing.

## 10. Stopping, and starting again

`systemctl stop workspace` tells the daemon, which takes no new call, lets the calls it
holds answer, and ends the workspace's processes, waiting for each to end: 20 seconds at
most, inside the unit's `TimeoutStopSec=30`. A process that was running when a
daemon died without stopping is marked lost at the next start, with the reason.

A program a command starts that detaches itself (one that calls `setsid`, as
daemonising programs and some development servers do) leaves the command's process
group, by which the engine ends a command. Under bubblewrap it ends with the command, in
the command's PID namespace. Elsewhere the engine finds it by a marker in its
environment and ends it at the command's end: on Linux with no confinement it is found
unless it cleared the marker; on macOS the engine finds a detached process only when its
program is not one of the system's own, so a detached `/bin/bash` or the system's
`python3` can outlive the workspace (`docs/embedders.md`, "Closing an engine"). Under systemd on Linux the unit's
`KillMode=control-group` ends anything of the daemon's left when it stops.

## What `allow` opens, with the npm registry as the example

The daemon's default is `allow: []`: a command reaches no host outside the machine. On
the example machine the configuration says:

```yaml
allow: [registry.npmjs.org]
```

That one line means, and a workspace's owner should know they are saying yes to it:

- **Any command can fetch any package from that registry**, and anything a package's
  own install scripts fetch from it. `npm install` runs those scripts (`preinstall`,
  `install`, `postinstall`), which are programs a stranger wrote. They run **inside
  the confinement**, as every command does: they can read and change the workspace's
  files and nothing else of the machine, they reach that one host and no other, and
  they hold no credential. That is what a Node project needs, and it is what the
  confinement is for.
- **A command can also send to that host**: a request carries whatever the command puts
  in it. With a public registry and no credential in the workspace, what could leave is
  the workspace's own files, in a request to a host that does not take uploads without
  an account. An owner whose workspace holds something that must not leave should weigh
  that for every host they allow.
- **It does not open** a package's other sources. A dependency fetched from
  `github.com`, a binary downloaded at install from a release page, the headers
  `node-gyp` fetches from `nodejs.org`: each is another host, refused until it is
  allowed, and the refusal is what a command sees (`CONNECT tunnel failed, response
  403`). Widen `allow` when a project is seen to need it, not in advance.
- What was tried on this machine after the change, from inside a command: `npm view
  react version` answered; `curl https://example.com` was refused with 403; `npm
  install left-pad` in the command's temporary directory installed it.

**What the daemon's log says of it.** On `v0.6.0`, nothing: the proxy kept no record
of what a command fetched or was refused. From the tag after it, one line for each
connection: the host, the port and whether it was allowed, and never a path, a header
or a body (`docs/serve.md`, "The record"). `deploy/session-report.sh` counts them by
host, so an owner can see what a project reached and which hosts it wanted and was
refused.

This is this machine's configuration. **The default stays no toolchain and no host.**
