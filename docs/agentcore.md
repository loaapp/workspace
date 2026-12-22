# The daemon in Amazon Bedrock AgentCore Runtime

How the daemon is built and run as a container of AgentCore Runtime, and what its
confinement can and cannot use there. The image is `deploy/agentcore/`; the daemon's
setting is `platform: agentcore` (`docs/serve.md`, "Platform agentcore").

**What is verified, and what is not.** Nothing on this page has been checked against a live
runtime with this image. The facts about the microVM come from one experiment, run on
2026-11-20 with the daemon at v0.12.0 and a different image
(`docs/notes/2026-11-20-report-agentcore-experiment.md`); they are marked *unverified (E)*
below. Facts about AWS's service limits and regions come from AWS's documentation as it was
read on 2026-12-17, not from a measurement, and are marked *unverified (D)*. What the image does
on a local Docker engine is checked by its test and is marked *tested locally*. The first
measurements in the owner's own account will confirm or correct each *unverified* line.

## The image

AgentCore Runtime's default is ARM64 (Graviton), and the image is `linux/arm64`
(*unverified (D)*). AWS's documentation says x86_64 is offered on the newer platform version in
a subset of regions; the list was not read, so `build.sh --platform linux/amd64` builds that
variant for a runtime known to take it and nothing else relies on it. `deploy/agentcore/build.sh`
builds it from a checkout into the local Docker engine and prints its size. It pushes nothing
and calls no cloud service.

```
deploy/agentcore/build.sh                     # with the Rust toolchain
deploy/agentcore/build.sh --toolchain none    # lean: no Rust
deploy/agentcore/build.sh --test              # the image's test (below)
# or, by hand, from the repository's root:
docker buildx build --platform linux/arm64 --load -f deploy/agentcore/Dockerfile -t workspace-agentcore:dev .
```

The Dockerfile takes `--build-arg TOOLCHAIN=rust|none` (default `rust`) and
`--build-arg RUST_VERSION=<x.y.z>` (default `1.100.1`; a version other than the default needs
`RUST_SHA256_ARM64` and `RUST_SHA256_AMD64` given too, or the build refuses the tarball). The Go
stage cross-compiles the daemon on the builder's own architecture, so an arm64 build on another
machine needs emulation only for the stages that run commands (`apt`, the Rust installer).

Tags are `workspace-agentcore:<git describe>-<toolchain>-<arch>`, for example
`workspace-agentcore:v0.13.1-rust1.100.1-arm64` and `workspace-agentcore:v0.13.1-lean-arm64`.

| Variant | What it holds | Size on disk (arm64, uncompressed) |
|---|---|---|
| `none` (lean) | Ubuntu 24.04, git, bash, curl, bubblewrap, the daemon | about 275 MiB |
| `rust` | the above, with `build-essential`, `pkg-config`, `libssl-dev`, `protobuf-compiler`, `cmake`, and Rust from its standalone installer at the pinned version (`rustc`, `cargo`, `rustfmt`, `clippy`) under `/opt/rust`, root-owned | about 1.4 GiB |

The sizes were read on the builder's machine once (*tested locally*: not asserted by any
test). The Rust variant was built and its `cargo build` of a new program run on arm64; the amd64
build of it was not run. AWS's documented limit for an image is 10 GB compressed on the newer
platform version and 2 GB on the older one (*unverified (D)*); both variants are under the
smaller figure before compression. The limit is the runtime's and is not checked here.

**What is pinned, and what is not.** The two base images are pinned by digest (the tag is in a
comment beside it), the Rust installer by its version and SHA-256, and the daemon is built from
the checkout, its modules verified by `go.sum`. The apt packages are not pinned, so a build is not
bit-for-bit reproducible: two builds on different days can hold different package versions. The
image records what it holds in `/usr/share/workspace-image/packages.txt` (every package and its
version) and `toolchain.txt`.

Nothing is downloaded into the image without a pinned version and, where a checksum is
published, a check of it. The image holds no cloud client and reads no secret: the connection
token's hash is the runtime's variable `WORKSPACE_TOKEN_HASH`, and the daemon is started with an
empty environment, so none of the credentials a runtime injects reaches it or a command it runs
(*tested locally* with made-up values of the AWS SDKs' credential variables; which of them
AgentCore sets in a container is *unverified (D)*).

The configuration gives commands `PATH=/opt/rust/bin:/usr/local/bin:/usr/bin:/bin`, so a
command finds `cargo`; a lean image has no such directory, which is harmless. Cargo's
registry and caches go in the home the engine gives a command.

