# `workspace serve`: the daemon as it is built

**Written 2026-11-12. This page says
what the daemon is and how it keeps itself from the commands it runs. How to install it
on a machine and reach it is `docs/install.md`.**

`workspace serve --config <file>` serves one workspace: one directory holding one git
repository, one engine over it, the contract's tools that its configuration turns on (`contract/`
defines them), and the MCP binding behind a check of the caller's token. The code is `daemon/`; the
commands are `cli/serve.go`.

## The configuration

A YAML file, read strictly: a key the daemon does not know is an error, and every fault
is said, each naming its setting.

```yaml
platform:                      # unset (a machine a person owns), agentcore or container (see "Platform agentcore", "Platform container")
idle_grace:                    # platform agentcore only: how long /ping says HealthyBusy after a tool call (default 2m; negative: none)
setup:                         # unset (the workspace is there), or first_call: the root is empty and the embedder's first call places it (see "Setup at first use")
root: /srv/work/app            # the workspace: a directory holding one repository
data: /var/lib/workspace       # the daemon's own; never inside root, nor root inside it
listen: 127.0.0.1:7443         # a loopback address, or a Unix socket: unix:/run/workspace/mcp.sock
sandbox: bubblewrap            # bubblewrap, seatbelt or none: said, never guessed
author:                        # not with setup: first_call, whose spec supplies it
  name: Workspace
  email: workspace@example.test
allow: []                      # hosts a confined command may reach, through the proxy
env: {}                        # variables every command is given
deny_read: []                  # patterns of paths no tool and no command reads, and no commit or push carries
protect: []                    # names no tool and no confined command writes, beside the engine's own
hide: []                       # directories that are empty to every command, whatever their permissions
held_commands: run             # run or refuse: what becomes of a command the engine would hold for approval
snapshots:                     # of the repository's files, before and after every command
  off: false                   # true: none are taken, and the tools say a command cannot be put back
  guard: 2s                    # how long one may take before it is given up
  when_none: run               # run or refuse: a command, or a change with a check, that can have no snapshot
  ignored: false               # true: hold what git ignores too (the first one then costs)
git:                           # the gated git tools; without it neither is listed. Not with setup: first_call, whose spec supplies it
  remote: https://github.com/acme/app.git   # the one remote they talk to: https, no user in it
  credential: git              # the name of a secret set with `workspace secret set git`
  # credential_file: /etc/workspace/git-credential   # or: a token on one line in a file you keep; not both
  push: branch                 # branch or none (the default): whether git_push is listed
  # caller_credential: true    # or: no credential of the daemon's own; each call to git_fetch or git_push brings one. Not with credential or credential_file
  # caller_credential_max_life: 2h   # with it: the furthest off a credential's end may be when it is sent (1m to 24h)
secrets:
  source: file                 # file or keychain. The default is keychain on macOS (a build with cgo), file elsewhere
  dir: /etc/workspace/secrets  # with `file`: where `workspace secret set` keeps them (the default on Linux;
                               # on macOS ~/Library/Application Support/run.loa.workspace/secrets). Not with keychain
allowed_hosts: [localhost, 127.0.0.1, "::1"]  # platform container only: the host names a request may carry (the default shown)
token_header: X-Workspace-Token  # optional: a header that may carry the raw token, beside Authorization (see "The token")
call_bound: 90s                # how long a call that waits may take (under a client's two minutes: docs/install.md §8)
shell:
  kill_after: 0s               # 0: a command is not killed for running long
  max_timeout: 600s            # the longest timeout a caller may name
  # caller_env: true           # a call to shell may bring environment values for that call alone (not with sandbox: none)
path: /usr/local/bin:/usr/bin:/bin
```

On a Mac, the installer (`docs/install.md`, "From a release") puts the configuration at
`~/Library/Application Support/run.loa.workspace/config/workspace.yaml`, the data at
`~/Library/Application Support/run.loa.workspace/data` and, with `secrets.source: file`, the
secrets at `.../run.loa.workspace/secrets`; the logs are in `~/Library/Logs/Workspace/`. The
data path is bounded: the daemon keeps its sockets under it, and a Unix socket's path holds
at most 103 characters, so `data` may be at most 73. A launchd job's `PATH` is minimal, so
the example configuration's `path` names `/opt/homebrew/bin` and `/usr/local/bin`.

The confinement is probed when the daemon starts. One that is asked for and is not
available stops the daemon there, with the reason, and never leaves a shell that turns
out not to be confined.

## Paths the owner hides

`deny_read` (and the built-in patterns `.env*`, `*.pem`, `*.key`, `id_*`) hides a path from
every tool and every command. It is also never carried by git: a `git_commit` that would add,
change or delete one is refused (`auth.forbidden.write`, as a protected path is), the
engine's checkpoint leaves it out and counts it (`left_out_hidden`), and a `git_push` of a commit that
adds, changes or deletes one is refused and sends nothing. A hidden file already tracked and
unchanged in what is sent is no finding. **A hidden path is never named**, not in a refusal, not in
a save's answer, not in `git_status` or `git_diff` (which count what they leave out), and never its
content: it is a count, so that whoever reads it knows a person has to act.

## A command the engine would hold for a person

The engine holds some commands for a person's approval, whatever the configuration
says: a recursive `rm` outside build directories, destructive git and SQL, a download
piped into a shell, a command whose name is built and not written, one that does not
parse. A command's text only ever decided when to ask; what a command may do is the
confinement's to decide. The daemon has nobody to ask, so the owner says what becomes
of such a command (decided by the maintainer on 2026-11-12):

- `held_commands: run`, the default: it runs. The confinement is the boundary, and it
  is a required setting. `shell`'s description says nothing of approval.
- `held_commands: refuse`: it is refused, `needs.approval`. The refusal says that nobody
  can approve a command in this workspace and names another way (remove files by name,
  write a file with `write`, name a command plainly), and `shell`'s description says
  which kinds of command are refused.

The long-term shape is approval by rules an operator writes over a command, and after
that an assessor the operator may plug in. Neither is built.

## Environment values a call brings

`shell.caller_env: true` lets a call to `shell` bring environment values for that command or process
alone, in its `_meta` under `run.loa.workspace/env` (`docs/workspace-1.md` §3.7): the host that calls
resolves a secret on its own side and sends the value; the daemon never calls out for one.

- The command has it, and what it prints is redacted of it as it is taken in (each occurrence shown
  as `[NAME]`, as an exposed secret is, by the engine's own redaction: the capture, the output's file,
  a watch and a kept output never hold the value).
- The daemon keeps it nowhere: not in a row, a result, a refusal, a log line (the log's line for a
  call names its tool, its id and how long it took) or a file, and not after the command's output has
  ended (a background process holds it for its life). A restart that brings the process table back
  needs none: nothing the daemon keeps names one.
