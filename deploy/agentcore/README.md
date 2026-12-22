# The daemon in Amazon Bedrock AgentCore Runtime

A container image of the Workspace daemon for AgentCore Runtime, which serves an MCP
server on port 8000 with nothing in front of it. The daemon's `platform: agentcore`
(`docs/serve.md`) sets what AgentCore needs; the report of the experiment this comes from
is `docs/notes/2026-11-20-report-agentcore-experiment.md`.

AgentCore starts containers before a session claims them, so nothing that belongs to a
session can be read at the boot. The image reads no secret and holds no cloud client: the
script places nothing (no remote, no push credential, no clone), and the daemon, on
`workspace.setup.yaml`, takes its workspace from the embedder's first call,
`PUT /control/setup` (`docs/serve.md`, "Setup at first use"). Whether AgentCore forwards
`/control/*` to the container, as it does `GET /ping` and the MCP POST, has not been
measured, and until it has this carrier is not known to work there.

## Build

From the repository's root; nothing is pushed:

```
deploy/agentcore/build.sh                      # linux/arm64, with a pinned Rust toolchain
deploy/agentcore/build.sh --toolchain none     # lean: no Rust
docker buildx build --platform linux/arm64 --load -f deploy/agentcore/Dockerfile -t workspace-agentcore:dev .
```

The script tags `workspace-agentcore:<git describe>-<toolchain>-<arch>` and prints the
image's size. `deploy/agentcore/build.sh --test` runs the image's test (below). `docs/agentcore.md` has the variants, their sizes and what the
confinement can and cannot use inside AgentCore's microVM. Push the image to a private
ECR repository yourself.

## What the runtime needs

- Protocol: MCP.
- Request header allowlist: `X-Workspace-Token`. AgentCore does not pass `Authorization`
  on with SigV4, so the daemon takes its token in this header.
- Environment: `WORKSPACE_TOKEN_HASH`, the connection token's SHA-256 in lowercase hex, a
  variable of the runtime (a hash is no credential, but every session of the runtime has
  it). `WORKSPACE_SETUP` is `first_call`, the default, or `local`, which makes a repository
  of one commit in the image for trying it. Nothing else is read. The daemon is started
  with an empty environment, so none of the runtime's cloud credential variables reach it
  or a command.
- The execution role: pull the image and write its log group. Nothing else: the daemon
  needs no cloud credential.

## Connecting

AgentCore checks the caller's SigV4 signature, then the daemon checks the token. AWS's
`mcp-proxy-for-aws` signs the calls and sends the token:

```
mcp-proxy-for-aws <runtime's invocation URL> --header X-Workspace-Token=<token>
```

One connection of the proxy is one session, and one microVM.

## The test

`image_test.go` builds the lean image and runs its real `start.sh` as AgentCore starts a
container. It is behind the build tag `agentcore_image`, so `go test ./...` does not run it, and
CI does not run it yet: the image is not tested in CI. Run it where there is a Docker engine
that runs linux/arm64:

```
deploy/agentcore/build.sh --test
```
