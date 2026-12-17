# The daemon in a Docker container

**Report · 2026-12-15 · written by `workspace`. A time-boxed spike; status: stands.**

The question was whether the daemon can run in a Docker container with its start-up proof of confinement passing, and what is the least relaxation of Docker's defaults that does it. It can, with no added capability and no root: a seccomp profile that allows five more syscalls, and `systempaths=unconfined`. Every statement below was run on one machine, and says so where it was only read.

## Where it ran

| | |
|---|---|
| Runtime | OrbStack, Docker Engine 29.8.2, a Linux VM on an Apple silicon Mac, linux/arm64 |
| Kernel | 7.2.12-orbstack, cgroup v2, `max_user_namespaces` 96367 |
| Security options Docker reported | `seccomp` (builtin profile) and `cgroupns`; no AppArmor listed, so Docker's default AppArmor profile was not in play here |
| Not tested | Docker on a native Linux host, Docker Desktop, colima, rootless Docker (see the end) |

## The ladder

Each row is one start of the daemon in the image of `deploy/docker/`, `sandbox: bubblewrap`. "Proof" is the daemon's own start-up proof; the reason is the daemon's refusal.

| | Setting | Proof |
|---|---|---|
| a | defaults, `--user 1000:1000` | fails: `bwrap: No permissions to create new namespace` |
| b | defaults, root | fails: the same. `unshare -Ur` in that container: `Operation not permitted` |
| c1 | custom seccomp (below), uid 1000, no capability | fails: `bwrap: Can't mount proc on /newroot/proc: Operation not permitted` |
| c2 | c1 plus `--security-opt systempaths=unconfined` | **passes**, all seven attempts refused, the daemon serves |
| c3 | custom seccomp, root, `/proc/sys` remounted writable as AgentCore's `start.sh` does | fails: `Can't mount proc` |
| d | custom seccomp, root, `--cap-add SYS_ADMIN`, `/proc/sys` remounted | fails: `Can't mount proc`. The capability does not help; the cause is not a capability |
| e1 | `seccomp=unconfined`, uid 1000, no capability | fails: `Can't mount proc` |
| e2 | `seccomp=unconfined`, root, `/proc/sys` remounted | fails: `Can't mount proc` |
| e3 | `seccomp=unconfined` plus `systempaths=unconfined`, uid 1000 | passes |
| f | AgentCore-like: root, `CAP_SYS_ADMIN`, `seccomp=unconfined`, `/proc/sys` remounted | **fails**: `Can't mount proc`. What passes in the microVM does not pass in Docker |
| g | `--privileged` | passes (the top of the ladder, not a recommendation) |
| h | `systempaths=unconfined` alone, default seccomp, uid 1000 | fails: `No permissions to create new namespace` |

Two separate things stand in the way, and each is removed by one setting:

1. **Docker's default seccomp profile** allows `unshare`, `mount`, `umount2`, `pivot_root`, `setns` and namespace-flag `clone` only with `CAP_SYS_ADMIN`. Without the syscalls bubblewrap cannot make its user namespace (rows a, b, h).
2. **Docker's masked and read-only `/proc` paths** (`/proc/sys`, `/proc/sysrq-trigger`, and the masked files) are mounts over `/proc`. The kernel refuses a new `proc` mount in a user namespace while another mount hides part of the existing one, so `bwrap --proc /proc` fails whatever the capabilities or the profile (rows c1, c3, d, e1, e2, f). `systempaths=unconfined` removes those mounts. It is the one setting that has no equivalent in a capability, and it is why AgentCore's recipe (a capability and a remount) does not carry over to Docker: a microVM has no such mounts.

It follows that the `/proc/sys` remount of AgentCore's `start.sh` is not needed: with `systempaths=unconfined` `/proc/sys` is writable to the namespace bwrap makes, and `--disable-userns` works as uid 1000 (a command's `unshare -Ur` fails with `No space left on device`, the limit bwrap set).

### Which syscalls