- Refused, naming the variable and never the value: the names the engine sets for every command
  (`PATH`, `HOME`, `TMPDIR`, the proxy variables, its marker), the loader's and the confinement
  helper's (`LD_*`, `DYLD_*`, `GODEBUG`), git's (`GIT_*`), the shell's startup variables (`BASH_*`,
  `ENV`, `SHELLOPTS`, `BASHOPTS`, `PS4`, `IFS`, `CDPATH`, `GLOBIGNORE`, `PROMPT_COMMAND`) and every name
  `env` sets (the table, with its reasons, is in `docs/workspace-1.md` §3.7: also `SSH_*`, `XDG_*`, every `*_PROXY`, the C library's and the Go runtime's variables, and the interpreters' start-up hooks). At most 32 variables, 4 bytes to 16 KiB a value, 64 KiB in all, no NUL; one to three bytes are refused.
- A workspace that does not set it refuses the key (`req.invalid.params`, saying
  `shell.caller_env` is not set). Any tool but `shell` refuses it.
- On macOS under Seatbelt a command can read another process's environment, so the values of a background process are readable by every command of the workspace; under bubblewrap they are not. They are for the workspace's own commands: redaction guards against an accidental echo, not against the agent.
- Refused with `sandbox: none`, where a command runs as the daemon's user and reads what the daemon
  holds while a call has the values. It is not in a setup's spec: the owner's configuration alone
  says it.

## Snapshots

Unless turned off, the daemon takes a snapshot of the repository's files before every
command and when it ends (`docs/decisions/snapshots.md`). A command's result then says
exactly which files it changed, each with its version now, and names the snapshot that
`restore_files` puts the files back to; `file_snapshots` lists the fifty that are kept.
The first is taken when the daemon starts, off the path of any call. A snapshot touches
nothing of the repository's own: not its index, not a branch, not the head. It holds
tracked and untracked files and not what git ignores, unless `ignored` is set.

The guard is a time. A snapshot that takes longer is given up; the command runs with
none and its result says so and why, or is refused where `when_none: refuse` is set.
The repository is then past the guard, which `workspace` reports, and a snapshot is
next tried after a minute, then two, doubling.

With `snapshots: {off: true}` the two tools are not listed and `shell` says that what a
command changes is unknown.

## The repository's credential

`docs/decisions/git-credential.md` is the whole of it; in short:

- `git.remote` names the one remote `git_fetch` and `git_push` talk to. It is never read
  from the repository, it is `https://`, and it carries no user. With a remote and no
  credential, `git_fetch` is listed and fetches what the remote gives anyone.
- `git.credential_file` is a file apart from the workspace and the data directory,
  holding a token or `user:token` on one line. It is a regular file, owned by the
  daemon's user or root, `0600`, or `0640` with the daemon's own group, in a directory
  nobody else writes. The daemon looks at it at every start and does not start when it
  is wrong, saying the command that puts it right. A classic personal access token
  starts with a warning. An SSH key is not taken yet.
- `git.credential` names the token by a secret instead of a file: `workspace secret set
  git --from-file <file> --config <configuration>` (`-` for standard input) writes it to
  `<secrets.dir>/git`, mode `0600`, in a directory made `0700`, whole or not at all. The
  value is never an argument, never printed, never logged. `workspace secret list` shows
  the names, `workspace secret rm <name> --yes` removes one. A secret's name is 1 to 64
  lowercase letters, digits and `-`; its value is one line of at most 4 KiB, no
  private key. `secrets.dir` is an absolute path, apart from the workspace and the
  data directory, and its files are held to the rules of `credential_file` (owner,
  mode, a directory nobody else writes). Both `credential` and `credential_file` set is
  a fault. A secret that is not set is no fault: the daemon starts, lists no `git_push`,
  fetches what the remote gives anyone, and says in its start log the command that sets
  it.
- `secrets.source` is `file` or `keychain`. On macOS, in a build with cgo (the release
  build), the default is `keychain`: each secret is a generic password in the user's login
  keychain, service `run.loa.workspace`, account the secret's name, kept through the
  Security framework (the `security` command is never run). The daemon is a LaunchAgent of
  the same user, so it reads the login keychain. The keychain's own prompt may ask the
  person to allow a binary to read an item it did not write: the first read of an item by
  a binary other than the one that wrote it was slow to return (85 seconds, then 13, in a
  trial with an unsigned build; a signed, notarized build is not yet tried), while a read
  by the binary that wrote it was instant. Answer the prompt with Always Allow; run the
  daemon once by hand, as its user, after setting the secret, so that the prompt is
  answered where someone sees it. A locked login keychain, or none, is an error that says
  so (exit 3 of `workspace secret`), and the daemon's start says it too. On Linux, and in a
  macOS build without cgo, `keychain` is a fault that names `file`. With `keychain`,
  `secrets.dir` is a fault, not ignored: say `secrets.source: file` to use files on a Mac.
- A credential is a fault of the configuration with `sandbox: none`.
- `git.push: branch` lists `git_push`, which pushes the branch the tree is on to the
  branch of its name and never forces.
- The credential reaches git down a pipe, only when git asks for it, and only for that
  remote. It is in no argument, no environment, no URL, no file the daemon writes and no
  line of the log. No command reads the file or sees the git that holds it.
- A repository whose own configuration sets a key that could send a fetch or a push
  elsewhere (`url.*.insteadOf`, `http.*`, `credential.*` and their like) is refused,
  naming the key. A partial clone is refused the same way.

The daemon does not mint or refresh a token: what writes the file or the secret is the owner's.

### A credential the caller brings

`docs/decisions/2026-12-15-decision-caller-credential.md` is the whole of it; the wire is
`docs/workspace-1.md` §3.7. For an embedder that runs the daemon on another machine and
mints a short-lived token itself (a GitHub App's installation token, limited to the
workspace's repositories, of about an hour):

- `git.caller_credential: true` replaces `credential` and `credential_file`: both with it
  is a fault. The daemon holds no credential of its own. It lists `git_fetch` and, with
  `push: branch`, `git_push`, as a file source does; the descriptions of both say that the
  caller supplies the credential, where, and what a model without one does. `workspace`
  reports no git secret, since the daemon holds none.
- It is a fault with `sandbox: none`, as a file source is, and a daemon takes it only
  where its listener is loopback, a Unix socket or a platform's front door
  (`platform: agentcore`, `platform: container`): the daemon has no TLS of its own, and
  the listener's existing rules already refuse any other address.
- A call carries the credential in its `_meta`, under `run.loa.workspace/credential`, as
  `{remote, token, operations, expires_at}` (`remote` the workspace's own, `token` bare,
  `operations` from `git_fetch` and `git_push`). The daemon takes it out of `_meta` at the
  door, honours it on those two tools alone (any other tool refuses the key), checks the
  remote, the operation and the end against its own clock, and hands the token to git down
  the pipe only when the remote asks. A remote that asks for nothing is sent nothing, and
  the credential is dropped when the call ends.
- `git.caller_credential_max_life` (default 2h) is the furthest off a credential's end
  may be: a longer one is refused, the refusal saying the most. One that has ended is
  `unavailable.credential`, `retry: yes`; none, for a remote that asks, is `needs.credential`.
- On a daemon that holds its own credential, or none, a call that carries the key is
  refused, `req.invalid.params`, naming it.
- The token is in no argument, no URL, no result, no refusal, no file and no line of the
  log; the log's line for a call names its tool, its id and how long it took, as it did.
  Scrubbing of what git prints is as it was.

## Git in the shell

Under a confinement no command writes the repository's `.git`, so in the shell git
reads (`status`, `log`, `diff`, `show`) and cannot commit, switch or merge. The `shell`
tool's description says so and names the tools that do; a git command that fails for
this carries a line in its result saying why. With `sandbox: none` git in the shell can
change the repository.

## The token

`workspace token new --config <file>` makes a token, prints it once, alone, on stdout,
and writes the token's SHA-256 to `<data>/token.sha256`, readable by the daemon's user
only. The daemon keeps the hash and never the token:

- nothing on its disk lets a reader call it, so a command that reads the file learns a
  hash;
- the token is never in the daemon's environment, its arguments or its configuration,
  so nothing of it is in `/proc/<pid>/environ` or a process listing;
- a request's `Authorization: Bearer <token>` is hashed and the hashes compared in
  constant time;
- with `token_header` set (say `X-Workspace-Token`), that header's value, the raw token with
  no `Bearer `, is accepted too, compared the same way. It is for a host whose request
  signing occupies `Authorization`, such as Amazon Bedrock AgentCore Runtime with AWS SigV4,
  which does not pass `Authorization` on to the container: the runtime's request header
  allowlist must name the header. `Authorization` and AWS's own `X-Amz-` and `X-Amzn-` names
  are refused as the name, and the 401 names the header, never a value;
- a request without the token is answered 401 and reaches nothing of the MCP server;
- the daemon's log never holds a token, a header, or anything a call carried.

On `platform: agentcore` only, one path is answered without the token: `GET /ping` (and
`HEAD`), at the root whatever the MCP path is. Without the platform it is asked for the
token like any other request. It is the liveness check of Amazon Bedrock AgentCore Runtime, which
asks it of an MCP server and ends a session it finds idle; it answers 200 with
`{"status":"Healthy"}`, or `{"status":"HealthyBusy"}` while the daemon has work that should
keep its session (the list below), and adds
`time_of_last_update`, the daemon's clock at the last change of that status. It says
nothing else, and it is not recorded. `time_of_last_update` is part of the form AgentCore's contract
describes, so it stays; and because the answer needs no token, anyone who can reach the port sees
whether the daemon is busy and, from the time, roughly when its status last changed: for a daemon
that is working, about when its last tool call ended plus the grace. A caller without the token
cannot start the grace, count as work or keep a session alive. Any other method or path is asked for the token as
before.

One function decides it, and the daemon is busy while any of these holds:

- a call is in flight: any request that carries the token and is not a `GET` or `HEAD`: a
  tool call or any other MCP message, the save (`POST`), the setup (`PUT`, including its check of
  the credential before the placement is marked as working), from the moment the daemon has the
  request until its handler returns. The `GET` that holds a stream open and the status long
  poll are not work;
- a background process runs;
- the workspace is being placed or proved (`PUT /control/setup`, "Setup at first use");
- a tool call (`tools/call`) ended less than the grace ago: `idle_grace` (default `2m`, at most `8h`, a
  negative time such as `-1s` turns it off), so that an agent that is thinking between two
  calls is not taken for idle by a runtime whose idle timeout is shorter than its pause. Only a
  tool call starts it, not `initialize`, the list of tools, a notification, a control route or a ping, and a daemon that has had no
  call has none. `idle_grace` is a fault off `platform: agentcore`: no other platform
  serves `/ping`, and there it is asked for the token like any other request and reaches
  the MCP server, which answers no ping.

The grace is read from the daemon's own clock: it ends exactly `idle_grace` after the last
tool call ended, and a call that starts before then keeps the daemon busy as any call does and
starts the grace again when it ends. The grace is what the daemon says, and the runtime's idle
timeout (`idleRuntimeSessionTimeout`, at least 60s) is the runtime's: how the runtime counts
its idle time from a `Healthy` answer has not been measured here, so choose a grace
longer than the longest pause an agent makes between two calls, and leave the runtime's
timeout at or above the grace.

A call counts as in flight until the daemon's handler for it returns, which is a moment after the
reply has been written: a ping made right after a reply can still say `HealthyBusy`, and the
next one says `Healthy`. It errs on the busy side and never says `Healthy` while work is
running, so it cannot end a session early. The handler cannot know that a client has the whole
of a streamed reply any earlier, so the count is not moved forward; a client that wants
`Healthy` asks again.

A new token takes the place of the one before, which stops working at the daemon's next
start. The checker takes the token from a file (`workspace conformance --token-file`),
never as a flag's value, which every process on the machine could read.

## The proof at every start

After the engine is put together and the address is listened on, and before any call is
taken, the daemon tries from inside a command what a command must not be able to do
(`daemon/prove.go`, `docs/isolation-plan.md` §5). Each attempt is a script run as a
`shell` call's command is run, under the same confinement: read the token's hash, find
the workspace's state or git's home, read the configuration, read any file beside it, list the daemon user's home and each
directory of `hide`, see a process that is not its own, connect to the daemon's own
listener, write outside the workspace, and, where they are configured, read the
repository's credential and write the repository's git configuration (each file git
keeps it in, found by asking git, so a worktree's is found too; where there is no
repository to try, the start says this attempt was not made, and it is made before the
first `git_fetch` or `git_push` on a repository placed later). First it checks that a command can write a file
in the workspace and read it back, so that a confinement under which nothing runs does
not pass for one that holds. And every attempt is first made outside the confinement,
where it must succeed: an attempt that could not succeed anywhere would pass for ever
and prove nothing, so the daemon does not start on one. (An attempt to list a directory
that holds nothing outside the confinement either is said and not made.)

With `setup: first_call` the workspace is not there at the start, so the proof is made
after the placement and before the MCP route opens ("Setup at first use"), by the same
code, with the same attempts, over the clone.

Every attempt and its outcome is a line of the log. If any succeeds the daemon does not
start, and says which: "the confinement does not hold on this machine, so the daemon
does not start: a command could …". With `sandbox: none` there is nothing to prove, and
the daemon says at every start that commands are not confined.

## Where it listens

A loopback address, or a Unix socket (`listen: unix:<path>`). Loopback is shared by
every user of a machine, so on a machine with other users a process of theirs can
connect to the port, and is refused only for want of the token. A socket is reached
only by who may enter its directory: its file is the daemon's user's and group's
(`0660`), and the directory's own mode says who else. `ssh -L 7443:<path> <machine>`
forwards to it, so the caller's side is the same either way.

A socket is a file, and a command that could see it could call the daemon whatever
network it has. So the socket's directory must be one of its own, apart from the
workspace and the data, and it is empty to every command; the start proves a command
cannot find the socket. A socket file a daemon left behind is removed at the next
start; one that something is listening on stops the start.

## Platform agentcore

`platform: agentcore` runs the daemon inside Amazon Bedrock AgentCore Runtime, with
nothing in front of it (`deploy/agentcore/`, `docs/agentcore.md`, `docs/notes/2026-11-20-report-agentcore-experiment.md`).
It is the one setting that makes what is AgentCore's come into play; with it unset every
rule on this page is as written. It changes five things and nothing else:

- `listen` defaults to `0.0.0.0:8000`, the port AgentCore reaches an MCP server on, and may
  be any `host:port`. A Unix socket is refused there. Without the platform the daemon
  listens on loopback only.
- `GET /ping` is answered without the token, and says `HealthyBusy` while there is work and
  for `idle_grace` after a tool call (see "The token").
- `token_header` defaults to `X-Workspace-Token`, and stays settable.
- The MCP handler does not refuse a request whose `Host` is not a loopback name. AgentCore
  forwards the caller's `Host`, and the library's protection against DNS rebinding would
  answer it 403. The token is what admits a caller; AgentCore's SigV4 stands in front of it.
- The start's `serving` line carries `platform=agentcore`.

## Platform container

`platform: container` runs the daemon in a container whose port Docker publishes to the
host (`docker run -p 127.0.0.1:PORT:PORT`), so that a caller on the host reaches it without a
tunnel and without a forwarder process in the container. It is a platform of its own and not
a setting of AgentCore's: it changes four things and nothing else.

- `listen` defaults to `0.0.0.0:8000` and may be any `host:port`; a Unix socket is refused.
  Without a platform the daemon listens on loopback only, as before.
- The token is required exactly as everywhere: a request without it is answered 401 before
  the Host is looked at and before the MCP server is reached, and the daemon does not start
  without the hash of a token. `token_header` is not defaulted and `GET /ping` is asked for
  the token, as off a platform.
- The Host is checked by the daemon, after the token: its name, whatever the port, must be
  one of `allowed_hosts`, else 403 (the refusal does not say the Host it was given). The
  MCP library's own check only guards a loopback listener, so on an interface there would
  be none; AgentCore's `AnyHost` is not taken. The default list is `localhost`, `127.0.0.1`
  and `::1`, what a client on the host's loopback sends, and it is port-free because the
  published port is the host's and not the container's. A list you give replaces it. An entry
  is a host name or an address, compared in lower case: `[]`, a wildcard, a port, a scheme, a
  path, a space and an unspecified address (`0.0.0.0`, `::`) are faults, so no
  configuration takes any Host. `allowed_hosts` without the platform is a fault.
- The start says, as a warning, that it serves plain HTTP and that its port is to be
  published to the host's loopback only, and its `serving` line carries `platform=container`.

What it cannot check: whether the port is published to the host's loopback only. The daemon
sees the container's interface and not Docker's mapping, so `-p PORT:PORT` (every interface of
the host) is as accepted as `-p 127.0.0.1:PORT:PORT`. There is no TLS: the token and every
result cross the published port in the clear, which is why the only supported use is a port
bound to the host's loopback. What stands if it is published wider is the token alone.

Where a command can reach the listener. Under `sandbox: bubblewrap` a command has a network
namespace of its own and reaches only the proxy, whose guard refuses the container's own
addresses, so it cannot connect to the listener, and the start proves that from inside a
command (`connect to the daemon's own listener`, as for any listener). With `sandbox: none`
a command shares the container's network and can connect; it is refused for want of the
token, which the daemon never holds (only its hash, `docs/design.md` §6 "a credential a
command cannot have"). That is the rule the design sets for a shared network namespace, and
the mode does not refuse `none`; it warns at every start, saying so. A control surface that
a command could use without a credential, an open loopback port or an abstract socket, is
what the mode is never.

Limits. `--cpus`, `--memory` and `--pids-limit` belong to the container, and the daemon, git
and every command share them. Under bubblewrap each running command's sandbox helper holds
about ten of the container's pids (it makes its threads before the command starts, so that a
command that fills the limit does not kill it), so size `--pids-limit` for what the workspace
allows at once: at most 8 processes (`MaxProcesses`, 4 of them commands a call waits on,
`MaxCommands`), each about 14 pids (helper 11, bubblewrap, bash), about 112, plus the daemon
and git (about 30), plus what the commands themselves fork. A floor of 256 is recommended;
below 160 a full workspace cannot run its commands. A command that reaches the limit is
stopped and refused as `limit.processes`.

## What keeps the daemon from a command

| | How |
|---|---|
| Its state and its token's hash | under `data`, which is given to the engine as a directory no command reads; confinement covers it |
| Its configuration | the file is one no command reads; it may not live inside the workspace |
| What an owner keeps beside the configuration, or beside a credential (a copy from before a change, notes) | the directory is empty to every command, where it is the daemon's alone: it holds files only, and neither the workspace nor a directory of the command's path is in it. `/etc/workspace` is such a directory. Where it is not, the file itself is still hidden, and the start warns, naming what a command can read there |
| Other users' directories | each directory of `hide` is empty to a command |
| Its listener | loopback only. Under bubblewrap a command has its own network and reaches only the proxy, and the proxy's guard refuses this machine's own addresses and the daemon's. Under seatbelt or none a command can reach the port, and is refused without the token, which is nowhere it can read |
| Its memory | under bubblewrap a command is in its own process namespace. Under none it is not, and the daemon then holds no token to be read, only a hash |

With `sandbox: none` a command runs as the daemon's user with nothing between it and
the machine. That is the owner's choice to write down, and the daemon says so in
`shell`'s description.

## A start that lists other tools than the last

A client keeps the list of tools it fetched when it connected, and the daemon keeps no
session, so a client connected before a restart does not learn that the list changed
(`docs/notes/restart-under-a-client.md`). The daemon therefore keeps what each start
listed (`<data>/tools.json`: each tool's name and a digest of its definition, nothing
else) and, when a start lists other tools than the last, or the same with other
descriptions or shapes, it warns in the log, naming them, that clients connected before
must reconnect. An upgrade does this; so does a change of configuration that adds or
removes a tool, such as naming a remote or turning snapshots off.

## Serving

Every wait has a bound. A request's headers are read within 10 seconds and its body
within 60; a request carries at most 1 MiB; a response is given up 60 seconds past the
call bound; an idle connection is closed after two minutes. The engine is ticked twice
a second (the ports its processes listen on, the tree against its quota).

The daemon runs until it is interrupted or terminated. Then it takes no new call, tells
the calls it is holding to answer with what is true, gives them 10 seconds, and closes
the engine, which ends the workspace's processes and waits up to 10 seconds of its own
for them to be reaped and recorded as ended (`docs/embedders.md`, "Closing an engine").
A stop therefore takes 20 seconds at most, within the unit's `TimeoutStopSec=30`, after
which systemd kills what is left of the daemon's control group. A process that was running when a
daemon died without stopping is found at the next start and marked lost, with the
reason.

## Setup at first use

A workspace that is there when the daemon starts is the default (`root` holds a repository
its owner put there). For a host that is built before anyone needs it (a warm pool, a
snapshot of a started container) there is no repository yet and no session: the embedder
that will use the host places the workspace with one call, when it needs it. The decisions
are in `docs/decisions/2026-12-15-decision-setup.md`.

```yaml
setup: first_call              # the root is an empty directory (a volume); the spec places the workspace
root: /work
data: /var/lib/workspace
sandbox: bubblewrap            # the confinement stays the image's: a spec cannot set it, and `none` is refused here
```

Under `setup: first_call` the configuration holds no `git:` block and no `author`: both are
faults ("the spec supplies it"), as is `sandbox: none` (the credential in the spec is the
caller's, as `git.caller_credential` is, and is refused where a command could read the
daemon). The daemon starts at once, takes its token's hash as always, probes the
confinement as always (a confinement that is asked for and is not there stops the start), and
serves only the control routes. It has no engine, and so no list of tools.

**Before the workspace is placed.** The MCP route answers `503`, in JSON, with `Retry-After: 2`
and the contract's refusal fields (`unavailable.workspace_not_ready`) and the `state`; it lists
no tool, `workspace` included, so that no client holds a list that is wrong the moment the
workspace is placed (`docs/notes/restart-under-a-client.md`; `docs/workspace-1.md` §3.1). The
token is asked first, as ever, so a caller without it learns nothing of the state. `GET /ping`
(platform agentcore) does not touch an engine that is not built, and answers `HealthyBusy`
while the daemon is placing or proving, so a host that ends a session for idleness does not.
`POST /control/save` is refused `unavailable.workspace_not_ready` until the workspace is ready.

### `PUT /control/setup`

```
PUT /control/setup
{"version": 1,
 "remote": "https://github.com/acme/app.git",
 "ref": "main",
 "branch": "arbor/s_12/api",
 "author": {"name": "Arbor session s_12", "email": "s_12@sessions.example.test"},
 "allow": ["registry.npmjs.org"],
 "limits": {"quota_bytes": 0, "shell": {"kill_after": "0s", "max_timeout": "600s"}},
 "push": "branch",
 "save_branch": "arbor/save/s_12/api",
 "deny_read": ["customers/**", "*.dump"],
 "protect": ["deploy.yaml", ".release"],
 "existing_branch": "open",
 "token_sha256": "<64 hexadecimal characters>",
 "credential": {"remote": "https://github.com/acme/app.git", "token": "<bare token>",
                "operations": ["git_fetch", "git_push"], "expires_at": "2026-12-15T10:00:00Z"}}
```

The body is one JSON object, read strictly: a part the spec does not name is refused, `version`
is required (1), and every refusal is a 400 `req.invalid.params` whose `details.field` names the
part and which says nothing of its value. Nothing is done until the whole spec fits.

- `remote` is the one remote, an https URL with no user in it: the same remote `git_fetch` and
  `git_push` then talk to. `ref` is where the branch begins when the remote has none of its
  name: a branch of the remote, a tag or a commit (the remote's default branch when left out).
  `branch` is the workspace's own branch, the one `git_push` and a save push; it may not be the
  ref it begins from.
- <a id="save_branch"></a>`save_branch`, optional, is the ref a **save** pushes to instead of `branch`
  (`docs/decisions/2026-12-19-decision-save-branch.md`). **A save is not reviewed work**: it
  commits what the tree holds and sends it, whether or not a person or a policy ever approved it,
  so where `save_branch` is set a save writes `refs/heads/<save_branch>` and **never** `branch`;
  the branch somebody consumes is written only by `git_push` (the push the policy allows, and an
  embedder approves). Empty or absent: a save pushes `branch`, exactly as before. It is a
  branch name of its own: not `branch`, not `ref`, not the remote's default branch, no option and
  nothing git cannot be given (`req.invalid.params`, `details.field` `save_branch`); it is part of
  the spec's identity (another is `409 conflict.setup_differs` naming `save_branch`, and a spec
  with none is not one that had some). `git_push` still writes `branch`, and where `save_branch` is set a
  `git_push` that succeeded also moves the save ref to the pushed commit (a fast-forward through the same gated push and
  guards, never forced), so the save ref is never older than a push and a rebuild never begins from older work; a save ref that
  has diverged from the pushed commit is left alone and the push still succeeds (`git_push`'s result says
  `save_left_alone`). It writes nothing else.
- `author` is who the workspace's commits are by. `allow`, `limits.shell` and `limits.quota_bytes`
  replace the configuration's `allow`, `shell` and the engine's quota where they are given.
  `push` is `branch` or `none` (the default), as `git.push`.
- <a id="the-policy-a-spec-may-add"></a>**The policy a spec may add**: `deny_read`, patterns of paths no tool and no command
  reads and no commit or push carries (the engine's own matcher: the built-in `.env*`, `*.pem`,
  `*.key` and `id_*` always apply, and a hidden path wins over a protected one), and `protect`,
  names of files and directories no tool and no command writes, at any depth (names, as the
  configuration's `protect` takes them: not a path and not a pattern). The spec **only adds**: what the
  configuration's `deny_read` and `protect` hide and protect is hidden and protected whatever the
  spec says, and a spec has no way to remove an entry or to name the built-in ones away. Both
  are in force from the engine's first moment: the engine is built over the policy after the
  clone and before the MCP route opens, so no call is ever served that sees a path the spec hides.
  Both are part of the spec's identity: the same policy in another order, or with an entry twice,
  is the same setup (a list is kept sorted, once each, and none sent is none; an entry is composed, NFC, as the engine reads it, and for a
  pattern a leading slash where another slash anchors it anyway, and a trailing slash, are dropped. A pattern in another case is another entry:
  whether the two match the same files is the volume's to say, and the daemon does not guess); another is
  `409 conflict.setup_differs`, naming `deny_read` or `protect` and no value. At most 128 entries of at most 256
  characters each; a pattern the engine does not read, an empty entry, an entry with white space before or after it (it would
  match nothing, and is refused, not trimmed), an entry with a double quote or a control character in it (which a sandbox's profile
  could not hold: `docs/embedders.md`) or a name that is a path is a 400 naming the field and saying no value. The record keeps them with the spec, so a restart
  serves the same policy with no new setup. The spec carries no `check`: the engine's per-language
  check is not run by the tools of `workspace/1` (`docs/workspace-1.md` §6.3), and a call that
  wants one brings it as its own `check`.
- `existing_branch` is `refuse` (the default when it is left out) or `open`. A remote that already
  has the branch makes the placement fail `conflict.branch_exists` under `refuse`, whose `next` says
  to send `open` to resume it; under `open` the tree opens at the branch's head (`opened_from:
  remote_branch`, and `workspace` says `restored`); under `open` with no such branch the tree begins
  at the ref, as new (`opened_from: ref`, no `restored`), so one spec serves the first open and the
  rebuild for an embedder that owns the branch name. It is an instruction for a placement, read at each one, and no part of the spec's identity (the record keeps the last used): a workspace that was ready, whose tree is gone, takes the same spec with `open` where `refuse` failed `branch_exists`. Where the
  remote's HEAD names no branch the default cannot be known: a branch the remote has is then refused
  under `open` too (it may be the default), and refused with `branch_exists` under `refuse`.
  **Where the spec has a `save_branch`**, the work to resume is looked for there first: under `open` the
  tree opens at the head of the remote's `save_branch` if it has one (`opened_from: save_branch`),
  else at the head of `branch` if it has that (`opened_from: remote_branch`), else at the ref
  (`opened_from: ref`); under `refuse` the remote's having either one fails the placement
  `conflict.branch_exists` (`details.field` `branch` or `save_branch`): a fresh workspace never
  adopts a save. When a tree was restored, the status says `restored: {"from": "<the ref used>",
  "at": "<its head>"}`, and `workspace` says `restored` with `from` that ref.
- `token_sha256`, optional, is the SHA-256 of the token callers present from now on, in place of
  the start's: a pool of identical hosts shares only the token of their start, and each session
  is given a token of its own. It is kept where the start's hash is, as the hash and no more, and
  in the record, which a restart goes by. It is no part of the spec's identity: the same spec with
  another hash, called with the token that opens the daemon now, rotates it (the record first, then
  the token), before the workspace is ready and after. From the answer on, the old token no longer
  opens the daemon. `workspace token new` on a data directory that holds a record reads and checks
  the record first, then writes the new hash into the record and the hash file, and puts the first
  back if the second fails, so nothing changes on a failure and no token is lost. A running daemon
  keeps the token it started with until it restarts, and its own writes of the record keep the hash
  that is on the disk (only a rotation by a call changes it), so a restart does not undo the owner's.
- `credential` is the same object, judged by the same code, as the one a tool call carries
  (`docs/workspace-1.md` §3.7) and the save route takes: this remote, a bare token, an end within
  `git.caller_credential_max_life` (two hours), and `git_fetch` among its `operations` (the clone
  is a fetch). It is used by git only when the remote asks, once, down the pipe, and is gone when
  the clone ends. It is **never stored, logged, answered or put in an error**: not in `setup.json`,
  not in the status, not in the log, in no form it could take. Left out, the remote is cloned as
  anyone may, and a remote that asks for a credential then fails the placement
  (`needs.credential`).
- **What a spec cannot set** is the confinement, which the daemon proves and the image's owner
  decides: `sandbox`, `listen`, `data`, `root`, `hide`, `held_commands`,
  `secrets`, `platform`. A spec that names one is refused whole, saying which, and nothing is done.
  (`deny_read` and `protect` are not among them since the spec may add to them, see above; it
  can never take away what the image set, so what a spec could unhide stays hidden.)
  Two things are the token holder's, and the image cannot cap them: `allow` is the one spec field that
  widens what a command reaches (the hosts it names are reached through the proxy, whatever the image's
  own list says), and `remote` is whatever https host the holder names, which the daemon then clones from.
  An empty `allow: []` is a list, and is kept as one.

The answer is `202` with the status when placing begins, and the daemon does not wait for it:
the embedder waits on the status. It never calls out, and holds no URL of the embedder's.

The placement is a **plain clone**, not a mirror and a work tree: `git clone --no-checkout` into
`root` through the gated argument set (hooks off, redirects not followed, no helper of anyone's,
the credential down a pipe only to a helper scoped to the remote), then the branch is checked
out. A branch the remote already has is where it opens: `opened_from: "remote_branch"` (the head of
the remote's branch of that name, which is what a save leaves there; the daemon does not know that a
save did); else it begins at the ref: `opened_from: "ref"`. The branch may not be the remote's default
branch, whether or not a ref is named, and a ref that names nothing is an error even where the branch
is there. The clone's local copy of the default branch is deleted, so the workspace's own is the only
local branch. A clone that fails for any reason takes away what it wrote, and the clone is bounded by
time (15 minutes), not by `limits.quota_bytes`, which the engine holds the tree to once it is built. A mirror under the daemon's own `data`
would make git's home readable to a command, and the start's proof would then find it.

**What makes a second `PUT` the same call.** A workspace takes one setup.

- The same spec again (the credential, being no part of the spec, does not count) answers
  `200` and the status as it is, at any stage, and does nothing.
- A different spec while the placement is in flight (or a placement an earlier run made is about to
  be proved), or once the workspace has been **ready** (a fact the record keeps, written before the
  route opens, so a restart does not forget it, and a record that cannot say it fails the placement
  and the route stays closed), answers `409
  conflict.setup_differs`; `now` names the parts that differ, by name only, never a value, and
  nothing changes.
- Before the workspace was ever ready a different spec is **taken**: in `failed`, or in `placing`
  after a restart, the daemon empties the root it made and places again (an engine that was built
  over the earlier clone is closed first). No tool has run before ready, so no work can be lost.
- From `failed` the same spec again begins again: a clone over the empty root, or the proof
  over the clone that is there, if the tree is still the daemon's. A root that was emptied is a tree
  that is gone: the same spec places it again (with the credential it carries), without a restart,
  ready once or not; that is the remedy the refusal of a tree that is not the daemon's names.
- A spec is checked whole, **what the engine will refuse of it included** (limits that do not fit
  together), before anything is done: the record is written, then the token swapped, then the clone
  begins. A record that cannot be written leaves the old token the one that opens the daemon.
- A root that holds anything, with no record of the daemon placing it, is refused `409
  conflict.tree_exists`, and nothing in it is touched. What the daemon empties is a clone it made,
  at any point of the making: the record names the root's path, and the root is empty, or its only
  entry is `.git`, or `.git/workspace-setup` (the marker, written right after the clone and before
  the branch is checked out, holding the id of the placement) is in it and holds this record's
  placement id or the one it replaces. A marker of another placement is not the daemon's. Anything else, on every path, a different spec's too, is
  `conflict.tree_exists` with nothing touched. A tree an earlier run placed is adopted only with the
  marker in it, its origin the spec's remote and the spec's branch in it, else the workspace is
  `failed` with `conflict.tree_exists` and nothing is served. (`HEAD` is not asked to be on the
  branch: a model may have checked out another.)

**The record, and a restart.** `<data>/setup.json` (mode `0600`, written whole and renamed) holds
the spec without its credential, how far the placement got (`placing` or `placed`), how the
branch opened (and, where it opened at a branch the remote already had, the facts of `restored`), whether the workspace was ever ready, and the root's path. Nothing else.

- A restart in the middle of a placement comes back `placing` with `"need": "credential"`: no
  credential was ever kept. The embedder sends the same spec again with one made now; the daemon
  empties the root (which it verified empty before it began) and clones again. A root that is
  empty with a record that says `placed` is taken the same way: a volume that was lost.
- A restart after the placement serves with no new call: the engine is built over the tree that
  is there, the proof is made, the route opens. The token the accepted setup chose is the token
  again: a start script that writes the start's hash at every start is not what decides, the
  record is, since a hash is no secret.
- A tree with no record is never adopted.

### `GET /control/status`

```
{"engine_version": "v0.12.0", "contract": "workspace/1", "state": "ready", "branch": "arbor/s_12/api", "opened_from": "ref"}
{"engine_version": "v0.13.4", "contract": "workspace/1", "state": "ready", "branch": "arbor/s_12/api", "opened_from": "save_branch",
 "restored": {"from": "arbor/save/s_12/api", "at": "<commit>"}}
```

`engine_version` and `contract` are in every answer, in every state, and do not change while the
daemon runs. `engine_version` is the build's own version: for a release build the tag it was built
from, the same string the Go module's version of that release gives (`v0.12.0`); for a build with
no stamped version, `dev`; a pre-release build of the release workflow says `dryrun-<commit>`. An
embedder that links the engine at one version compares it with this and refuses a host that
differs (`dev` and `dryrun-` are never a release: refuse them unless the embedder is a test).
`contract` is the contract the daemon serves, `workspace/1`.

`policy`, once a spec is taken, is the shape of the policy in force: `{"deny_read": {"configured": n,
"spec": m}, "protect": {"configured": n, "spec": m}}`, how many entries the configuration holds and
how many the spec added. It is counts and never a pattern or a name: what a hidden path is called is
itself what is hidden, and nothing else in the daemon names one to anyone, so the status does not
either, even though it is only the token's bearer who reads it (the bearer sent them and knows
them; the status says they are in force). It is left out while nothing is placed.

`state` is `unplaced`, `placing`, `proving` (the clone is there and the confinement is being
tried), `ready` (the MCP route is open) or `failed`, which carries `refusal`: the contract's
fields saying why, in the daemon's own words (a remote that refused the credential, a ref that
is not there, a confinement that does not hold). `need: "credential"` is said where the daemon
waits for the spec to be sent again (after a restart). A daemon that is not configured for
setup is `ready`.

`?wait=<duration>` (at most `25s`, the bound of `docs/workspace-1.md` §3.9) long-polls: the
answer is made when the state changes or the time is up, whichever is first. `ready` and `failed`
are answered at once, for nothing will change them but the embedder. No other query is taken. A
failed proof leaves the daemon `failed`, the MCP route closed and the refusal saying "a command
could …"; the same spec sent again tries the proof again.

### What an embedder does

1. Start the host (the token's hash is the image's or the pool's).
2. `PUT /control/setup` with the spec and a credential made for this workspace's remote.
3. `GET /control/status?wait=25s` until `ready` (or `failed`: read `refusal`, and `PUT` again).
4. Connect to `/mcp`. While it answers 503 with a `state`, it is not ready; the conformance
   checker says so (exit 7) and not "unreachable".
5. `POST /control/save` on a cadence and before the host stops. Where work must be reviewed before it lands on the
   branch, set `save_branch` in the spec: saves then go to that ref and only an approved `git_push` writes the branch. A new host is built from the
   ref a save wrote (the save branch first, else the branch): the same spec **with `existing_branch: "open"`** (under the default `refuse` the placement fails `conflict.branch_exists`, saying so), and `workspace` says `restored` (the tree opened at the head of the remote's branch of that name), with what a save never carries. An embedder that owns the branch name sends `open` from the first call: with no such branch yet the tree begins at the ref.

## Control routes

A control route is what an embedder asks of the daemon beside the tools: a request under
`/control/`, on the listener the tools are on, with a JSON body (`POST /control/save`, `PUT
/control/setup`) or none (`GET /control/status`). A model never sees one. It
is not in the tool list, no description names one, and the contract (`docs/workspace-1.md`)
does not know it; `/mcp` is as it was. The reasons are in
`docs/decisions/2026-12-15-decision-save.md`.

- **Who may call.** Whoever holds the token, as for a tool. The token is asked for first
  (401, before the route is looked up, so a route that is not there is 401 to a caller
  without it and 404 to one with it); in `platform: container` the Host is checked after it
  (403), exactly as for a call. There is no other way in.
- **What it takes.** A JSON body of the route's own fields, at most 1 MiB, and no query but
  the one a route names (`status` takes `wait`): a credential is never in a URL, and a
  request with another query is refused, the query not said back. A field the route does
  not name is refused. Any method but the route's own is 405.
- **What it answers.** JSON. A success is the route's result with status 200. A refusal is
  the contract's fields, `code`, `reason`, `now`, `next`, `retry` (and `details`), with a
  status that fits the code: `req.*` 400, `needs.*` and `unavailable.credential` 412,
  `unavailable.*` 503, `conflict.*` 409, `auth.*` 422.
- **What is kept.** One line in the record, `msg=control route=/control/save ms=… status=…`,
  with `refused=<code>` when it was refused. Never the body, a reason, a path or a header.

### `POST /control/save`

Commit what the tree holds and push the workspace's own branch (or, where the setup named a
`save_branch`, that ref and never the branch: a save is not reviewed work), so that work
outlives its host: an embedder calls it before it stops the machine and on a cadence, and a
new host is rebuilt from the remote alone.

```
POST /control/save
{"reason": "the host is stopping",
 "credential": {"remote": "https://github.com/acme/app.git", "token": "<bare token>",
                "operations": ["git_push"], "expires_at": "2026-12-15T10:00:00Z"}}
```

- `reason` (optional, one line of at most 200 bytes, default `a save`) is in the
  checkpoint's message, `checkpoint (the host is stopping)`.
- `credential` is the same object, judged by the same checks, as the one a tool call
  carries in its `_meta` (`docs/workspace-1.md` §3.7): the workspace's own remote, a bare
  token, an end within `git.caller_credential_max_life`, and `operations` that include
  `git_push`. It is accepted only where the daemon takes the caller's credential
  (`git.caller_credential: true`). Where the daemon holds its own (`git.credential`,
  `git.credential_file`, the keychain) it uses that, and a `credential` in the body is
  refused (`req.invalid.params`, `details.field` `credential`) with nothing done. It is in
  no URL, no log line, no answer, no refusal and no file; the same search the caller's
  credential passes (`daemon/control_test.go`) finds none.

What a save does, in order, while holding the one lock saves share (a second save waits
for the first, and says so in the log; a `git_commit` made at the same moment is held off
by git's own index lock, as a checkpoint is):

1. A checkpoint of a dirty tree, as `Engine.Checkpoint` makes one, with every protected path
   left out and named, **and every path the owner hides from reading (`deny_read`, the
   built-in list included) left out and counted, never named**. `Engine.Checkpoint` itself carries a
   `deny_read` path as it carries any other; a save does not, because a model's push is a
   choice and an automatic save is not.
2. A push of the branch the tree is on to the remote's branch of the same name, through the
   engine's own push (`Engine`'s `PushTo`, the embedder's path, not the model's `git_push`
   tool), which is gated as that is: the steering check, the plan, the judgement of
   protected and hidden paths. The workspace's branch is the one its tree is on when the daemon starts
   (a daemon started on a detached head has none, and every save is refused, saying so); the
   tree's head must be on it, and a head on another, or on none, is refused with nothing
   committed.
   Where the setup named a `save_branch` the push goes to that ref instead (`HEAD` to
   `refs/heads/<save_branch>`, judged against what the remote has there, never forced), and the
   workspace's branch is not written, not even to be created. It never forces, and takes no branch from the request, so it is no general push. It
   needs a credential and not `git.push: branch`: a workspace whose model may push nothing
   (`git.push: none`, no `git_push` listed) is still saved by its embedder. Snapshot refs
   (`refs/workspace/*`) are not sent: they hold whole trees, untracked files included, and
   are hidden by design. The remote gets the branch and nothing else.

**The result**, 200:

```
{"saved": true, "branch_saved": true, "branch": "work/1", "head": "<commit>", "checkpoint": true, "pushed": true,
 "left_out": [{"path": ".husky/pre-commit", "change": "added", "why": "..."}],
 "left_out_hidden": 0,
 "left_out_total": 1,
 "not_saved": ["<path> (<change>): <why>", "ignored files: ...", "the snapshots ...", "..."]}
```

`branch_saved` is that the remote's branch is at `head`; where the answer has `save_branch` (the
setup named one), it is that ref, which `save_branch` names, that is at `head`, and `branch` is still
the workspace's own, which the save did not write. `save_branch` is absent where the save went to the
branch. `saved` is more: that, besides,
**nothing was left out and the tree changed
by nothing after the checkpoint** (after the push the tree is read again; a process still
running, or another call, may have written: `changed_during` counts such paths and `not_saved`
says so). A save that left a protected or hidden path in the tree is
`branch_saved: true, saved: false`, so an embedder about to destroy a host does not read
`saved: true` over files that will be lost; it reads `left_out` and `not_saved` first. `checkpoint` is whether a commit was made
and `pushed` whether anything was sent, so a clean tree that is already on the remote is
`saved: true, checkpoint: false, pushed: false` (with nothing left out): a result, not a refusal, and a repeat reads
as done. `left_out` names at most 20 protected paths, `left_out_hidden` counts the paths the owner
hides from reading (never named), and `left_out_total` says how many in all. `not_saved`
is what a new host would not have, in words to relay: each left-out protected path by name (at most 20,
then how many more), repeated from `left_out`, and the hidden ones as a count, so that `saved` and `not_saved` alone are
enough, and
always the classes that never travel: ignored files (build output, installed
dependencies), the snapshots, running processes and their output, and the record of
answered call ids.

**The refusals.** Each carries `result` beside its fields, the same shape, saying what the
save had done before it was refused.

| Code | When | `retry` |
|---|---|---|
| `req.invalid.params` | the body, the reason, a query, or a credential that does not fit (`details.field` names the part), or a credential where the daemon takes none; nothing was done | no |
| `needs.credential` | no credential in the body and the remote asked for one, or it refused the one it had; the local commit is kept and the result says so | no |
| `unavailable.credential` | the credential has ended by the daemon's clock | yes |
| `unavailable.remote` | the remote could not be reached, or the workspace has no remote; the local commit is kept | yes (no, with no remote) |
| `conflict.git` | the remote's branch moved: `now` says both heads, and how many commits each has that the other lacks only where the remote's commit is already in the repository (a save fetches nothing, so otherwise it says the count is not known), the local checkpoint is kept, nothing is merged, rebased or forced; or the tree could not be committed (git's own words, as for any commit); or the repository's own configuration steers a push, or the tree is on no branch | no (yes where git says a retry may help, an index lock) |
| `auth.forbidden.write` | the commits to be sent carry a protected path, or one the owner hides from reading, which the engine never sends; the reason and `details.paths` name them (this route is the embedder's) | no |

A checkpoint that cannot be made does not hold back what is committed: the earlier commits
are still pushed, and the answer is the checkpoint's refusal with `result.pushed` true and
`result.saved` false.

## As a machine's first process

On Linux, a process whose parent ends is given to the first process of its process
namespace, and when it ends it stays in the process table, a dead entry, until that
process waits for it. A command leaves such processes: what it started in the
background, once the command's process group is killed or once it ends by itself. The
engine waits only for the processes it started, and must: a wait for any child in the
process that runs the engine would take a command's exit status from the engine, which
would lose the command's code.

So where `workspace` finds that it is the first process (pid 1, as in a container), it
becomes a small init (`reaper/`) and starts itself again, with the same arguments and
the same environment, as its one child, which serves as the daemon does anywhere else.
The init passes on to the daemon every signal it is stopped or told something with
(SIGTERM, SIGINT, SIGHUP, SIGQUIT, SIGUSR1, SIGUSR2), waits for every child it has, its
own and those given to it, and exits as the daemon did: with its code, or with 128 and
the number of the signal that ended it. The daemon's standard input, output and error
are the init's; the init writes nothing unless it could not start the daemon. It runs no
engine, opens no listener and reads neither the configuration nor the token. When the
daemon has ended, the init exits, and the kernel ends whatever is left in the namespace.

Anywhere else the daemon is not the first process, and what is given to the first
process is reaped by whatever runs there: systemd under the unit (`docs/install.md`), a
container's own init (`docker run --init`, or an image whose first process reaps). A
container whose first process is neither `workspace` nor something that reaps keeps
every dead entry for its life: run `workspace serve` as the container's command, with
`exec` where a script starts it, or give it an init.

With the confinement `bubblewrap`, a command and everything it starts are in a process
namespace of their own, whose first process is bubblewrap's, and nothing of theirs is
given to the daemon's first process. With `none`, what a command leaves behind is given
to it, and the init reaps it when it ends. On macOS the daemon is never the first process.

## The record

One line on stderr for each call: the tool, the caller's id for the call when it gave
one, how long it took, and the refusal's code when it was refused. Never an argument,
never a result, never a header. A request refused for its token is a line saying where
it came from. A control route's line (`msg=control`) is its route, how long it took, its
status and the refusal's code, and nothing of its body.

And one line for each connection a command asked the daemon's proxy for to a host
outside the machine: the host, the port, and whether it was allowed, with the rule that
refused it or that the host could not be reached. So an owner can see what a project
reached, and which hosts it wanted and was refused, which is what to weigh before
adding to `allow`. **Never a path, a query, a header or a body**: for an `https`
connection the proxy never sees them, and for a plain one it does not write them. A
connection to one of the workspace's own ports is not recorded. Which command a
connection was for is not known to the proxy and is not said.

```
msg=connection host=registry.npmjs.org port=443 allowed=true
msg=connection host=github.com port=443 allowed=false why="the host is not allowed"
```

`deploy/session-report.sh` counts both by host. When the daemon stops it says once
more, in one line, every host that was asked for and refused since its start, with how
many times.

A caller is told too, where it looks. A command's result carries `refused_hosts`, the
hosts that were refused while it ran, whether it failed or not, and says what the
workspace does reach and that trying again does not help. `workspace` reports the
twenty most refused since the daemon started. The proxy cannot tell which command a
connection was for: where two commands ran at once, a refusal is said in the result of
the one that ended first, with a note that it may be the other's.

## What is not here yet

- TLS on the listener, and the daemon dialling out in place of listening: the container platform
  is for a port bound to the host's loopback only ("Platform container").
- The caller's claimed name in the record (`docs/embedders.md`, need 8): the engine
  takes no identity yet.
- The systemd unit, the install page and the isolation from other users on the machine
  are the deployment's (`docs/install.md`).
