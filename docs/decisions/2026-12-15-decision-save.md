# Saving a workspace so that work outlives its host

**Decision · built 2026-12-15 · written by `workspace` · supersedes none.**

An embedder that runs the daemon on a machine that can disappear needs to say "commit what
is there and push the workspace's branch", before it stops the host and on a cadence, so
that a new host can be rebuilt from the remote alone. `Engine.Checkpoint` commits a dirty
tree locally and nothing pushes it, and the daemon never called it. This page records what
was decided and why. The route is in `docs/serve.md` ("Control routes"), the engine's side
in `docs/embedders.md`, and the tests are `engine/save_test.go` and `daemon/control_test.go`.
The contract (`docs/workspace-1.md`) does not change: no tool is added.

## 1. What was decided

- **A save is `Engine.Save(ctx, reason)`**: a checkpoint, then a push of the branch the tree
  is on to the remote's branch of the same name, through the engine's own push (`PushTo`, the embedder's path, not the model's `git_push` tool; it is gated the same way: the
  steering check, the plan, the judgement of protected and hidden paths), never forcing.
  The tree's head must be on the workspace's branch, else the save refuses with nothing
  committed. It takes no
  branch, so it cannot become a general push.
- **It is reached by a control route, `POST /control/save`**, on the daemon's existing
  listener, behind the same token and, in a container, the same Host check. Its credential
  is in the body, judged by the same code as a tool call's, and accepted only where the
  daemon takes the caller's.
- **It needs a credential and not the leave to push.** A workspace whose policy lets a
  model push nothing is still saved by its embedder.
- **It leaves out, and names, what a model's push would have chosen**: the protected paths
  and every path the owner hides from reading (`deny_read`).
- **It does not send snapshot refs**, and says what never travels.
- **It is serialized**: saves hold one lock, a second waits and says so in the log.

## 2. Why a route and not a tool

A tool is what a model calls, and a model that could save could push on its own authority:
the leave to push is the owner's, given to a model by `git.push`, and the credential is the
embedder's, never the model's. A save is the embedder acting on the host it runs, at a
moment it chooses (before it stops the machine, on a timer) and with a credential it
holds. Putting it in the tool list would have added a tool to the contract for something no
model should do, made every description carry a sentence about it and the checker carry a
case for it, and given a model a way to ask for a push the policy forbids. A route on the
same listener costs the embedder one more URL and adds nothing a model reads. It is the
first control route, in a file of its own, so that a setup and a status route can join it.

## 3. Why snapshots stay

A snapshot is the whole tree, untracked files included, on a hidden ref
(`docs/decisions/snapshots.md`). That is what makes `restore_files` a wide undo, and what
makes it wrong on a shared remote: it holds what the tree held, including what the owner
hides and what git ignores for good reason. A save pushes one ref, `refs/heads/<branch>`,
by an explicit refspec, so nothing else can travel with it. A test lists the remote's refs
after a save and finds branches only.

## 4. What is lost with a host

A new host built from the saved branch has the branch's commits, and not:

- the paths a save left out (protected and hidden), which stay in the tree of the old host;
- ignored files, such as build output and installed dependencies, which are made again;
- the snapshots, so the first `restore_files` there has nothing before the new host's first
  command;
- processes that were running, and the output they had written;
- the record of answered call ids, so a call repeated to the new host is done again and not
  recognised as a repeat.

Each save says all of this in `not_saved`, so an embedder can relay it, and always names
the left-out paths (bounded, repeated from `left_out`). A tree that is dirty only by
left-out paths is `branch_saved` and **not `saved`**: `saved` is true only where nothing was
left out, so that an embedder about to lose a host does not read it over files that will be
lost. A third state was considered and not made: two booleans say it, and `left_out` says
what.

## 5. What was found

- **`Checkpoint` carried a `deny_read` path**, and so did `git_commit` and the push plan: fixed
  for the engine's git as a whole first (`docs/decisions/2026-12-15-decision-deny-read-git.md`),
  so a save leaves such paths out and names them without a rule of its own.
- **There was no lock between `git_commit` and `git_push`.** Git's own index lock holds a
  commit off a checkpoint and refuses it as `conflict.git_index_locked`; nothing else
  serializes the two. Saves hold a lock of their own (a channel the engine makes, taken in
  order and given up when the caller's context ends); a `git_commit` at the same moment
  meets git's lock as it always did, and a save that meets it reports it as its
  checkpoint's refusal, `retry: yes`.
- **How far apart a moved branch stands** needs the remote's commits, which the tree lacks.
  A first version fetched that one branch; review found it asked a push-only credential to
  fetch and the credential function twice. A save now fetches nothing: the push's plan has the
  remote's head already (a detail of the refusal), and the counts are given only where that
  commit is in the repository (a `git_fetch` made it so), else they are said not to be known.
- **A save needs a branch of its own.** With none configured the branch check would be
  skipped and a save would push whichever branch the tree is on, so a save refuses
  (`conflict.git_save_branch`) without `Config.Branch`; the daemon sets it to the branch its
  tree is on at its start.
- **`saved` is read after the push.** The tree is read again, and `saved` is true only if
  nothing changed after the checkpoint (`changed_during` counts it); a running process or
  another call can write after the commit, and a lost host takes that with it.
- **The branch pushed is the tree's head's**, as `PlanPushTo` reads it. A workspace given a
  branch of its own and a tree switched to another would have pushed the other: the save now
  refuses (`conflict.git_save_branch`, naming both) before committing, and so does a
  detached head.

## 6. What it left out

- Saves to a ref other than the branch: built since (`docs/decisions/2026-12-19-decision-save-branch.md`).

- Setup at first use, a status route, rebuilding a workspace from a saved branch and a
  `restored` field: built since (`docs/decisions/2026-12-15-decision-setup.md`). Trailers on
  the checkpoint's commit are not.
- Pushing anything but the branch: tags, other branches, notes, snapshots.
- Merging or rebasing a branch that moved. A save refuses and says where both stand.
