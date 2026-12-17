<h1 align="center">Workspace</h1>

<p align="center">
  <em>A place for an agent to work on code without living there.</em>
</p>

<p align="center">
  <a href="#what-is-workspace">What is it?</a> ·
  <a href="#security-model">Security model</a> ·
  <a href="#install-from-source">Install</a> ·
  <a href="#quick-start-the-daemon">Quick start</a> ·
  <a href="#where-to-read">Where to read</a> ·
  <a href="#license">License</a>
</p>

---

## What is Workspace?

An agent (a coding model, a script, anything that speaks MCP) stays wherever it runs. It
reaches the workspace through a fixed set of tools over MCP: read, search, edit, run a
command, commit, push. A daemon on the machine that holds the repository does the work,
keeps the secrets, and records what happened. The tool set and its rules are a contract,
`workspace/1` ([`docs/workspace-1.md`](docs/workspace-1.md)), with a conformance checker
that runs against any server that claims to follow it.

This repository holds:

| | What it is |
|---|---|
| **The engine** | a Go library: one engine is one workspace (its files, git, confined commands, processes, snapshots) |
| **The daemon** | `workspace serve`: one workspace on a machine you own, the engine's tools served over MCP on loopback behind a bearer token |
| **The contract and its checker** | `workspace/1` as data and prose, and `workspace conformance`, which runs against any endpoint |

It holds no agent, no model and no orchestration. It is the place, not the worker. The
engine is also embedded by the Arbor runtime (`github.com/loaapp/arbor`, a runtime for
trees of actors, published separately), which imports this repository as a Go module.

## Status

Pre-release. The engine, the contract, the checker and the daemon work, on Linux and on
macOS, and are used daily by their author. Until a first stable release the contract is
edited in place; after it, it changes only by a new version (`docs/workspace-1.md`).
There is no compatibility promise before then.

## Security model

Workspace is for running a model's commands on your machine without handing the model the
machine. Read this section before you point it at anything that matters.

**What the confinement does.** Every command a tool runs goes through a sandbox: Seatbelt on
macOS, bubblewrap on Linux. The command can write inside the workspace and nowhere else; the
rest of the machine is read-only or hidden; paths you name (`deny_read`, `protect`, `hide`)
are unreadable or unwritable to every tool and every command; the network is reachable only
through a proxy that allows the hosts you list, and the default list is empty. The daemon
listens on loopback (or a Unix socket) and refuses every call without its bearer token,
which it keeps only as a hash. Credentials stay with the daemon: a git token is used for a
fetch or a push and is never put in a command's environment, a result or a log, and values
a command prints that match a secret are redacted. Every call is recorded (the tool, who,
the outcome; never an argument's content). A start-up proof of the confinement runs before
the daemon serves, and the daemon refuses to start where it fails.

**What it does not do.** It is not a virtual machine. A command runs on the host's kernel,
so a kernel or sandbox escape is an escape. It does not defend against someone who already
has your login on the machine, or root. A host you put on the allow list is open to the
whole workspace's commands, and what a command can read it can send there. A secret you
choose to expose to commands (`exposed`) is, by your choice, readable by them. The token is
a password for the daemon: anyone who has it can use every tool.

**Stated limits.**

- On macOS under Seatbelt a command can read another process's environment, so the
  environment values of a background process are readable by every other command of the
  workspace. Under bubblewrap they are not. Do not put a value in a process's environment
  that one command must keep from another.
- A symlink that is tracked in the repository shows its target string in a diff. The
  string is the file's content, and it may name a path you would rather not show.
- With the sandbox off (`sandbox: none`) on a normal Mac, a program of the system's own
  that a command detached (started in a process group of its own, such as `/bin/bash` or
  `perl` run through `setsid`) can outlive the command, and the workspace's close. The
  engine finds a leftover process by a marker in its environment, and macOS (with System
  Integrity Protection on) does not show a system program's environment. Under Seatbelt
  with a cgo build, and under bubblewrap, the engine finds and ends such a process by
  other means. `none` is for a machine you do not need protected from the commands.
- The Docker deployment (`deploy/docker/`) has been verified on OrbStack only. Other Docker
  hosts may need other seccomp or `/proc` settings.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Install from source

Go 1.27 or later, and git. For the confinement: bubblewrap 0.8 or later on Linux (with
unprivileged user namespaces), nothing more on macOS.

```
git clone https://github.com/loaapp/workspace.git
cd workspace
go build -o workspace ./cmd/workspace
./workspace --version
```

There are no binary releases yet; they are planned, and the release workflow
(`.github/workflows/release.yml`) will make them from a tag. Until then,
[`docs/getting-started.md`](docs/getting-started.md) shows how to pack a build the way a release is packed and
install it; the release build's flags are in `docs/install.md`, "The binary".

## Quick start: the daemon

The full path, with a token for pushing, is [`docs/getting-started.md`](docs/getting-started.md).
The shortest one, on a machine with a clone you want an agent to work in:

```
./workspace token new --config workspace.yaml     # prints a token once; the daemon keeps its hash
./workspace serve --config workspace.yaml
```

with a `workspace.yaml` such as

```yaml
root: /path/to/your/clone       # the workspace: a directory holding one git repository
data: /path/to/workspace-data   # the daemon's own state; not inside root, and short (it holds sockets)
listen: 127.0.0.1:7443
sandbox: seatbelt               # seatbelt (macOS) or bubblewrap (Linux); said, never guessed
author:                         # who the workspace's commits are by
  name: Workspace
  email: workspace@example.test
allow: []                       # hosts a command may reach; empty by default
```

Point an MCP client at `http://127.0.0.1:7443/mcp` with the token as a bearer credential.
Then check the server against the contract:

```
./workspace conformance --endpoint http://127.0.0.1:7443/mcp --token-file <file with the token>
```

Every key of the configuration is in [`docs/serve.md`](docs/serve.md); installing the
daemon as a service on a machine is [`docs/install.md`](docs/install.md).

## Where to read

| File | What it holds |
|---|---|
| [`docs/getting-started.md`](docs/getting-started.md) | From nothing to a pushed change: install the daemon, connect Claude Code, do a task |
| [`docs/design.md`](docs/design.md) | The design: what the engine is, how an agent reaches it, how credentials reach the work. Start here |
| [`docs/workspace-1.md`](docs/workspace-1.md) | The contract, and the conformance checker's table |
| [`docs/serve.md`](docs/serve.md) | `workspace serve`: the configuration and how the daemon keeps itself from the commands it runs |
| [`docs/install.md`](docs/install.md) | Installing the daemon on a machine, and proving it |
| [`docs/embedders.md`](docs/embedders.md) | What an embedder (a library user, the daemon, a hosted sandbox) needs from the engine |
| [`docs/README.md`](docs/README.md) | The index of every document |
| [`CONTRIBUTING.md`](CONTRIBUTING.md) | How to build, test and propose a change |

## License

MIT: see [LICENSE.md](./LICENSE.md).

## Author

Created by Richard Clayton.
