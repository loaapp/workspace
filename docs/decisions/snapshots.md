# Snapshots before a command

Written 2026-11-12 (W5). `docs/design.md` §5 says that where a workspace is a
repository, the engine takes a snapshot of the working tree onto a hidden ref before a
shell command runs, and `restore_files` puts the tree back. It left two things open: what a
snapshot costs, and the guard for a repository too large to snapshot. This page has the
measurement and says how a snapshot is taken, what it covers and what the guard is.
the coordinator confirmed all four proposals of §8 the same day; none changes what the maintainer
decided.

## 1. How a snapshot is taken

With git's own plumbing, through an index that belongs to the snapshots and is kept
between them. The working index, the branch and the head are never touched.

```
GIT_INDEX_FILE=<the snapshots' index>  git add -A .
tree=$(git write-tree)                 # with the same index
commit=$(git commit-tree $tree -p <the last snapshot>)
git update-ref refs/workspace/snapshots/<branch>/<n> $commit
```

- `git add -A` takes tracked and untracked files and leaves out what git ignores.
- Because the index is kept, a later snapshot hashes only the files whose size or time
  changed, as `git status` does.
- **The first index is a copy of the repository's own index**, not one read from the
  head. The repository's index already knows which files are unchanged, so the first
  snapshot hashes almost nothing. This is the one thing in the measurement that changed
  a number by more than a factor of ten.

`restore_files` to a snapshot: bring the snapshots' index up to what is on disk (`git add -A`),
then `git read-tree --reset -u <snapshot>` with that index. Files the snapshot holds are
written back, files made since are removed, and ignored files are left alone.

## 2. The measurement

Four repositories were made on a Mac (an M5, APFS), each of text files with a
mean of 8 kB, with a `node_modules` that git ignores. Times are wall time for the whole
of §1's sequence, git 2.56. "Changed" is ten tracked files edited and a hundred new files
made. The wreck before the restore is fifty files deleted, twenty overwritten and thirty
made.

| | small | medium | large | very large |
|---|---|---|---|---|
| Tracked files | 500 | 5,000 | 50,000 | 250,000 |
| Ignored files | 2,000 | 20,000 | 60,000 | 100,000 |
| Working tree | 18 MB | 218 MB | 1.0 GB | 3.4 GB |
| `git status`, for comparison | 0.02 s | 0.08 s | 0.12 s | 0.82 s |
| **A snapshot, nothing changed** | **0.03 s** | **0.12 s** | **0.19 s** | **0.92 s** |
| **A snapshot, after the change** | **0.07 s** | **0.14 s** | **0.23 s** | **1.05 s** |
| The first snapshot, index read from the head | 0.11 s | 0.79 s | 3.8 s | 40 s |
| The first snapshot, index copied from the repository's | not run | not run | 0.17 s | 0.94 s |
| What changed between two snapshots (`git diff-tree`) | 0.006 s | 0.007 s | 0.009 s | 0.054 s |
| `restore_files` after the wreck | 0.06 s | 0.31 s | 0.46 s | 2.4 s |
| Disk: the first snapshot | under 1 MB | 1 MB | 4 MB | 22 MB |
| Disk: a snapshot after the change | 0.6 MB | 0.6 MB | 0.6 MB | 0.6 MB |

Including ignored files (`git add -A -f`):

| | small | medium | large | very large |
|---|---|---|---|---|
| The first snapshot | 1.4 s | 10 s | 31 s | 94 s |
| Disk: the first snapshot | 19 MB | 141 MB | 380 MB | 634 MB |
| A snapshot, nothing changed | 0.07 s | 0.26 s | 0.50 s | 1.4 s |

Checked on every run: after the restore the tree is exactly the snapshot's (the same
tree hash); the ignored directory is still there; the branch is the same; the head is
the same commit; and the files that were new are still untracked in the repository's
own index.

What the numbers say:

- **A snapshot costs about what `git status` costs**, from 500 files to 250,000: between
  1.1 and 1.5 times as long. That is the price before each command.
