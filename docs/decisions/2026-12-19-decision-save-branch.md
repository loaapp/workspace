# Saves get a ref of their own

**Decision · built 2026-12-19 · written by `workspace` · follows `2026-12-15-decision-save.md`, which it changes for a workspace that sets `save_branch`.**

A save (`POST /control/save`, `Engine.Save`) commits what the tree holds and pushes the workspace's
branch. That is right where the branch is a scratch branch nobody consumes, and wrong where the
branch is what a person reviews before anything lands on it: a live proof on 2026-12-19 had a host
saved before it was ended, and a close-save wrote `feature/a2a-reject` ("checkpoint (the workspace
ended)") to the remote with no push approval ever answered. A save is the embedder acting at a moment
it chooses, with a credential it holds; it is not the owner's leave to push and it is not work anyone
reviewed. So an unapproved save must never write a branch someone consumes: only an approved push
(`git_push`) does.

## 1. What was decided

- **The setup spec has an optional `save_branch`** (`docs/serve.md`). Where it is set a save pushes
  `HEAD` to `refs/heads/<save_branch>` and never to the workspace's branch; where it is absent a save
  is what it was, so the Docker deployment and every embedder that does not set it are unchanged.
- **It is a ref of its own**: not the branch, not the ref the branch begins from, not the remote's
  default branch, a name git can be given. It is part of the spec's identity (a spec with another, or with
  none where one was set, is `conflict.setup_differs`). The engine refuses a save branch that is the
  branch (`Config.SaveBranch`).
- **The push is the same push**: the steering check, the plan, the judgement of protected and hidden
  paths, never forced, judged against what the remote has at the save ref (`gitws.PushToBranch`), so a
  save that left out a protected path still leaves it out and a save ref that moved is refused, not merged.
- **The result says where it went**: `save_branch` beside the existing fields. `branch` is still the
  workspace's own (the branch the tree is on); `branch_saved`, `pushed` and a divergence speak of the
  save ref. Older embedders never send `save_branch` and so never receive the field.
- **A rebuild restores from the save first.** A spec that opens an existing branch
  (`existing_branch: open`) begins the tree from `save_branch` where the remote has it
  (`opened_from: save_branch`), else from `branch` where it has that (`remote_branch`), else from the
  ref. Under `refuse`, the remote's having either fails the placement `conflict.branch_exists` (a fresh
  workspace never adopts a save). The status says `restored: {from, at}`, the ref used and its head, and
  `workspace` says `restored` with `from` that ref.
- **An approved push also moves the save ref.** Where `save_branch` is set, a `git_push` that succeeded
  moves `refs/heads/<save_branch>` to the pushed commit, by a fast-forward through the same gated push
  and with the same guards, never forced (`Engine.PushBranchAndSaveRef`; `PushBranch` does the same). So
  the save ref is always at least the newest state, and a rebuild never begins from a tree older than a
  push. A save ref that has diverged from the pushed commit, which a save does not make, is left
  alone, and the push still succeeds: the result says so. `git_push` still writes the workspace's
  branch and nothing but that and the save ref, and a push where no `save_branch` is set is as it was.
  The result gains `save_branch` (the ref), `save_moved` (true when this push moved it) and
  `save_left_alone` (why it was not moved), each left out where it does not apply.

## 2. Why a ref and not a flag on the save

A flag that makes a save refuse to push would lose the work the save is for (the host is about to
go). A ref of its own keeps the work on the remote, where a new host can be built from it, and keeps the
branch somebody consumes clean. The cost is a second ref on the remote per workspace, which the embedder
names, owns and can delete.

## 3. What a save still is

Saves are not reviewed work and carry no approval: the ref is a place to rebuild from, not a place to
deliver from. Everything `2026-12-15-decision-save.md` says a save leaves out (protected paths, hidden
paths, ignored files, snapshots, processes, answered call ids) is unchanged.

## 4. What a rebuild begins from

The save ref, where the remote has it. Because a push moves it, it is never older than the branch a
push wrote: a rebuild after "save, work, approved push, host lost" begins at the pushed commit. The one
case where the branch is newer than the save ref is a ref left alone because it had diverged (someone
else wrote it); then a rebuild still begins from the save ref, as the rule says, and the result of the
push told the embedder so.
