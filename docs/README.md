# The documents

One line a document: records newest first, then the references. A record was true when
written and is not rewritten; a reference is kept true as the code changes. Files written
before 2026-11-14 keep their names.

## Records

| Document | Type | Status |
|---|---|---|
| `decisions/2026-12-15-decision-deny-read-git.md`: a path the owner hides from reading is never committed or pushed by the workspace | decision | built |
| `decisions/2026-12-15-decision-save.md`: saving a workspace so that work outlives its host: a control route and not a tool, the branch only, what is left out and what never travels | decision | built |
| `decisions/2026-12-19-decision-save-branch.md`: a save goes to a ref of its own (`save_branch`) and never writes the branch, which only an approved push writes; a rebuild restores from the save first | decision | built |
| `decisions/2026-12-15-decision-setup.md`: placing a workspace at the embedder's first call: a spec at `PUT /control/setup`, a plain clone, a status that long-polls, a 503 with no list until it is ready, `restored` | decision | built |
| `decisions/2026-12-15-decision-caller-credential.md`: a git credential the caller supplies with the call, for `git_fetch` and `git_push`; the maintainer's exception to "a node's secrets are never sent to a workspace host" | decision | built |
| `notes/2026-12-15-report-docker-spike.md`: the daemon in a Docker container with no capability: the least seccomp and `/proc` setting, and `platform: container` run behind a published port (conformance, escape attempts, limits, a restart); `../deploy/docker/` | report | stands |
| `notes/2026-11-16-transcript-fix-the-calculator.md`: a real run on v0.10.6, verbatim: an agent fixes the calculator through the daemon's tools, every call and reply | record | stands |
| `notes/2026-11-20-report-agentcore-experiment.md`: the daemon inside Amazon Bedrock AgentCore Runtime: bubblewrap runs there, a session pushed a fix, who checks the caller, what the container needs | report | stands |
| `notes/2026-11-14-report-third-tester-run.md`: the third run against the daemon, v0.9.0 | report | stands |
| `decisions/secrets.md`: where a secret comes from, how it is used, the rules of an attach | decision | stands, but for its "Still open" |
| `decisions/git-credential.md`: the repository's credential, `git_fetch` and `git_push` | decision | built |
| `decisions/loopback.md`: one command's server on another command's loopback | decision | built |
| `notes/second-sessions-report.md`: the second run against the daemon | report | stands |
| `notes/restart-under-a-client.md`: a daemon restarted under a connected client | note | stands |
| `notes/first-sessions-report.md`: the first real use of the daemon | report | stands |
| `tool-layer-plan.md`: the tool layer over the engine | plan | done |
| `isolation-plan.md`: what is kept from what on the daemon's machine, and its proof | plan | built |
| `engine-design.md`: one engine for each workspace, its state on its disk | design | built |
| `decisions/sealing.md`: sealing a credential to the daemon's key | decision | withdrawn 2026-11-14 |
| `decisions/snapshots.md`: snapshots before a command | decision | built |
| `decisions/mcp-library.md`: the official Go SDK for MCP | decision | stands |
| `design.md`: the design, approved by the maintainer on 2026-11-12 | design | accepted |

## References

| Document | What it is |
|---|---|
| `workspace-1.md` | The contract, `workspace/1`, and the checker's table |
| `serve.md` | `workspace serve`: the daemon as it is built |
| `agentcore.md` | the daemon as an image for Amazon Bedrock AgentCore Runtime: its build, and what the confinement can and cannot use inside the microVM |
| `getting-started.md` | From nothing to a pushed change: install, connect Claude Code, do a task, push |
| `install.md` | Installing the daemon on a machine |
| `embedders.md` | What the three users need from the engine |
| `practices.md` | How work is done here |
| `bugs.md` | The open defects, each with how to see it and what it lets a command do |
