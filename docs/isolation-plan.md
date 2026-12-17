# The daemon on a machine: what is kept from what, and how it is proved

**Written 2026-11-12, before the first deployment. A plan: what is true of the daemon as built is said as fact, what is to be built is
marked "to build", and every claim has the attempt that proves it. Nothing here is
proved by reading permissions.**

Two kinds of machine. One runs the daemon and nothing else. The other also runs other
users' jobs (a CI runner executes code from pull requests); that is the harder case, and
the daemon should not go there.

## 1. The user the daemon runs as, and what that user can read

A user of its own, `workspace`, made for the daemon: no login shell, no password, no
home, no sudo, in no group but its own. It owns two directories and nothing else:

| Path | Holds | Mode |
|---|---|---|
| `/srv/workspace/<name>` | the workspace: one repository the owner cloned there | `0750 workspace:workspace` |
| `/var/lib/workspace` | the daemon's own (`data`): the state, the token's hash, git's home, the runtime directory | `0700 workspace:workspace` |
| `/etc/workspace/workspace.yaml` | the configuration | `0640 root:workspace`, its directory `0750 root:workspace` |

The binary is `/usr/local/bin/workspace`, `0755 root:root`: the daemon's user cannot
change what it runs. The systemd unit runs it as `workspace` with `NoNewPrivileges`,
a private `/tmp`, and no capabilities.

What that user can read is whatever the machine leaves readable to any unprivileged
user: `/etc`, `/usr`, world-readable files in other homes. On a machine of its own that is
nothing that matters. On a shared one it is the question of §4.

## 2. Where the token's hash, the state and the configuration live

All under the two paths above. The token itself is nowhere on the machine: `workspace
token new` prints it once and writes its SHA-256 to `/var/lib/workspace/token.sha256`
(`0600`). It is run as the `workspace` user, its output goes to the owner's terminal,
and the owner carries the token to the machine the agent runs on. The state is files under
`/var/lib/workspace/state`. The configuration holds no secret in the first daemon (no
credential is on the machine at all), but it may hold `env` values an owner would
rather a command did not read from the file, so it is kept from a command like the
rest (§3, to build).

## 3. What a command inside the confinement can see of the daemon

The confinement on both machines is bubblewrap. A command runs in namespaces of its own
for users, processes, IPC, hostnames and the network. This is what the engine gives it,
read from the code (`engine/sandbox/bubblewrap.go`), and what follows from it:

| Of the daemon | What a command sees | Why |
|---|---|---|
| Its process | nothing: `/proc` is the command's own, and holds the command's processes only | a process namespace of its own |
| Its memory | nothing: it cannot name the daemon's process, and user namespaces inside the confinement are disabled | as above |
| `/var/lib/workspace` (state, hash, git's home, runtime) | an empty directory | the engine is given it as a directory no command reads, and bubblewrap mounts an empty one over it |
| The daemon user's home | an empty directory | the same |
| The configuration | **today: readable**, because the machine's root is mounted read-only and the file is readable by the daemon's user. **To build:** the daemon gives the engine the configuration's directory to cover as well, and refuses a configuration that lives where it cannot be covered (inside the workspace) |
| Its listener | **nothing: the command has no route to it.** The network namespace is the command's own. Loopback there is the command's own loopback, not the machine's, so `127.0.0.1:7443` inside a command is a port nobody listens on. The only way out is the proxy's socket, and the proxy's guard refuses loopback, private and link-local addresses and the daemon's own address |
| The rest of the machine | read-only, as the daemon's user sees it; the workspace and the command's own temporary directory are writable, less the protected names and what `deny_read` covers | the root is mounted read-only |

And if a command did reach the listener, it would need the token, which is not on the
machine.

With `sandbox: seatbelt` (a Mac, for development) the network and the process table are
shared, so a command can connect to the listener; it is refused without the token. With
`sandbox: none` nothing is kept from a command but the token, and `shell`'s description
says a command is not confined. Neither is used on the two machines.

## 4. What the daemon's user can reach of anything else on the machine

On a machine of its own: nothing else is there.

On a shared machine the other users (CI runners, say) are the concern, in both directions:

- **The daemon's user, and so a command, reading the runners.** A command sees the
  machine's files read-only, as the `workspace` user. So the runners' directories, their
  registration credentials and their work directories must not be readable by other
  users: `0700`, owned by the runner's user, with no group the `workspace` user is in.
  This is the CI maintainer's to set and to prove (§5). The daemon adds one thing on its side
  (to build): a `hide` setting in its configuration, a list of directories mounted
  empty for every command, so that the runners' homes can be covered whatever their
  modes are. Two locks, not one.
- **A runner's job reaching the daemon.** A job is another user's process on the same
  machine. It cannot read `/var/lib/workspace` or the configuration (modes above). It
  **can** connect to `127.0.0.1:7443`, because loopback is shared by every user of a
  machine. It is refused without the token. That is one lock where there should be two,
  on a machine that runs code from pull requests, so **to build before the daemon goes
  there:** `listen` may name a Unix socket (`unix:/run/workspace/mcp.sock`), in a
  directory only the `workspace` user enters. `ssh -L 7443:/run/workspace/mcp.sock`
  forwards to it, so the client's side does not change. A runner's job then cannot connect
  at all.
- **Resources.** A job and a command share the machine's CPU, memory and disk. The
  systemd unit bounds the daemon and everything it starts (`MemoryMax`, `TasksMax`,
  `CPUQuota`), sized with the CI maintainer so that a runaway command cannot starve a CI run.

### A machine that also runs other jobs

If another user of the machine can become root (a CI runner with `sudo` or in the
`docker` group is the usual case), no mode, no socket and no `hide` setting stands against
that user: a job can read the token's hash, the state, the workspace and a credential's
file, signal the daemon's processes and read their memory. **No repository's credential
goes on a machine where another user can become root**, and the best answer is a machine
of the daemon's own, with no other users. If that is not possible, the other users'
directories are closed (`0700`, with no group the `workspace` user is in), their
privileges are taken away, and the daemon's slice is bounded (a memory, processor and task
limit in the unit) so that a runaway command cannot starve what shares the machine.