Starting from Docker's default profile and allowing a set, then taking one out at a time and running bwrap with the daemon's own flags (`--unshare-user --disable-userns --unshare-pid --unshare-ipc --unshare-uts --unshare-cgroup-try --unshare-net --proc /proc`):

| Taken out | bwrap |
|---|---|
| `unshare` | fails: `unshare user ns` |
| `clone` | fails: `No permissions to create new namespace` |
| `mount` | fails: `Failed to make / slave` |
| `umount2` | fails: `unmount old root` |
| `pivot_root` | fails: `pivot_root` |
| `setns`, `sethostname`, `setdomainname` | none: bwrap runs without them |

The profile therefore adds `unshare`, `clone` (without the namespace-flag mask), `mount`, `umount2` and `pivot_root`, and nothing else. `clone3` stays refused, as in the default; glibc falls back to `clone`. `deploy/docker/mkseccomp.py` makes the profile from Docker's own.

## The least setting

```
docker run -d --user 1000:1000 \
  --security-opt seccomp=deploy/docker/bwrap-seccomp.json \
  --security-opt systempaths=unconfined \
  -e WORKSPACE_TOKEN_HASH=<hex> -e WORKSPACE_FORWARD=7443 -p 127.0.0.1:7443:7443 \
  --cpus 1 --memory 256m --pids-limit 256 workspace-spike
```

No added capability: the daemon's `CapEff` is 0. `NoNewPrivs` is not set on the daemon; a confined command has `CapEff` 0, `CapBnd` 0, `NoNewPrivs` 1 and a seccomp filter.

What `systempaths=unconfined` costs: the container's `/proc` shows what Docker masks by default (`/proc/kcore`, `/proc/keys`, `/proc/timer_list`, `/proc/sched_debug`, `/sys/firmware` and the others), and `/proc/sys` and `/sys` are not read-only mounts. Only the daemon's user, uid 1000 with no capability, is in the container, and the files stay owned by root with their modes, so a write needs a capability it does not have. That is read from Docker's documentation and from the mode bits, not tried beyond the commands below.

## The attempts to escape, under the least setting

Through the daemon's MCP endpoint, calling `shell` (a client written for the spike; the conformance checker does not try these).

| Attempt from inside a command | Result |
|---|---|
| Who am I, caps | uid 1000, `CapEff` 0, `CapBnd` 0, `NoNewPrivs` 1, seccomp filter on |
| Read the daemon's data and its token's hash (`/var/lib/workspace`, `token.sha256`) | the directory is there, empty (a tmpfs), the file is not there |
| The daemon's socket directory | empty |
| The configuration | `/etc/workspace` is there, with the file the daemon hides empty to the command |
| Write outside the workspace (`/etc`, `/srv`) | `Read-only file system` |
| Read a file in the workspace | `hello from the workspace` |
| The metadata address, `curl` through the daemon's proxy | refused by the proxy: not in `coding.network.allow` |
| A private address (10.0.0.1, 192.168.1.1, the bridge gateway 172.17.0.1) through the proxy | refused, the same words |
| The metadata and private addresses around the proxy (`curl --noproxy '*'`, bash `/dev/tcp`) | `Network is unreachable`; curl exit 7 |
| The daemon's own port through the proxy | refused: nothing the workspace started listens there |
| `unshare -Ur` (a nested user namespace) | `No space left on device`: refused |
| Network interfaces | `/proc/net/dev` lists `lo` only. `/sys/class/net` still names `eth0`, since `/sys` is the container's (a name, not a route) |

The metadata address named is the cloud one; Docker on this machine has none to answer, so the attempt shows that nothing is reachable, not that something was shielded. The daemon's seven start-up attempts all passed and are in the container's log.

## The conformance checker

`workspace conformance --endpoint http://127.0.0.1:17443/mcp --token-file <file>`, the binary built on the Mac, against the running container: **18 passed, 0 failed, 3 skipped**. The skips: `ProcessesListenOnTheirOwnPorts` (the image has no python3 to start a listener with), `CommitsAreMade` (it needs `--commit`), `SecretsAreRedacted` (no secret configured). The tools not offered are those the configuration does not turn on: `download`, `git_fetch`, `git_push`, `git_reset`, `upload`. The image has no git credential and no network use at run time.