- **The first snapshot is cheap only when the index is copied.** Read from the head it
  hashes every file: 40 seconds for the largest.
- **Finding what a command changed is nearly free** once there is a snapshot either side
  of it: 54 milliseconds at the largest.
- **Disk grows by what changed**, not by the tree: the hundred and ten files of the
  change cost 0.6 MB at every size.
- **Ignored files cost the first time**, in time and in disk (every ignored file's
  content is written into the repository's objects), and little after.

What was not measured: a spinning disk or a network filesystem; files that are large
binaries; a repository with submodules or with git's large-file extension.

### In a hosted sandbox container (measured by the edge, 2026-11-12)

The same method and the same trees, in a `standard-1` container (one CPU, 4 GB, btrfs
with compression), git 2.47.3. The full table is the hosted service's own.

| | small | medium | large | very large |
|---|---|---|---|---|
| Tracked files | 495 | 4,900 | 49,000 | 247,000 |
| `git status` | 0.02 s | 0.02 to 0.07 s | 0.5 to 0.9 s | 4.1 to 4.9 s |
| The first snapshot, index copied | 0.05 s | 0.08 s | 0.5 to 0.8 s | 3.5 s |
| A snapshot, nothing changed | 0.05 s | 0.03 s | 0.5 to 0.7 s | 5.1 s |
| A snapshot, after the change | 0.07 s | 0.12 s | 1.1 to 2.0 s | 6.5 s |
| What changed between two snapshots | under 0.01 s | under 0.01 s | 0.08 s | 0.10 s |
| `restore_files` after the wreck | 0.02 s | 0.19 s | 2.0 to 2.1 s | 10.7 s |

Restore was exact at every size and ignored files were kept.

- **The shape holds:** a snapshot costs about what `git status` costs. Both are about
  five times slower there than on the Mac from 50,000 files up.
- **The default guard of 2 seconds is crossed between 50,000 and 250,000 tracked files
  in a hosted sandbox**, not beyond 250,000. A time is still the right guard; the edge sets the
  hosted sandbox's own number, and it will be higher than 2.
- **The edge will not supply a snapshot provider.** A copy by reflink, which is what its
  disk checkpoints are, costs by the file and not by what changed: 5.9 seconds at the
  medium size, 53 to 57 at the large, and at the very large it ran out of space for
  metadata. So in a hosted sandbox `file_snapshots` and `restore_files` are the engine's git
  ones. The seam for a provider (`docs/embedders.md`, seam 14) stays, with no user yet.
- **The owner decided what follows from it** (2026-11-12): the
  engine's tools are named for what they cover, `restore_files` and `file_snapshots`,
  everywhere; a checkpoint of a whole machine is not a model's tool by default, being
  the platform's and a person's; and if one is ever offered to an agent it is an opt-in
  extension of the edge's whose name and description say it checkpoints the entire
  sandbox and takes about a minute. There is never one ambiguous restore.

## 3. What a snapshot covers (proposed)

- **Every repository in the workspace**, each on its own hidden refs, taken together
  under one snapshot id.
- **Tracked and untracked files; not what git ignores.** The descriptions of `shell` and
  `restore_files` say so: a command that deletes `node_modules` is not undone by `restore_files`,
  and is undone by installing again. An embedder may turn ignored files on, where an
  owner wants a wider net and accepts the first snapshot's cost; the description then
  says they are covered.
- **The working tree only.** `restore_files` puts back the tree and the snapshots' own index.
  It moves no ref, so a commit a command made stays and shows as a difference, and it
  does not touch the repository's own index, so what the caller had staged stays staged.
  `restore_files`'s description says both, since a model will otherwise expect a clean index
  and a moved branch.
- **Nothing outside a repository.** A file under the workspace's root and outside every
  repository is not covered, and `shell`'s description says so where the workspace has
  such files.
- **Not a submodule's content**, and not what git's large-file extension keeps
  elsewhere. Said in the description where the repository has either.

## 4. When snapshots are taken (proposed)

- **At the engine's start**, for each repository found, off the path of any call, so no
  first command waits for it.
- **Before every shell command**, as the design says.
- **After every shell command.** It costs one more `git status`-sized step, and it is
  what tells the caller which files the command changed, exactly and with their
  versions. The engine today runs `git status` after every command for the same
  purpose; this replaces it. It also means a later `edit` is not charged to the
  command.
- **Before a `restore_files`**, so a restore can itself be put back.
- A changing tool (`write`, `edit`, `patch`, `change`) takes none: its receipt is its
  record.
- **The snapshot before a command may be the one after the last** (confirmed by the coordinator;
  from the edge's measurement: in a large tree a command carries one to four seconds of
  snapshot around it, and this halves it for a run of commands). It is reused only when
  nothing can have written the tree between:
  - no changing tool ran;
  - no process that can write the tree is running. A process started with the root
    read-only under the confinement (`docs/embedders.md`, seam 4) does not count, which
    is what lets a language server run for hours without ending the reuse; any other
    process does, a person's terminal included;
  - the embedder has not said the tree was written or replaced (seam 6);
  - and the embedder has said that nothing outside the engine writes this tree. This is
    a setting, off by default: on a person's own machine the person may edit a file
    between two commands, and a `restore_files` to a reused snapshot would remove their edit.
    A hosted sandbox turns it on, the edge having checked each thing that writes there: a
    terminal is a process the engine runs, an upload and a code-intelligence fix are
    change sets, a checkpoint's restore is "the tree was replaced", and the edge's own
    daemon writes under the root only through the engine.

  A command's result says when its snapshot was reused and from which command, so the
  reach of a `restore_files` is never a surprise.

A repository that a command makes during the engine's life gets its first snapshot
after that command.

## 5. The guard (proposed)

**The guard measures time, not files.** The same repository is quick on one disk and
slow on another, and a count of files says nothing of either. What the engine knows is
how long its last snapshot of a repository took.

- **The limit is the embedder's setting; the default is 2 seconds.** The largest
  repository measured, a quarter of a million files, is under it; a model waits a second
  before a command there and a tenth of a second in an ordinary repository.
- **A snapshot that runs past the limit is stopped**, and the repository is marked as
  past the guard. No command ever waits on more than one attempt, and an attempt is
  never longer than the limit, which the embedder keeps well inside the call bound. For
  a repository past the guard the engine does not try before each command: it tries
  again only when a time that doubles has passed since the last stopped attempt (one
  minute at first), so a slow repository costs a caller one stopped snapshot now and
  then, and not one for every command.
- **A result says how long its snapshot took**, taken or stopped, so a caller and an
  owner can see what the snapshots cost here.
- **What happens to the command is the embedder's choice**, one of two: it runs, and its
  result says no snapshot was taken and that its file changes cannot be put back; or it
  is refused, `unavailable.snapshot`, with the reason. The first is the default for a
  disposable machine and the second is there for an owner who would rather not run
  blind.
- **What the caller is told.** `shell`'s description states the guard as a number. A
  command's result names the snapshot taken, or says none was and why ("the last
  snapshot of this repository took 3.1 seconds, past the guard of 2"). Where no
  snapshot was taken, the result says the files changed are unknown and that the caller
  should `stat` what it means to edit. `workspace` reports, for each repository, whether
  it is past the guard now.
- The first snapshot, at the engine's start, has a longer limit of its own (60 seconds),
  since no call waits on it. A repository that passes even that starts past the guard.

## 6. Keeping and pruning (proposed)

- **The last 50 snapshots of each workspace are kept** (refs under its branch); an older one's ref is deleted,
  and `restore_files` to it answers `not_found.snapshot`.
- The engine does not run git's garbage collection in a repository it did not make: the
  objects of deleted snapshots are left for the repository's own, as with any
  unreachable object. A snapshot's cost in disk is what changed, so fifty of them are
  small beside the repository.
- The snapshots' index and refs are the engine's state and are removed with the
  workspace.

## 7. What follows in the contract

`docs/workspace-1.md` §6.4 and §6.6 take §3 to §6 of this page. Nothing here changes
the shape of a tool. One addition to a result: a command's result names the snapshot
after it as well as the one before, so `changed_files` can be read as the difference
between the two.

## As built (2026-11-13)

`engine/gitws/snapshot.go` (the plumbing of §1), `engine/snapshots.go` (when they are
taken, the guard, the restore), `toolset/snapshots.go` (`file_snapshots`,
`restore_files`, and what a command changed on `shell`'s and `process_wait`'s results),
and the daemon's `snapshots` settings. Differences from the page above, each within it:

- **No reuse.** §4 allows the snapshot before a command to be the one after the last.
  Every command takes its own: the reuse needs an embedder's word that nothing outside
  the engine writes the tree, which a daemon on a person's machine cannot give.
- **One repository**, at the root, as the first daemon has; one snapshot id is one
  repository's.
- **A moved file is one removed and one added** in what a command changed: a caller is
  told what is at each path now, not git's guess at where its content came from.
- **A command still running** has its snapshot before it and says its change is not
  known yet; the wait for its end says what it changed.
- **The first index is a copy that keeps the index's time**, or a change made in the
  second the index was written, to the same size, would be missed (found the hard way
  in `git_diff`).
- **`git log --all` shows the hidden refs**, as it shows every ref; a branch's log,
  `git branch` and `git tag` do not.

## The tree changing under a snapshot (2026-11-13)

Found when `main` went red: a command of the checker was refused `conflict.git`, "git
refused what shell asked of it", with git's "unable to stat
'conformance-scratch/.check-held.txt.tmp-…': No such file or directory". A command runs
outside the change lock, so a write of the file tools was in flight while the command's
snapshot was taken: `git add -A` listed the write's temporary file, the write renamed it
into place, and git could not stat it. The same happens with any file a process of the
workspace makes and removes while a snapshot is taken (a bundler's, a test runner's),
and with the snapshot after a command, a check's and a restore's. What git does, tried
with git 2.56:

- A file gone between git's listing and its stat is `fatal: unable to stat '<path>': No
  such file or directory`, exit 128; one gone between the stat and the open is `error:
  open("<path>"): No such file or directory`, then `unable to index file` and `fatal:
  adding files failed`; one rewritten in place as git reads it is `error: short read while
  indexing <path>`, then `failed to insert into database`, `unable to index file` and
  `fatal: updating files failed`. Against a loop that makes and removes files as fast as it
  can, about half of all snapshots failed.
- `--ignore-errors` does not help: the stat failure is still fatal, exit 128, and where it
  does go on it leaves the file out and exits 1, a partial picture.
- A pathspec exclusion (`:(exclude,glob)**/<pattern>`) is applied while git lists the
  tree: an excluded file is never read. With the write's temporary files excluded, no
  snapshot failed against the same loop.
- `git status` and `git ls-files` did not fail against it; `git add -N` (what `git_diff`
  does to show untracked files) failed as `git add -A` does.

What was decided and built (`engine/gitws/changing.go`):

- **The engine's own temporary files are left out of every add over the tree**: the
  snapshot's, the one before a restore, `git_diff`'s and `git_commit`'s. Their names were
  made particular to the engine so that no person's file is left out: a write's is
  `.<name>.workspace-write-<random>` (it was `.<name>.tmp-<random>`), an edit's syntax
  check's candidate is `.workspace-check-<random><ext>` (it was `.check-…`). A file of the
  older shapes is a person's, and is held. A temporary file a crash left behind is in no
  snapshot, and nothing removes it.
- **An add over the whole tree that failed only because a file changed under it is run
  again**, up to five times. These three forms are matched narrowly, in the C locale
  the package always gives git; any other failure is git's, as before. The forms are
  git's words and may change with its version: a form not matched is said as git's own
  failure, which is what it was before this.
- **A snapshot still not taken after the fifth try takes the path of one stopped at the
  guard** (ruling relayed, 2026-11-13): a snapshot is a way back offered, not a
  condition of running. The command runs, and `no_snapshot` says the files were changing
  and how far back the files can still be put (the last snapshot, by id). The repository
  is not past the guard for it, and `workspace` does not say it is: the next command
  tries again. Where the embedder said a command is refused without a snapshot, it is,
  `unavailable.snapshot`, saying the true reason and to call again shortly. The reason
  names no path: the one that vanished may be one the workspace hides from every tool.
- **A change with a check is refused without its snapshot** (withdrawn the same day:
  "A change with a check without its snapshot", below), whether the files were
  changing or the repository is past the guard, before anything is written,
  `unavailable.snapshot`, its `next` saying to send the same change without `check`
  (and, where the files were changing, to call again shortly). The snapshot before a
  check is what lets the change and its check be put back together, so the check does not
  go on without it. A workspace with no repository runs a check with none, as before.
- **`git_commit` is not tried again.** Its add leaves out the engine's temporary files,
  which are never the caller's; a file the caller named that vanished is said in git's
  words, `conflict.git`, so that nothing is committed of less than was asked. `git_diff`
  is tried again as a snapshot is, and where the files keep changing is refused
  `conflict.git` in the server's words. `conflict.git` is never what a snapshot's failure
  becomes.
- **`retry` stays `no` for `unavailable.snapshot`**, as §3.6 of the contract has it for
  every code but three; `next` says when calling again shortly may work.
- **The versions tried are data** (`gitws.ChangedUnderTried`: 2.43.0 on Linux, Ubuntu 24.04,
  arm64, 2.47.3 on Linux, 2.56.0 on macOS). On 2.43.0 the "unable to stat" form was made to happen
  every time and the real git test passed; the other two forms (a file gone before its open, one
  rewritten as it was read) were reached there only by the race tests, which passed and show no more
  than that nothing contradicted the matching. An engine that starts over a git older than the oldest or newer than the
  newest, by major and minor version, or whose version cannot be read, says so once in
  its log at warning level, naming the versions; nothing else changes. A test makes a
  real git meet a file that vanished under its `add` (a clean filter on one file removes
  the next) and holds that the form is matched, so a runner whose git words it otherwise
  fails there and not silently.

## A change with a check without its snapshot (2026-11-13)

The rule above for a change with a check, made earlier the same day and carried by
v0.8.0, was withdrawn by the one who ruled it. It rested on a mistake: that the snapshot
before a check is what puts a failed check's change back. It is not. The change's receipt
does that, with no snapshot at all, file for file, whatever the check did to those files.
The snapshot before a check is an extra way back, as it is for a command: it lets
`restore_files` undo what the check itself wrote outside the change's files. Refusing the
change for want of it took the check's promise away to keep an extra, and a repository
that stays past the guard (a large one) would have lost checks entirely.

So there is one rule for a command and a change with a check (`engine/snapshots.go`,
`before`, which both use). Where a snapshot cannot be taken, past the guard or the files
changing through every try, the change is made and its check runs. Passed, the result's
`check` carries `no_snapshot`, in the words a command's has: why, and how far back the
files can still be put. Failed, every file of the change is put back as before, and the
refusal says that no snapshot was taken and why, that what the check wrote outside the
change's files stays, and how far back `restore_files` can go (the last snapshot, by
id, or none yet). A put-back that fails names the latest snapshot as the wider way back
and says why this change had none of its own. No snapshot is taken after such a check,
as none is after a command that had none before it. The one exception is a command's:
where the embedder said a command is refused without a snapshot, a change with a check
is refused with it, `unavailable.snapshot`, before anything is written, its `next`
saying to call again shortly where the files were changing (later where the repository
is past the guard), that the change without its check needs no snapshot, and that the
workspace's owner chose this.

## 8. Confirmed by the coordinator (2026-11-12)

1. Ignored files left out by default, with the embedder able to turn them on (§3).
2. A snapshot after every command as well as before (§4).
3. The guard as a time, 2 seconds by default, with the command running without a
   snapshot unless the embedder says to refuse (§5).
4. Fifty snapshots kept (§6).
