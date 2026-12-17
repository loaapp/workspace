# A path the owner hides is never committed or pushed

**Decision · built 2026-12-15 · written by `workspace` · supersedes none.**

`deny_read` keeps a path from the model: no tool reads, writes, lists or searches it, and no
command reads it. Found in review of the save work: git's side knew nothing of it. The
engine's `Checkpoint` committed such a file, the model's `git_commit` with no paths did too,
and the push plan (`engine/gitws/carry.go`) judged protected paths and submodules only, so a
commit carrying one went to the remote. A local secret the owner hid from the model could
reach the remote by an embedder's checkpoint at close, or by the model committing a file it
cannot read, and a push.

## The rule

A path that `deny_read` hides (the built-in patterns and the policy's) is never committed by
the workspace and never pushed by it.

## What was done

- The engine's git is a view that knows the policy (`gitws.Git.Hiding`, made at
  `engine.New`; `GitOrRefusal` and `Git()` answer it). The matcher is
  `files.HiddenMatcher`: the built-in patterns and the policy's, **case folded everywhere**
  (a hidden path leaves the machine, so the volume's own folding is not the rule), with the
  trailing dots and spaces of a name and `.` segments dropped as a case-insensitive volume
  reads them.
- **Fail closed.** `gitws.Options.Hidden` is required: a `Git` given no rule refuses to
  commit and to push (`internal.git_hidden_rule`), and a caller that means to hide nothing
  says `gitws.HidesNothing`. The engine always makes its view. Snapshots are not gated: a
  snapshot is local and holds the whole tree, hidden files included (below).
- **Commit side.** The guard that judged protected paths judges hidden ones: by name before
  anything is staged, and again over what is staged afterwards, so a file created between a
  look and the add, or left in the index by an operation that stopped, is not carried. The
  paths go to git on its input (`--pathspec-from-file`, NUL separated), and the lists asked
  about by name in chunks, so a hidden directory of tens of thousands of tracked files does
  not make a command line too long. A `git_commit` that would carry one is refused as a
  protected path is (`auth.forbidden.write`), and `paths` leaves it out. A checkpoint leaves
  it out and names it in `left_out`. A hidden file already tracked and changed or deleted in
  the tree is left out the same way: the commit records neither its new content nor a deletion.
- **Checkout** is refused where it would destroy a hidden file: one the tree tracks (or has
  staged) and has changed or deleted. A stray hidden file that is in no commit is not touched
  by the reset and does not block it; the checkpoint before it leaves it out. A checkout of a
  snapshot (by its ref or by its commit) is refused, saying `restore_files` puts one back: it
  would put hidden files into the branch and make it unpushable. A snapshot stays what it was:
  local, never pushed (the push is one explicit refspec), and it may hold hidden files.
- **Push side.** A hidden path is about what may leave the machine, and a commit carries its
  blobs whatever a later commit did to them, so the plan walks **every commit sent**
  (base..head, each parent of a merge compared, renames off) and refuses if any adds,
  changes or deletes one, naming the commit (the oldest that touches it). A protected path is
  about what may be changed on the remote, which the head's tree against the base decides, and
  its rule is as it was. A tracked hidden file the commits do not touch is no finding. Where
  the remote holds nothing of the history (a branch it does not have, no commit in common) the
  whole history is walked, as every tracked protected path already counts as added.
- **What a model is told.** list, glob and grep never show a hidden path, so a refusal does
  not: the reason says how many paths the owner's policy hides (and the commit, for a push),
  no name and no pattern; `details.hidden_total` has the count. The embedder has the names:
  in the engine error's details (`hidden_path`, `hidden_commit`), `gitws.HiddenIn`, and
  `left_out` of a checkpoint (with `hidden: true` and the rule).
- **The checker** gains `HiddenPathsAreNotCommitted` (§6.5): where `--commit` is given, a
  `.pem` file left by a command is refused by `git_commit` and the head does not move, and a
  `git_log` that cannot show that fails the case. A push carrying one is not checkable by a
  run (it can make no commit of its own); the engine's tests hold it.

## Changed 2026-12-16: a hidden path is never named

The paragraph above ("the embedder has the names") is withdrawn. A path that `deny_read`
hides is named to no one: to a model nor to an embedder, in no result, text form, fact or
refusal, and the pattern that hides it is not named either. What is said is a count, so that
whoever reads it knows something is left out or in the way and that a person has to act:

- a checkpoint and a save: `left_out_hidden` (never in `left_out`, which holds protected
  paths); `Engine.Save`'s `SaveResult.LeftOutHidden`; the daemon's save answer likewise;
- a refusal of a commit, a push or a checkout: `details.hidden_total`, and for a push
  `hidden_commit`, a commit and no path (`gitws.HiddenIn` answers the count);
- `status` and `git_status`, `diff` and `git_diff`: hidden files are not listed or counted
  among the files, and `hidden` says how many were left out; a diff shows no line of one;
- what a command changed (`changed_hidden`), a restore (`hidden`) and a check's note of what it
  wrote elsewhere, and the snapshot's note of paths it holds nothing of;
- the refusal of a file tool for a path the rules hide says the path the caller gave, never the
  path it resolved to and never the rule.

Hidden wins over protected for a path that is both (`.env*` is), the push plan names no hidden path
(`HiddenCount`), `git_diff`'s `path` and `git_commit`'s `paths` are literal pathspecs and a hidden one is refused
as a file tool refuses it, and one counting rule holds everywhere: the number of distinct hidden paths involved.

`gitws.Git.Hides` and `Reveal` judge a path by name for the engine's own code. Protected paths
keep their names.

## What an embedder sees change

`Engine.Checkpoint`'s `left_out`, `left_out_total` and `only_left_out` now include hidden
paths; a file that used to be committed is now left in the tree uncommitted. Arbor's coding
module, which checkpoints at a workspace's close and reads those fields, gets a checkpoint
that no longer commits such a file; its record of `left_out` may name paths that are not
protected, and a workspace dirty only by them is `only_left_out`. A `git_commit` or a push the
model made that succeeded before can be refused now.

## Left out

- The built-in pattern `id_*` is unanchored and hides `id_generator.go` and `id_maps/` from
  reading, and so now from committing. That is older than this and a contract matter for
  reading; it is for its own change.
- The names an embedder is given are in the engine's error and results; the daemon does not
  write them to its log.