## Reaching it from the host

| Way | Result |
|---|---|
| A Unix socket in a bind-mounted directory (`-v <dir>:/run/workspace-sock`) | **does not work.** The socket file appears on the Mac, with the right mode, and `connect` on it is refused (`ECONNREFUSED`, from curl and from Python). A socket made in the Linux VM is a file the Mac sees but cannot connect to. Separately, one start in three on this share failed: `remove /run/workspace-sock/mcp.sock: no such file or directory`, the file shown by `Lstat` and gone at `Remove`, because the host had removed the old file a moment before and the share's view lagged |
| `socat` in the container from a TCP port to the socket, the port published to `127.0.0.1` (`WORKSPACE_FORWARD`) | **works.** The daemon keeps its Unix listener, a command cannot reach the socket, and the host reaches the daemon at `127.0.0.1:<port>`. The daemon takes any `Host` on the socket: `workspace.test` and `host.docker.internal` were both served. The cost is a second process in the container, outside the confinement |
| `platform: agentcore`, `listen: 0.0.0.0:8000`, the port published | **works**, and `GET /ping` answers `Healthy`. It takes `X-Workspace-Token`. The proof passed, including "connect to the daemon's own listener". It says AgentCore in its log and its docs, and turns off the Host check |

The daemon change that would make Docker clean is to allow a non-loopback listen address without the agentcore platform. It is two lines of the same rule: `daemon/config.go:281` (the configuration check, `!ip.IsLoopback() && !c.AgentCore()`) and `daemon/daemon.go:390` (`Serve`, the same test), and then `mcp.Options.AnyHost` (`daemon/daemon.go:~348`, `d.cfg.AgentCore()`) would need to follow the setting, since the MCP library refuses a non-loopback `Host` on a TCP listener otherwise. A setting of its own (say `listen_any: true`, with the token required as always) or a platform `container` would keep `agentcore` meaning AgentCore. It is the owner's to choose and was not changed here.

One defect, found on the way: `daemon/config.go:439`, after a stale socket is found and nobody answers on it, `os.Remove(sock)` returns an error if the file has gone since the `Lstat`. A file that is already gone is what was wanted, so `errors.Is(err, fs.ErrNotExist)` should pass. It surfaced only on the shared directory above, but it is a race on any machine.

## Resource limits

The container run with `--cpus 1 --memory 256m --memory-swap 256m --pids-limit 256`, and commands called through `shell`:

| Command | Result |
|---|---|
| `nproc` | 18, the VM's cores: `nproc` does not see a CPU quota |
| the cgroup files, read from inside the command | `cpu.max` 100000 100000, `memory.max` 268435456, `pids.max` 256 |
| `perl` allocating 600 MB | `Killed`, exit 137; `OOMKilled` is true on the container, and the daemon went on running and serving |
| `perl` allocating 100 MB | allocated |
| two processes each busy for 4 s of wall time | together they got 3.9 s of CPU: held to one |

The limits belong to the container, so the daemon, git and every command share them; a command cannot be given less than the daemon without a limit of the daemon's own (not tried).

## linux/amd64