With `WORKSPACE_SETUP=first_call` (the default) the proof of the confinement comes with the
placement, not at the start. If it fails, the daemon does not exit: it refuses tool calls, the
status says `failed`, and `GET /ping` still answers `Healthy`. Whoever places the workspace must
read the status.

## What the confinement can use inside the microVM

AgentCore runs a session in a Firecracker microVM. The experiment found, inside it
(*unverified (E)*: a different image and daemon version, not this one on a runtime):

| | |
|---|---|
| Kernel | Linux 6.1 (Amazon Linux 2023), aarch64 |
| The container | root, with `CAP_SYS_ADMIN`, no seccomp filter, `NoNewPrivs` set, user namespaces allowed |
| `/proc/sys` | mounted read-only |
| The metadata address | answers an unconfined process; unreachable from inside bubblewrap |

So, for the daemon (all *unverified (E)* unless said otherwise):

- **Bubblewrap works**, with `--unshare-all`, as root and as uid 1000. That is the daemon's
  confinement of commands and what its start-up proof tries; with `sandbox: bubblewrap`
  a daemon that cannot confine does not start (or, with `first_call`, does not place).
- **`/proc/sys` is made writable** by the entrypoint (`mount -o remount,bind,rw /proc/sys`)
  before the daemon starts, because bubblewrap's `--disable-userns` writes
  `/proc/sys/user/max_user_namespaces`. This needs the root and the capability the microVM
  gives and a local Docker container does not: on a local engine the remount finds nothing to
  remount and the entrypoint says so and goes on (*tested locally*; the local run does not
  reproduce the read-only mount).
- **The daemon drops to uid 1000** with no capability, an empty bounding set, no new privileges
  and an empty environment before it starts; the root and `CAP_SYS_ADMIN` are the entrypoint's
  alone (*tested locally*: uid, `NoNewPrivs` and the environment of process 1).
- **Commands cannot reach** the daemon's data, its token's hash, its secrets directory's
  contents, the metadata address (through the daemon's proxy it is refused; around it there
  is no route) or the container's own port. The experiment checked these by calling the shell
  tool; no test of this image does, except that a command's environment holds no
  credential (*tested locally*).
- **Seatbelt, seccomp profiles, Docker's `--cap-drop`, `--pids-limit`, `--memory` and
  `--security-opt` do not exist there.** `deploy/docker/` leans on them; AgentCore starts the
  container and the image sets none of them. The `bwrap-seccomp.json` profile of the Docker
  deployment is not used, because there is no seccomp filter to loosen.
- **A command's own limits** are the daemon's (`shell` limits and `MaxProcesses`), not a
  container's.
- **That AgentCore forwards `PUT /control/setup`, `GET /control/status` and `POST /control/save`**
  to the container, as it does `GET /ping` and the MCP POST, has not been measured. Until it
  has, the first-call carrier is not known to work there.

## What the boundary is

The microVM, not the container's flags, is the outer boundary here. It separates one session
from another and from AWS's machinery. It does not separate a command from the daemon in
the same microVM, and the experiment's report quotes AWS's security documentation as saying code
in the microVM can reach the execution role's credentials at the metadata address (*unverified
(D)*: the quotation is the report's, not re-read). The daemon's bubblewrap confinement and its
egress proxy are what keep a command away from the push credential, the token and the role's
credentials; that is why the start-up proof is not optional there. The image is not a security
boundary of its own and nothing in its Dockerfile should be read as one.

## Testing the image

`deploy/agentcore/image_test.go` is behind the build tag `agentcore_image`: `go test ./...` does
not run it, and **CI does not run it yet: the image is not tested in CI.** A CI job for it needs
Docker on an arm64 runner and is a later decision. To run it, on a machine with a Docker engine
that runs `linux/arm64`:

```
deploy/agentcore/build.sh --test
```

It builds the lean image with `build.sh` (a few minutes the first time), starts it with its real
`start.sh` as AgentCore starts a container (root, `CAP_SYS_ADMIN`, no seccomp filter, no AppArmor
profile), with made-up cloud credential variables set, and checks that: in `local` mode the daemon prints
"the confinement holds", serves, answers `/ping`, runs as uid 1000 with no new privileges and
holds no credential in its environment or a command's; in `first_call` mode it serves and answers
`/ping` with no credential; and without the token's hash the entrypoint stops, saying so.
Docker's `/proc/sys` and `NoNewPrivs` are not AgentCore's, so the local run emulates the runtime and
does not reproduce it. The Rust variant is not built by the test.
