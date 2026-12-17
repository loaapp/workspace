# The daemon inside Amazon Bedrock AgentCore Runtime

**Report · 2026-11-20 · written by `workspace`.**

The owner asked whether the Workspace daemon can run inside an AgentCore Runtime session, provisioned by a harness that runs outside AgentCore. It can. A model working through it fixed the trial calculator and pushed the fix, with the daemon's confinement holding inside AgentCore's microVM. Getting there took two changes to the daemon (PRs 161 and 162) and three things in the container. Everything that bills while idle is torn down.

It ran in a sandbox account the maintainer made for it, in us-east-1, with narrow permissions. Nothing was public: the image was in a private ECR repository, and every call to the runtime was signed with AWS SigV4.

## Why the sandbox decides it

AgentCore isolates one session from another with a Firecracker microVM. It does nothing to keep a command the model runs away from the daemon in the same VM. AWS's security page says the microVM is the only boundary, and that "any code or actor running inside the microVM can access execution role credentials by calling the metadata endpoint". Without bubblewrap, a model's command could read the GitHub token and take the runtime's AWS credentials. So the first question was whether bubblewrap runs there at all.

## Stage 1: bubblewrap runs

One session of a probe image showed:

| | |
|---|---|
| The machine | a Firecracker microVM, kernel 6.1.161 (Amazon Linux 2023), aarch64 |
| The container | runs as root with `CAP_SYS_ADMIN`, no seccomp filter, `NoNewPrivs` set, `max_user_namespaces` 32059 |
| `unshare -Ur`, `unshare -Urn`, `bwrap --unshare-all` | all succeed, as root and as uid 1000 |
| The metadata address | answers an unconfined process (401, as MMDSv2 asks for a token first); unreachable from inside bwrap |

The daemon refused to start at first: bwrap's `--disable-userns` writes `/proc/sys/user/max_user_namespaces`, and AgentCore mounts `/proc/sys` read-only. The container's entrypoint, as root, runs `mount -o remount,bind,rw /proc/sys` and then drops to the `workspace` user. With that, the daemon's eight attempts at start were all refused, and it said "the confinement holds".

## Stage 2: a real session, with a push

A Claude Code session (Sonnet) worked through AWS's signing proxy, `mcp-proxy-for-aws` 2.0.0, to the runtime. The task was the first sessions' prompt: run the tests, fix what fails, commit, push. In 15 calls and about five minutes, the model:
- ran the tests and found both faults;
- fixed `add` and the result's format;
- ran the slow suite in the background and waited on it with `process_wait`;
- committed and called `git_push`.

The commit, `08310482`, is on branch `agentcore-stage2-20261120T025057` of a throwaway repository, by the configuration's author. The push used a fine-grained token for that repository alone, which expires the next day. It went through the daemon, and the model never saw it. Neither token appears in the runtime's log or in the session's transcript; both were searched for.

What a command the model runs can reach was checked by calling the daemon's `shell` tool directly, with no model:

| From inside a command | Result |
|---|---|
| The daemon's data, its token's hash | not there |
| `/etc/workspace/config`, `/etc/workspace/secrets` | there, and empty: the daemon hides what is in them |
| The metadata address, through the daemon's egress proxy | refused: "the host is not allowed" |
| The metadata address, around the proxy | no route (curl exit 7) |
| The container's port 8000 | no route |
| Who it runs as | uid 1000, no capabilities, `NoNewPrivs` |

## Who checks the caller

Two checks, one after the other:

| Caller | What it gets |
|---|---|
| An unsigned request, or one signed by an identity without `bedrock-agentcore:InvokeAgentRuntime` | 403 from AgentCore; it never reaches the container |
| A signed request without the connection token | 401 from the daemon |
| A signed request with the connection token | served |

The connection token cannot ride `Authorization`, as it does everywhere else. With SigV4, that header carries AWS's signature, and AgentCore allows `Authorization` in a runtime's header allowlist only with its JWT authorizer ("Authorization header can be specified in requestHeaderAllowlist only when runtime is set up with customJWTAuthorizer"). A custom header named in the allowlist does reach the container, which was checked by logging the names of the headers that arrived, never their values. So PR 162 adds `token_header`: the daemon also accepts its token as the whole value of a header the configuration names, here `X-Workspace-Token`. The signing proxy sends it with `--header`, covered by the signature, and keeps its value out of the proxy's log.

## AgentCore's health check, and a long command

For an MCP server, AgentCore sends `GET /ping` when a session starts. If the server answers, it uses `GET /ping` for the rest of the session; otherwise it falls back to an MCP `ping` POST, which carries no token. A session whose ping says `{"status":"HealthyBusy"}` is not ended for idleness (15 minutes by default). PR 161 adds `GET /ping`, answered before the token check. It says `HealthyBusy` while a tool call is in flight or a background process runs, and `Healthy` otherwise, with nothing else in the answer. In stage 2, AgentCore used it.

The limits that bear on a long task:
- a synchronous request: 15 minutes;
- a streamed one: 60 minutes;
- a session: 8 hours from the microVM's start, which nothing resets.

The daemon's way of running a long command fits them. The command runs in the background, and short `process_wait` calls follow it.

## What the container needs that a machine does not

1. **`/proc/sys` made writable**, as above, before the daemon starts.
2. **A Host the daemon's MCP library accepts.** The daemon listens on loopback only, and AgentCore reaches the container on 0.0.0.0:8000. A request forwarded to loopback still carries AgentCore's `Host`, and the MCP library (go-sdk v1.8.0) refuses a non-loopback `Host` on a loopback server with 403, as its protection against DNS rebinding. nginx in the container listened on 8000 and forwarded with `Host` set to the daemon's address, buffering nothing. A daemon setting for serving behind such a host would remove it; that is not built.
3. **Setup at a session's first request, not at boot.** AgentCore keeps a warm pool: it starts containers before any session is given one, and many of them (a dozen in a few minutes of use). An entrypoint that fetched the GitHub token and cloned at boot did so before the token was stored, and the first two runs found a placeholder repository. A new runtime version replaced the pool. A real deployment would place the repository and fetch the secret when the session's first call arrives.

## How AgentCore keeps a session

AgentCore gives the session its id at MCP `initialize`, in `Mcp-Session-Id`, and ignores a session id the client sends. The signing proxy keeps that id for its connection, so one client connection is one microVM. A second connection was a new microVM without the first one's processes. A harness keeps one connection for a task, or holds the id and sends it again; the second was not tried.

## The credentials, and where they were

- The GitHub token: made by the maintainer, stored by them in Secrets Manager from their clipboard (never in this conversation), read by the container as root, and handed to `workspace secret set` on standard input. Deleted from Secrets Manager after the run, with no recovery window. It expires on its own the next day.
- The connection token: made on this machine; only its hash went to Secrets Manager. The token and the client's configuration were deleted after the run.
- The runtime's role could pull the one image, write its log group and read the two secrets. Nothing else.

## Torn down

The runtime, the images, both secrets and the runtime's log group are deleted. The local copies of both logs are kept as the evidence, searched for both tokens first. Left, since they cost nothing: the empty ECR repository and the runtime's role. The branch on a throwaway repository is left as the run's result.