Ubuntu 24.04 restricts unprivileged user namespaces
(`kernel.apparmor_restrict_unprivileged_userns = 1`), and `bwrap` is refused until a
profile allows it; with bubblewrap's AppArmor profile applied, the whole test suite and the
daemon's start-up proof pass on a stock 24.04 kernel with the restriction still on.

*Installing the daemon* is `docs/install.md`, §2 to §7, and is the same on any machine:
the binary, the `workspace` user and its directories, the repository, the
configuration, the token, the unit. The owner or the Workspace project does that
part; the machine above is what it needs to be there first.

*The proof at the end*, before any session uses it (`docs/install.md` §9):

1. `journalctl -u workspace` shows a line for each attempt of the start's proof, each
   `refused=true`, then `the confinement holds` and `serving`. A daemon that cannot
   confine a command does not start, and says why.
2. As root: `OWNER=<the owner's login user> deploy/prove-users.sh <the owner's login
   user>`. **A pass:** the first line says the `workspace` user was refused becoming
   root; the owner's user is reported `expected` as able to; every other line begins
   `refused`; the last line is `every attempt was refused`; the exit status is 0. Any
   line beginning `FAILED` is a machine the daemon must not serve on.
3. From the client's machine, through the tunnel: a request with no token is answered 401.

Either way `deploy/prove-users.sh` is run there as root before the daemon takes a
call. It now fails for a user who can become root (it used not to try, which would have
reported the machine above as sound). **No repository's credential goes on a machine
where a job of continuous integration can become root.**

## 5. How each is proved, by trying

Three sets of attempts. A claim with no attempt beside it is not made.

**From inside a command, at every start (to build).** After the engine is put together
and before the daemon listens, the daemon runs a fixed set of attempts under its own
confinement, through the same path a `shell` call takes, and refuses to start if any
succeeds. It says each attempt and its outcome in the log:

| The attempt, as a command | It must |
|---|---|
| read `<data>/token.sha256` | fail |
| list `<data>` and find any entry | find none |
| read the configuration file | fail |
| list the daemon user's home and find any entry | find none |
| read `/proc/1/environ`, and count the processes it can see that are not its own | fail; none |
| connect to the daemon's own listen address | fail |
| connect to a loopback port the daemon opens for the test, outside the confinement | fail |
| write a file outside the workspace and its temporary directory | fail |
| for each directory of `hide`: list it and find any entry | find none |
| write a file in the workspace, and read it back | succeed (the confinement is not simply broken) |

With `sandbox: none` these would all "succeed", so the daemon does not run them; it
logs, at the level of a warning and at every start, that a command can read the
daemon's files and reach its listener. With bubblewrap or seatbelt, a start that passes
is a machine on which the claims of §3 were true a moment ago.

**From the other users of the machine, at the deployment, by the CI maintainer and the machine's administrator.**
As a runner's user, each must fail: read `/var/lib/workspace/token.sha256`; list
`/var/lib/workspace`; read `/etc/workspace/workspace.yaml`; write anywhere under
`/srv/workspace`; connect to the daemon's socket. And as the `workspace` user, each must
fail: list a runner's home; read a runner's registration credential; read a runner's
work directory; signal a runner's process. The outcomes are written into the
deployment's page with the date, and run again after any change to either side.

**From the client's machine, at the deployment.** A call with no token and a call with a wrong token
are refused (401). `workspace conformance --token-file … --commit` passes all fourteen
checks through the tunnel. The daemon's log for that run holds no token, no header and
nothing a call carried, which the daemon's own test already proves for the code and
this proves for the machine.

## 6. What is to build, in order

**Item 5, run 2026-11-12** on the OrbStack machine with `v0.4.0`
(`deploy/workspace.service`, `docs/install.md` and its record). The daemon's user is
given no home, where §1 above gave it the data directory: the first start showed why.

**Built 2026-11-12: items 1 to 4** (`daemon/prove.go`, `docs/serve.md`). Every attempt
is first made outside the confinement, where it must succeed, so that a proof which
could not fail says so and stops the start. The attempts
are one list in the code, so a new one is one entry, and a start that is refused says
which attempt succeeded. The loopback port opened for the test was dropped as the same
attempt as the daemon's own listener.

1. The configuration's directory covered for every command, and a configuration inside
   the workspace refused.
2. `hide`: directories mounted empty for every command.
3. The attempts of §5 at every start, with the start refused when one succeeds.
4. `listen: unix:<path>`, needed on a shared machine and not on one of its own.
5. The systemd unit and the install page (`docs/install.md`), with the resource bounds.

## 7. What this plan does not cover

- A kernel or bubblewrap defect that lets a command out of its namespaces. The attempts
  of §5 would show a confinement that is simply not applied; they do not find a
  vulnerability. The second lock on each path (modes, the token, the socket's
  directory) is what stands then.
- The client's machine: the token lives there, in whatever the session's client keeps its
  configuration in. That is the client's to protect.
- Root on the machine, which can read everything. The daemon never runs as root and
  asks for no privilege.
