# Placing a workspace at the first call

**Decision · built 2026-12-15 · written by `workspace` · supersedes none.**

An embedder that keeps hosts ready before anyone needs them (a warm pool, a snapshot of a
started container) has a daemon with no repository and no session. The workspace is placed
when the embedder needs it, by one call, and the daemon says when it is ready. This page
records what was decided and why. The routes are in `docs/serve.md` ("Setup at first use"),
the engine's side in `docs/embedders.md`, the tests are `daemon/setup_test.go` and
`engine/gitws/clone_test.go`. The contract (`docs/workspace-1.md`) gains two additive
sentences, said in its changelog: an unplaced server lists no tools and answers 503 (§3.1),
and `workspace` says `restored` (§6.1).

## 1. What was decided

- **`setup: first_call` in the configuration; the spec in a control route.** `PUT
  /control/setup` takes one JSON spec: the remote, where to begin, the branch, the author,
  the hosts a command may reach, the limits, `push`, an optional hash for the token, and the
  credential to clone with. `GET /control/status` says `unplaced`, `placing`, `proving`,
  `ready` or `failed`, and long-polls with `?wait=` up to 25 seconds. Both are behind the
  token and, in a container, the Host check, as the save route is.
- **The spec is not the confinement.** `sandbox`, `listen`, `data`, `root`, `hide`, `protect`,
  `deny_read`, `held_commands`, `secrets` and `platform` are the image owner's and are what the
  daemon proves at every start; a spec that names one is refused whole. Under `setup:
  first_call` the configuration's `git:` block and `author` are faults, as is `sandbox: none`.
- **A plain clone, not `Place`.** `gitws.CloneFrom` clones the remote into the empty root
  through the gated argument set, then checks the branch out: the branch the remote already
  has if it has one (`opened_from: remote_branch`, the saved work), else the ref. `Place`'s
  mirror under the daemon's data would have made git's home readable to a command, which the
  proof of every start would find, and a volume that held the tree and not the data would hold
  a tree that depends on nothing it holds.
- **The engine is built once, after the clone; the proof is made after that and before the
  MCP route opens.** A failed proof leaves the daemon `failed` and the route closed.
- **The unplaced MCP route is 503, in JSON, with no list.** A list given before the engine
  exists would be wrong the moment the workspace was placed, and a client holds the list it
  was given (`docs/notes/restart-under-a-client.md`).
- **No callback, no `WORKSPACE_SPEC` in the environment.** The daemon never calls out, so it
  holds no URL and no secret to authenticate to the embedder; the embedder, which already
  polls the host, polls the status. Two ways to give a spec would be two ways to get it wrong.
- **The credential is the caller's and is never kept.** It is the object a tool call carries,
  judged by the same code, with `git_fetch` among its operations; it reaches git down the pipe,
  once, and is not in the record, the log, an answer or an error.

## 1a. Changed after the review (PR 190)

- The record, not the start script, decides the token after a restart; the record is written before
  the token is swapped; a spec is checked whole (the engine's own refusals too) before either.
- A different spec is taken until the workspace has been ready once (no tool has run, so no work can
  be lost); after that it is refused. The root the daemon empties is the one it verified (path and
  device/inode), and a tree is adopted only with the clone's marker, the spec's origin and branch.
- A branch is never the remote's default branch, whatever the ref; a ref that names nothing is an
  error; the clone's local default branch is deleted. `restored` claims only that the remote already
  had the branch.
- `gitws.Exec` sets `WaitDelay` (3s), so a git whose context ended does not wait on the pipes of what
  it started. It changes every git call, and has a test of its own.
- (Second review.) `existing_branch` makes opening a branch the remote has deliberate (`refuse`, the
  default, or `open`). The wipe guard is the record's root path and a clone's shape (only `.git`, or
  the marker, written before the checkout), not a device and inode, which are false on overlayfs and
  a volume's root. The record says ready before the route opens. `token_sha256` is not identity: the
  same spec with another hash rotates the token; `workspace token new` writes the record too.
- (Third review.) The record is written in one place, under the setup's lock, and keeps the hash on the
  disk unless the write is a rotation; `existing_branch` is no part of the identity; an emptied root is
  a tree that is gone; the marker holds the placement's id; `workspace token new` reads the record first.
- Not capped, and said: `allow` widens egress and the image cannot cap it; the remote's host is the
  token holder's word; a clone is bounded by time and not by `quota_bytes`.

## 1b. Changed after the first embedder's use: a policy that only tightens

- `deny_read` and `protect` left the list of what a spec may not name and became parts of the
  spec: an embedder that opens a workspace with hidden paths could not send them, and had to
  refuse the workspace. The rule that kept them out was that what a spec could unhide it could
  steal; the spec now **adds** to the configuration's lists and has no way to take an entry away,
  so the rule holds. They are part of the spec's identity (sorted and made once each before they
  are compared or recorded) and are in force from the engine's first moment.
- The status says the policy's shape (counts of entries, the configuration's and the spec's) and
  never a pattern or a name.
- A `check` is not part of the spec. The engine's per-language check (`Policy.Check`) is not run
  by the tools of `workspace/1`, and the toolset refuses to build over a policy that sets it, so
  a spec that carried one would fail after the clone. A call brings its own `check` (§6.3).

## 2. Why one call is idempotent as it is

A control call can be lost or sent twice, and a host can be restarted at any point. So the
daemon keeps `<data>/setup.json` (the spec without the credential, how far the clone got, how
the branch opened) and answers by it: the same spec again is the status; another spec after
the clone is `409 conflict.setup_differs`, naming the parts that differ and none of their
values; a restart mid-clone comes back `placing` needing a credential, because none was ever
kept; a restart after it serves with no new call; a tree with no record is never adopted
(`conflict.tree_exists`), since it may be someone's work.

## 3. What it left out

- Commit trailers; the credential in the environment of the daemon's start; a callback.
- Measuring whether AgentCore forwards `/control/*` (someone else's measurement; until it does,
  the managed backend needs another carrier for these routes).
- Refusals about lost processes, snapshots or call ids saying the workspace was rebuilt: the
  list is in `workspace`'s `restored` and in a save's `not_saved`, and the refusals are as before.