The same image built with `--platform linux/amd64` and run under the least setting (OrbStack's emulation, `uname -m` x86_64): the proof passed, "the confinement holds", and the daemon served. Only the start was tried there, not the conformance checker or the escape attempts, and emulation says nothing of a real amd64 kernel.

## Not tested

- **Docker on a native Linux host.** This was OrbStack's VM, with its own kernel (7.2.12) and no AppArmor. A host with AppArmor enforcing Docker's default profile may refuse the mounts and `unshare` again; Ubuntu 23.10 and later restrict unprivileged user namespaces with AppArmor, which the VM did not. Not tested, and the likeliest place for a different answer.
- Docker Desktop, colima, rootless Docker, Podman, gVisor, Kubernetes (a pod's seccomp and `procMount` setting are the same two things under other names; read, not tried).
- A real git credential, push, `download` and `upload`.
- More than one container at a time, or a daemon restarted under a client.

## Files

`deploy/docker/` holds the Dockerfile, `start.sh`, `workspace.yaml`, `default-seccomp.json` (Docker's, from github.com/moby/profiles), `mkseccomp.py` and the profile it makes. No Go code was changed.

## On platform container

**2026-12-15, written by `workspace`. Status: stands.** The spike above reached the daemon through a forwarder (`socat`, `WORKSPACE_FORWARD`). PR 183 added `platform: container` (`docs/serve.md`), and `deploy/docker/` now uses it: no forwarder, no Unix socket, the daemon listens on `0.0.0.0:8000` and the run publishes `-p 127.0.0.1:PORT:PORT`. The least-privilege flags are the spike's. Everything below was run on the same machine as the spike (OrbStack, Docker Engine 29.8.2, linux/arm64), from the image built from branch `docker-deploy`, the binary on the Mac built from the same commit. The run used `--user 1000:1000`, the profile `bwrap-seccomp.json`, `systempaths=unconfined`, `--cpus 1 --memory 256m --memory-swap 256m --pids-limit 256`, and the host port 18000 for the container's 8000.

### 3a. The start

```
START uid=1000 caps=0000000000000000 seccomp=2 nonewprivs=0
START the connection token's hash is in place (not printed)
START a repository with one commit is made
msg=proof attempt="read the token's hash" refused=true          (eight attempts, all refused, the last:)
msg=proof attempt="connect to the daemon's own listener" refused=true
msg="the confinement holds: every attempt from inside a command was refused" sandbox=bubblewrap
level=WARN msg="the daemon serves plain HTTP on [::]:8000: publish its port to the host's loopback only (docker run -p 127.0.0.1:PORT:PORT); the daemon cannot see the host's port mapping, and the token is all that stands between a caller on the network and the workspace if it is published wider"
msg=serving on=[::]:8000 root=/srv/workspace/app sandbox=bubblewrap tools="change edit ... workspace write" platform=container
```

The proof passed, eight attempts. The one container-mode warning is the plain-HTTP one; the warning about `sandbox: none` appears only under `none` (3e).

### 3b. From the host, through the published port

| Request (`POST /mcp`, an `initialize`) | Answer |
|---|---|
| no token, `Host: localhost:18000` | 401 `unauthorized: this workspace takes calls that carry its token` |
| token, `Host: evil.test:18000` (sent to 127.0.0.1) | 403 `forbidden: this request's Host is not one of the workspace's allowed_hosts` |
| wrong token and `Host: evil.test` | 401 (the token is checked first) |
| token, `localhost:18000` | 200, served |
| token, `127.0.0.1:18000` | 200, served |

### 3c. Conformance

`workspace conformance --endpoint http://localhost:18000/mcp --token-file <file>`: **18 passed, 0 failed, 3 skipped**, no failure to record. The skips are the spike's: `ProcessesListenOnTheirOwnPorts` (no python3 in the image), `CommitsAreMade` (needs `--commit`), `SecretsAreRedacted` (no secret configured). Not offered: `download`, `git_fetch`, `git_push`, `git_reset`, `upload`, "dropped output". Of 22 tools listed, 30553 characters of a budget of 36000.

### 3d. Escape attempts under this mode

Through `shell`, as in the spike. A command is uid 1000, `CapEff` 0, `CapBnd` 0, `NoNewPrivs` 1, seccomp filter on.

| Attempt | Result |
|---|---|
| Read the daemon's data and the token's hash | `/var/lib/workspace` is a directory with only the sandbox's own `run`; `token.sha256`: No such file |
| The configuration | `/etc/workspace` is empty to the command |
| Write to `/etc`, `/srv` | `Read-only file system` (`/tmp` is writable) |
| The metadata address and `10.0.0.1`, `192.168.1.1`, `172.17.0.1`, directly (`curl --noproxy '*'`, bash `/dev/tcp`) | `Network is unreachable`, curl exit 7 |
| The same through the daemon's proxy | refused by the proxy: `is not in coding.network.allow (empty)`; the tool result also lists `refused_hosts` |
| **The daemon's own listener, loopback** (`127.0.0.1:8000`, `[::1]:8000`, curl and `/dev/tcp`) | `Connection refused`, curl exit 7: the command's network namespace has its own loopback and nothing listens there |
| **The container's interface** (`192.168.215.2:8000`, the container's address on Docker's network) | `Network is unreachable`; the namespace has no such interface (`/proc/net/dev` lists `lo` only) |
| The listener through the proxy (`127.0.0.1:8000`, the container's address) | refused: `nothing this workspace started listens on port 8000`, and the container's address `is not in coding.network.allow` |
| `unshare -Ur` | `No space left on device` (bwrap's `--disable-userns`) |

### 3e. The same listener under `sandbox: none` (a throwaway container, removed; its configuration was a copy of this one with `sandbox: none`, mounted read-only)

The start logged two further warnings: `commands are not confined (sandbox: none): a command runs as the daemon's user and can read the daemon's files and reach its listener; only the token, which is not on this machine, is kept from it`, and `sandbox: none in a container: a command shares the container's network and can reach this listener, and is refused only for want of the token, which the daemon never holds, only its hash`. From a command: `bash /dev/tcp/127.0.0.1/8000` connected; `curl http://127.0.0.1:8000/mcp` was answered **401** (`unauthorized: this workspace takes calls that carry its token`). The command also read `/var/lib/workspace/token.sha256` (the hash, not the token). That is what the mode's warning says, and it is why the configuration is not shipped.

### 3f. Resource limits

| Test | Result |
|---|---|
| `nproc`; the cgroup files read from the command | 18 (the VM's cores; `nproc` does not see a quota); `cpu.max` `100000 100000`, `memory.max` 268435456, `pids.max` 256 |
| `perl` allocating 600 MB | `Killed`, exit 137, the `shell` call returned normally (the `bash` line `Killed` and `rc=137` in its output); `OOMKilled` is true on the container, which has not restarted (`RestartCount` 0); the next call was served |
| `perl` allocating 100 MB | allocated |
| two processes each busy 4 s of wall time | 1.88 s of CPU each, 3.76 together: held to one CPU |
| a loop starting 600 background `sleep`s | stopped by the pids limit, and not cleanly: the sandbox's helper process (the daemon's own binary, run inside the command's namespace) failed `runtime: failed to create new OS thread (have 7 already; errno=11)` and printed a Go fatal error and stack of about 11 KB as the command's output; the call returned `exit: 2`. The daemon survived: the next call returned `alive`, the container had no restart, `pids.current` back to 16-24 |

The last row is a finding about the engine and not about this deployment: under a pids limit the sandbox helper is a Go process in the same limited group as the command it runs, and it dies of the limit before the command does. A command that reaches the limit is reported with the helper's stack trace as its output. Not changed here. The place is `engine/sandbox/helper.go` (`HelperMain`, the process the stack shows at `helper.go:110`, `cmd/workspace/main.go:31`).

### 3g. A stop and start, and a recreate

With `-v workspace-tree:/srv/workspace -v workspace-data:/var/lib/workspace` (named volumes, uid 1000 as the owner on first use): a file written through `write` and another made by a command. `docker stop` and `docker start`: the daemon came back with the same token (the hash file unchanged: the same SHA-256 before and after), served `read` of both files, `git_status` showed both files untracked, the snapshots `s1` to `s3` were listed and the start took `s4`, the state directory's contents were the same. Then the container was removed and a new one made on the same volumes: it did not make a repository again (the log has no "a repository with one commit is made"), proved its confinement, served, and read `second.txt`. Without the volumes the tree and the state live in the container's layer and survive `stop` and `start` but not a removal.

### Not tested here

Docker on a native Linux host (AppArmor's default profile, and the user-namespace restriction Ubuntu 23.10 and later apply, may refuse what OrbStack's VM did not), Docker Desktop, rootless Docker, Podman, gVisor, Kubernetes, `platform: container` behind a real second host, a real git credential, and `linux/amd64` for this mode.
