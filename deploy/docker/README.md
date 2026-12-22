# The daemon in a Docker container

The daemon runs in a container as an unprivileged user with no added capability, its
confinement of commands (bubblewrap) intact and its start-up proof passing. It uses
`platform: container` (`docs/serve.md`, "Platform container"): it listens on the
container's interface and the run publishes the port to the host's loopback. The
evidence is in `docs/notes/2026-12-15-report-docker-spike.md` (the spike, and the section
"On platform container" for this deployment).

| File | What it is |
|---|---|
| `Dockerfile` | the binary built in a Go stage; the daemon on Ubuntu 24.04 with bubblewrap, git, curl; runs as uid 1000 |
| `start.sh` | the entrypoint: the token's hash from `WORKSPACE_TOKEN_HASH`, a repository of one commit if the workspace has none, then the daemon |
| `workspace.yaml` | the configuration: `platform: container`, `listen: 0.0.0.0:8000`, `sandbox: bubblewrap`, the default `allowed_hosts` |
| `workspace.setup.yaml` | the same with `setup: first_call` and no repository: used where `WORKSPACE_SETUP=first_call` (see "Placing the workspace at the first call") |
| `default-seccomp.json` | Docker's default seccomp profile, the base of the next file (see "The seccomp profile") |
| `mkseccomp.py` | makes `bwrap-seccomp.json`: the default, with `unshare`, `clone`, `mount`, `umount2` and `pivot_root` allowed without a capability |
| `bwrap-seccomp.json` | the result |

## Placing the workspace at the first call

With `-e WORKSPACE_SETUP=first_call`, `start.sh` makes no repository and starts the daemon
on `workspace.setup.yaml`: the root is an empty directory and the embedder's `PUT
/control/setup` places the workspace in it (the remote, the branch, the author and a
credential made for the remote), then `GET /control/status?wait=25s` until it says `ready`
(`docs/serve.md`, "Setup at first use"). The confinement stays this image's: a spec cannot set it.

## Build and run

From the repository's root:

```
deploy/docker/build.sh workspace-docker       # stamps the daemon with this checkout's version (--release: a tag's tree only)

TOKEN=wst_$(openssl rand -hex 24)          # keep it; the container holds only its hash
docker volume create workspace-tree; docker volume create workspace-data
docker run -d --name workspace --user 1000:1000 \
  --security-opt seccomp=deploy/docker/bwrap-seccomp.json \
  --security-opt systempaths=unconfined \
  -e WORKSPACE_TOKEN_HASH=$(printf %s "$TOKEN" | shasum -a 256 | cut -d' ' -f1) \
  -v workspace-tree:/srv/workspace -v workspace-data:/var/lib/workspace \
  -p 127.0.0.1:8000:8000 \
  --cpus 1 --memory 256m --memory-swap 256m --pids-limit 256 workspace-docker
docker logs workspace            # "the confinement holds", then "serving ... platform=container"
```

On Linux `shasum` may be `sha256sum`. The image's architecture is the Docker host's; add
`--platform linux/amd64` to build the other. The build refuses to run without the version (a daemon that says `dev` is
refused by a node that requires the Workspace version it links), which is why it is built by the script and not by `docker build`.

What each flag is for:

- `--user 1000:1000` and no `--cap-add`: the daemon and its commands have no capability.
- `--security-opt seccomp=...`: Docker's default profile does not let an unprivileged
  process make a user namespace, which bubblewrap needs (see below).
- `--security-opt systempaths=unconfined`: Docker mounts over parts of `/proc`, and the kernel
  refuses a new `proc` mount in a user namespace while another mount hides part of the
  existing one, so bubblewrap's `--proc /proc` fails without it. It exposes what Docker masks
  (`/proc/kcore`, `/proc/keys`, `/sys/firmware`...); with no capability a write to them is
  still refused.
- `-p 127.0.0.1:8000:8000`: always the host's loopback. The daemon serves plain HTTP and
  cannot see the port mapping; `-p 8000:8000` would put the token alone between the network
  and the workspace.
- `-v ...`: a named volume for the workspace (`/srv/workspace`) and for the daemon's data
  (`/var/lib/workspace`: its state, snapshots and the token's hash), so that a removed and
  recreated container finds both. Without them they live and die with the container.
- `--cpus`, `--memory`, `--pids-limit`: limits of the container, shared by the daemon, git and
  every command. A command that exhausts the process limit stops there, and says so: the
  sandbox's helper makes its threads before the command starts, so it survives, and if it
  does not, the call is refused as `limit.processes` with what the command printed before
  (never the helper's stack). The daemon goes on. `nproc` in a command still reports the
  host's cores, not the CPU quota. Each running command holds about ten more of the container's
  pids for its sandbox helper, so size `--pids-limit` for what the workspace allows at once:
  at most 8 processes (`MaxProcesses`, 4 of them commands a call waits on, `MaxCommands`), each
  about 14 (helper 11, bubblewrap, bash) is about 112, plus the daemon and git (about 30), plus
  what the commands themselves fork. Recommended floor: 256 (the value tried here); below 160 a
  full workspace cannot run its commands.

## Use

The endpoint is `http://localhost:8000/mcp` with `Authorization: Bearer $TOKEN`. A Host other
than `localhost`, `127.0.0.1` or `::1` is answered 403 (`allowed_hosts` in `workspace.yaml`
replaces the list). To check it:

```
printf %s "$TOKEN" > token.txt
workspace conformance --endpoint http://localhost:8000/mcp --token-file token.txt
```

To serve your own repository, mount it where `root` points (`-v /path/to/repo:/srv/workspace/app`,
owned by uid 1000) or change `root` in `workspace.yaml`. `start.sh` makes a repository of one
commit only where there is none.

Never run it with `sandbox: none` in a container you publish: a command then shares the
container's network, can connect to the listener and read the daemon's files; the daemon
warns at every start.

## The seccomp profile

`default-seccomp.json` is the default profile of github.com/moby/profiles as fetched on
2026-12-15, the profile of the Docker Engine 29.8.2 the deployment was run on (OrbStack). It
was not diffed against the engine's built-in copy. When Docker's default changes, regenerate:

```
cd deploy/docker
curl -fsSL https://raw.githubusercontent.com/moby/profiles/main/seccomp/default.json -o default-seccomp.json
python3 mkseccomp.py            # writes bwrap-seccomp.json from default-seccomp.json
```

then rebuild, run, and check that the start-up proof passes. The script removes the default's
masked `clone` rule and the `CAP_SYS_ADMIN`-gated allowance of the five names, and allows them
unconditionally; it takes extra names as arguments. If the start fails with `bwrap: ...`, the
log says which call was refused.
