# The daemon in Amazon Bedrock AgentCore Runtime

A container image of the Workspace daemon for AgentCore Runtime, which serves an MCP
server on port 8000 with nothing in front of it. The daemon's `platform: agentcore`
(`docs/serve.md`) sets what AgentCore needs; the report of the experiment this comes from
is `docs/notes/2026-11-20-report-agentcore-experiment.md`.

The boot-time setup in `start.sh` is the interim. AgentCore starts containers before a
session claims them, so a secret set after the boot is not seen. With
`WORKSPACE_SETUP=first_call` the script places nothing (no remote, no push credential, no
clone) and the daemon, on `workspace.setup.yaml`, takes its workspace from the embedder's
first call, `PUT /control/setup` (`docs/serve.md`, "Setup at first use"). Whether
AgentCore forwards `/control/*` to the container, as it does `GET /ping` and the MCP POST,
has not been measured, and until it has this carrier is not known to work there.

## Build

Put the `linux_arm64` `workspace` binary of a release beside the Dockerfile, then:

```
docker buildx build --platform linux/arm64 -t <repository>:<tag> deploy/agentcore
```

AgentCore runs Graviton only. Push the image to a private ECR repository.

## What the runtime needs

- Protocol: MCP.
- Request header allowlist: `X-Workspace-Token`. AgentCore does not pass `Authorization`
  on with SigV4, so the daemon takes its token in this header.
- Environment: `WORKSPACE_REMOTE` (an https URL), `WORKSPACE_GIT_SECRET` and
  `WORKSPACE_TOKEN_HASH_SECRET` (the names of two Secrets Manager secrets: the push
  credential, and the connection token's hash as a binary secret), and optionally
  `WORKSPACE_BRANCH`. `AWS_REGION` is set by AgentCore.
- The execution role: pull the image, write its log group, and read the two secrets.
  Nothing else.

## Connecting

AgentCore checks the caller's SigV4 signature, then the daemon checks the token. AWS's
`mcp-proxy-for-aws` signs the calls and sends the token:

```
mcp-proxy-for-aws <runtime's invocation URL> --header X-Workspace-Token=<token>
```

One connection of the proxy is one session, and one microVM.
