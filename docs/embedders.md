# What an embedder needs from the engine

Written 2026-11-12. The engine has three users, and each embeds it: Arbor (in a node), the
Workspace daemon (this repository's own), and the hosted sandbox service's daemon of a hosted sandbox service. This
page is the summary of what they need, so the engine's face can be designed once. The
hosted service's needs are taken from its own design of how it embeds the engine (2026-11-12), which is the
fuller statement; where this page and that one differ, ask the hosted service's maintainers.

## The rule

The engine is a library with no life of its own. It is constructed from a configuration
(the root, a state directory, the confinement policy, a clock, a logger). It opens no
listener, reads no flags, keeps no globals and checks no caller: the embedder mounts it
and has already decided who may call.

It has three layers. The engine itself is typed operations and knows nothing of MCP. Over
it is a tool layer: the baseline's tool definitions, the tools an embedder adds, the
wraps, and the checks every result passes (its schema, its bound, the shape of a
refusal). Over that is the MCP binding, which is transport only and hands back a handler.
Arbor calls the tool layer in process and never goes through MCP, so it meets the same
refusals and bounds as a caller over MCP. One engine is one workspace and one MCP server;
opening, closing, forking and deleting a workspace are the embedder's.

An embedder that keeps many workspaces, as an Arbor node does, constructs an engine for
each. What must hold across them is handed in when each is constructed: a limiter for
the processes of the whole node, and the author and the clock for commits. The author
is the workspace's, set at construction; a call in process may carry its own.

None of what follows asks the engine to know what an extension is.

A call's id names one call with its arguments, for the engine's own operations as for the
contract's tools (`docs/workspace-1.md` §3.7). A `write`, an `edit` (in either form) or a
`patch` called through `Do` or `Method` with an id keeps on its receipt a hash of the
operation's name and its arguments, decoded and encoded again (`engine.Asked`), with the
names in `engine.UnaskedFields` left out where they appear at the top level: `at`, `call`,
`asker`, `confirm` and `timeout`. Every other name is kept, `shown` among them. The same id
with the same hash is answered from the receipt, as a repeated call, and nothing is done
twice. The repeat's reply carries the fact of the change the receipt records, of the
first answer's kind and with its paths, versions and `created`, its diff where the
content before is still kept and the content after can be had at the version the change
left (else no diff and `diff_unavailable: true`), and `repeated: true`, so that an
embedder whose record of the first answer was lost in a crash still records the change,
and one that holds the first fact too does not count it twice. The same id with another hash, or an id whose receipt was made before the hash was
kept, is refused with `req.invalid.params`, not to be retried, and nothing is changed. The
`process` operation is exempt, since a wait sends one id with other arguments by design,
and so are the operations that keep no receipt (`commit`, `checkout`, `push`, `shell`). An
embedder should test that a call it sends again after a crash asks the same: that its
resumed `write` gives `engine.Asked` the same hash as the first.

The engine never carries a protected path (`files.ProtectedPath`, the rule the file tools
use, part of the engine's face) that was added, changed or deleted: `gitws` holds it for
every commit and push, called through an engine or directly. A commit and a checkout are
refused, `auth.forbidden.protected_path`, the paths in the reason and in the details
(`gitws.ProtectedIn`); a checkpoint leaves them out, in the tree, and says so every time
(`gitws.Checkpointed.LeftOut`, an empty list when none, with `OnlyLeftOut` when they are
all the tree's dirt); a push judges what it would send against what the remote has, read
from the remote then, and is refused where the remote cannot be read. An embedder gives
`gitws.Options.Protected` the names it gives `engine.Config.Protected`. `Engine.PushPlan`
and `Engine.PushBranchPlan` say what `push` and `PushBranch` would send, without pushing,
by the code their guard is: the head, the remote's branch and the base, the commits and
the paths with which are protected, and the fault the push would be refused with, so
that a person can be asked first and the head checked unmoved after. A plan, and the
push, judge the tree at the head against the base, not each commit between: a protected
path that one commit added and a later commit removed is in the history that is sent, is
not in the plan's `Files`, and is not refused. A count of the commits that git prints and
that cannot be read is an internal fault, never a plan of none.

A commit judges the tree by name before it stages anything (`gitws.Git.Names`, which
reads no file's content and writes nothing into the repository), and so does
`gitws.Git.ProtectedChanges`, so that nothing a command leaves in the tree stops the
judging. A repository of its own inside the tree, with or without a commit, is refused as
its directory, `auth.forbidden.protected_path`, and `gitws.RepositoriesIn` names which of
the paths are repositories; a checkpoint leaves one out and says so. What the add then
cannot take is refused by name, never as git's own failure: a file git cannot read,
`gitws.CodeUnreadable` (`conflict.git_unreadable`, each file a `gitws.DetailUnreadable`
detail), a commit of named paths that git answered without staging
(`gitws.CodeNotStaged`, `conflict.git_not_staged`, each file a `gitws.DetailNotStaged`
detail), and a lock on the index, `gitws.CodeIndexLocked` (`conflict.git_index_locked`);
the tools say all three as `conflict.git`. A file that vanished as the add read it stays
`internal.git`. None of these is moved or removed by the engine: what was put in the tree
stays there until someone removes it.

A snapshot leaves out by name what git cannot add (a repository inside the tree with no
commit, a file no one may read) and names it, `gitws.Snapshot.LeftOut`, of the snapshot
just taken only; the engine's `Taken.None` says it beside the snapshot, and a process's
`NoSnapshot` with it, at every command. A snapshot git fails at for any other reason is
no longer an error of `Start` or of a check's `Ready`: the command runs with none,
`Taken.Missed`, its `NoSnapshot` says so, and git's words go to the engine's log, since
they may name a path of the machine. Where the embedder set `Snapshots.Refuse`, such a
command is refused `unavailable.snapshot`, as one past the guard is.

A command the approval rule holds is refused with `engine.CodeNeedsApproval`; where the
engine knows a form that does what it asks and that the rule does not hold
(`engine.Instead`: a clone into `$TMPDIR` named by its variable is the same clone made from
inside the directory), the refusal carries it, `engine.DetailApprovalInstead`, and the
tools' `next` gives it.

## What every embedder needs

| # | Need | Why |
|---|---|---|
| 1 | A Go module imported at a pinned version | the hosted sandbox service's daemon is the edge's own binary; Arbor imports it in process |
| 2 | Small | it is copied into every hosted sandbox image |
| 3 | Every tool's result declared and structured | a client holds a result to the contract; an interface renders it |
| 4 | A workspace that is not a repository, or holds several | a sandbox is a machine, not a clone on a branch |
| 5 | The confinement of commands as the embedder's setting. The embedder names paths that confinement always covers, and everything of the daemon's on disk (its state, its boot token, its configuration) lives under them. Where commands share the daemon's network namespace, the daemon's control surface is a socket file in a covered directory, or requires a credential a command cannot have; never an open loopback port or an abstract socket | a person's machine must be protected; a disposable machine may install packages; a secret released to the daemon is protected only if a command cannot read the daemon (the edge's `docs/sandboxes-review.md` §17) |
| 6 | Its state on the ordinary disk, versioned, migrated forward at start | a sandbox restored from an old save runs under a newer engine |
| 7 | Files read and written as streams, under its path rules | bytes do not ride a tool call |
| 8 | The caller passed through: the verified identity and the claimed attribution of each call | the engine's record and the embedder's name the same caller |
| 9 | Its own tool definitions as data, with the contract's version | an embedder generates its reference and its CLI from one list |
| 10 | Its own HTTP wrapping in front of the handler, and nothing of ours that logs or echoes a request header or a whole request | the hosted sandbox service's edge authenticates each request with a boot token in the `Authorization` header; a request dumped for debugging would be the leak (the hosted service's repository, `docs/sandboxes.md` §8) |

## The seam for extensions

| # | The embedder can | Used for |
|---|---|---|
| 1 | Add a tool: a name, a description, an input schema, a result schema, hints, a handler. Listed with the baseline's in one server; a result that does not fit its schema is refused before it leaves | test results, build findings, language servers, a browser |
| 2 | Wrap a baseline tool: before it (to refuse, or to take a checkpoint) and after it (to see its result and its receipt, and to revert), in order, inside the same lock | checkpoints, checks, the record |
| 3 | Use the change set as a primitive (`docs/design.md` §5): apply, get a receipt, revert, hold the lock between | `undo`, a check before a change is kept |
| 4 | Run a command under the engine's confinement as a first-class process: listed, its output kept whole, killable, counted, with a kind (`user`, `service`). It may be started with the workspace's root read-only, its own cache and state elsewhere; the confinement enforces it, and such a process does not count as one that can write the tree | a test run, a language server. A language server runs for hours and should not write the tree at all; while a process that can write it is running, a snapshot cannot be reused (`docs/decisions/snapshots.md` §4) |
| 5 | Receive every event in process, in order, numbered: a process started, exited, began listening; a tool began and ended, with its receipt. No standing stream | the edge keeps events, so reading them never wakes a sandbox |
| 6 | Tell it four moments: start (with the reason to give for processes found gone), quiesce (before the disk is saved), "the tree was replaced" (after a restore), and "the tree was written" (something outside the engine changed a file) | sleep, wake, checkpoints; and so that an embedder who says nothing else writes the tree has a way to say when something did |
| 7 | Mark one git remote operation's requests | a credential attached outside the machine to that operation alone |
| 8 | Supply a source kind for the manifest (`docs/design.md` §8): git is the baseline's, a blob is the hosted sandbox service's | starting a workspace with what the work needs |
| 9 | Supply where a secret comes from (`docs/design.md` §6). Today two functions: `Config.Secrets` (a reference in the policy's environment, and a placed workspace's push credential) and `Remote.Credential` (a gated fetch or push). Decided, not built: one `Source` interface that both become adapters over (`docs/decisions/secrets.md` §3, answered by the edge) | a hosted sandbox's release service; a keychain or a file on a person's own machine |
| 10 | Attach a secret to an outbound request itself, outside the machine, and carry a git operation's credential there (`docs/design.md` §6). The engine attaches nothing to a request today; where an embedder attaches, it follows the contract's rules (HTTPS only, `docs/workspace-1.md` §8.2), held by the same shared cases (§11 there), keeps the record's line (§8.4), and what `workspace` reports of those secrets is what the embedder declared: a `gated` one with its hosts | on hosted sandbox a gated secret, and a minted token for a `git` one, are attached at the edge, outside the machine, where the platform ends TLS: the owner's one exception, 2026-11-14 |
| 11 | Supply a link maker: something that serves a file's stream at a link. Where one is supplied, `upload` and `download` are listed; where none is, they are not | bytes travel by link, and the engine opens no listener |
| 12 | Hide a baseline tool from the list | Arbor offers `patch` in place of `edit` and `write` to some models; the engine does not know the model |
| 13 | Replace the data the approval rule judges against (the commands caught, the build directories, the patterns); the evaluator is the engine's. The engine ships a default set as data and only ever refuses, with a code that says an approval would let the call through; whoever stands in front holds the call for a person | the Workspace daemon and the hosted sandbox service keep the rule without Arbor's module; holding is not something an MCP server can do for a person who is not at the client |
| 14 | Supply the snapshot's taker and restorer behind `file_snapshots` and `restore_files` (`docs/workspace-1.md` §6.6). Git on a hidden ref is the baseline's | nothing yet. It was asked for by the edge, whose disk checkpoints then measured too slow to take before a command; a whole-machine checkpoint is not a model's tool (decided by the owner). The seam stays for a provider that costs by what changed |
| 15 | Mark a call as approved for a key, in process (`docs/workspace-1.md` §7). An approval is never read from the wire | the layer in front asked a person and sends the call again |

## A program of the embedder's own under the confinement

`Engine.Prepare` readies a command of the workspace for a program the embedder runs
itself (Arbor's browser helper): the sandbox, the proxy endpoint, the environment, the
short directories. It resolves the policy's exposed secrets when it is called, and the
`Prepared` holds their values until its `Close`. `Prepared.Command` builds an `exec.Cmd`
with the whole environment, the exposed secrets in it. `Prepared.CommandBare` builds the
same command, under the same confinement, without them: prefer it for a program that
needs none, since with no value in it there is nothing in its output to redact.

A bare command's environment carries, and nothing else (none of the embedder's own
process's environment):

- the fixed variables `LANG` (`C.UTF-8`; `en_US.UTF-8` on macOS), `TERM=dumb`,
  `PAGER=cat`, `GIT_PAGER=cat`, `LESS=-R`, `PIP_PROGRESS_BAR=off`, `TQDM_DISABLE=1`,
  `NO_COLOR=1`, `CI=1` and `GIT_TERMINAL_PROMPT=0`, each as the policy's env sets it
  where it sets it;
- `PATH` (`Config.PATH`, or `/usr/bin:/bin:/usr/sbin:/sbin` where that is empty), `HOME`
  and `TMPDIR` (the workspace's own, under `Prepared.Temp`);
- `LOA_WORKSPACE_MARK` (`engine.MarkVar`): the workspace's part (sixteen hexadecimal
  digits, a hash of the id the engine's ids gave it at its start and its runtime
  directory), a dot, and the command's number in the workspace (`1`, `2`, …), for
  example `3f2a9c0d1e4b5a67.12`. It is how the engine finds what a command detaches from
  its process group ("Closing an engine"); a policy may not set it;
- every variable of the policy's env whose value is a literal, as it is written;
- where the engine has a proxy, `HTTP_PROXY`, `HTTPS_PROXY`, `http_proxy` and
  `https_proxy` (`http://` and `ProxyAddr`), `ALL_PROXY` and `all_proxy` (`socks5h://`
  and `ProxyAddr`), and `NO_PROXY` and `no_proxy`, empty.

The confinement adds one variable under bubblewrap, `PWD`, which bubblewrap sets to the
directory it runs the command in (`dir`, or the clone's root); under Seatbelt and under
`none` it adds nothing. Left out: each variable of the policy's env whose value is a
reference (those `Engine.ExposedSecrets` names), whatever it resolved to.

For a program that does need the values, and whose output the embedder keeps,
`Prepared.Redactor(w)` answers a writer to put in front of the log: it redacts the
preparation's values as the engine redacts its own commands' output (each by the label
`Config.SecretLabel` gives, `[NAME]` by default; a value under four characters is let
through) and writes the rest on to `w`. Its `Close` writes what was held back and lets go
of its values; it does not close `w`. The lifetime rule: each redactor holds a copy of
the values of its own from when it is asked for until its `Close`, and may outlive the
preparation; `Prepared.Close` lets go of the preparation's own copy; a redactor is asked
for before `Prepared.Close` or `DropSecrets`, and after either is refused
(`conflict.values_dropped`) rather than handed back as a writer that would let the values
through; a write after the
redactor's own `Close` is refused (`conflict.redactor_closed`). The environment of each
`exec.Cmd` that `Command` built holds the values too, and is the embedder's to let go of.

`Prepared.DropSecrets` lets go of the preparation's values and of nothing else, for an
embedder that has built and started what needs them and goes on using the preparation:
after it `Command` builds the bare environment, as `CommandBare` does, and `Redactor` is
refused (`conflict.values_dropped`, as after `Close`). Called again, or after `Close`, it
does nothing. A command built before it keeps the environment it was built with.

`Prepared.Close` may come while a command built from it still runs, under none, Seatbelt
and bubblewrap alike (tested): the command keeps its proxy endpoint, which is the
engine's and closes only with it, and its temporary directory, and ends normally. What
`Close` takes away is the values and the directory the command's bound ports are
published into (the sandbox's run keeps no file of its own today, so closing it removes
nothing), so a port the command begins listening on after `Close` is not reachable
through the proxy (reasoned from the code, not tried). Close a preparation after the
command built from it has ended unless the command binds no port after it.

## Paths the owner hides are never committed or pushed

**What a pattern or a name may hold.** A `deny_read` pattern and a name of `Config.Protected` (and of an
embedder's own protected list) is written by the sandbox into the Seatbelt profile and read by bubblewrap's
walk of the clone, so neither may hold a double quote or a control character (a newline, a NUL, a tab): the
engine refuses one (`Policy.Validate`, `files.PatternFault`, `files.ProtectedName`, `files.HiddenMatcher`), and the sandbox refuses it
again where it builds a profile, which is not a place to trust the caller: a quote ended the profile's regex
literal and what followed was read as the profile's own rules (a rule such as `(allow file-write-data)`
could be made out of a glob's group), so whoever could set the list could widen the confinement. A refusal says
that the pattern is not one a policy takes and never repeats it. A glob that does not compile as a regular
expression is refused the same way, and the endpoint's socket, ports and mirror paths must be absolute and plain.
A bracket class that holds a bracket, a backslash or `(?:` is refused for the same reason, since the sandbox's POSIX
regular expression and the tool layer's matcher would read it differently. That includes the POSIX classes such as
`[[:digit:]]`: write the range instead (`[0-9]`, `[a-zA-Z]`, `[a-zA-Z0-9]`).

Since the engine's git is a view that knows the policy's `deny_read` (and the built-in
patterns), `Engine.Checkpoint` leaves such a path out of its commit and counts it in
`left_out_hidden` (never in `left_out`, which holds the protected paths it names);
and `git_commit`, the push operation, `PushBranch` and `PushTo` refuse what would carry one.
`gitws.Options.Hidden` is required of a `Git` that commits or pushes (`gitws.HidesNothing`
says there is nothing to hide); the engine makes its own view for each workspace from the
policy, with case folded everywhere. **A hidden path is named to no one**, not to a model
and not to the embedder: a refusal's reason and its details carry a count (`hidden_total`, and
for a push the commit, `hidden_commit`), a checkpoint and a save count them (`left_out_hidden`),
`status` and `diff` leave them out and count them (`hidden`), and what a command changed and
a restore put back count them too (`Engine.ChangedBy`'s second result, `gitws.Restored.Hidden`).
The engine's own Go callers judge a path by name (`Git.Hides`, `Git.Reveal`), and say none. `PushPlan.Files` lists no
hidden path either: `HiddenCount` counts them, `FileCount` is all. A path both hidden and protected is hidden.
An embedder that wants a name asks the owner. A push is judged over every commit it sends, not only the
head's tree. `Engine.Checkout` refuses a checkout of a snapshot, and one that would destroy a
tracked hidden file; a stray hidden file does not block it.

An embedder that read hidden paths out of `left_out` or out of a refusal's `hidden_path` details
reads `left_out_hidden` and `hidden_total` now, and no name: `gitws.HiddenIn` answers the count alone, and
`Engine.ChangedBy` answers `(files, hidden, known, err)`. `only_left_out` is true when the tree is dirty
by hidden or protected paths alone. A commit made outside the engine
(by hand, or by a command where commands are not confined) is judged at the push. Code that
takes `gitws.Git` from `Engine.Git()` gets this view; one that builds its own `gitws.Git` gets
none unless it calls `Hiding`.

## Closing an engine

`Engine.Close(ctx, reason)` kills every process the engine started (foreground commands,
background processes, checks), closes the proxy endpoint and the state, and then waits:
for each of those processes to be reaped, for each background process's end to be
recorded, for each call that ran a foreground command to have answered (its output's file
read and let go of), and for any change to the files to have finished (a change whose
check was killed puts its files back first). Only then does it remove what it made under
the runtime directory (`t/`, `ports/`, `out/`, and the directory itself when it is empty). When
Close returns nil every process the workspace started that the engine can reach has ended
and no call is reading the workspace's files; the embedder may remove its directories.

The wait has a bound of its own, `engine.CloseBound` (ten seconds), on the engine's timer
(`Config.After`). The caller's context does not shorten it: a context that is already done
neither skips the wait nor the removals. At the bound Close stops waiting, removes nothing,
and answers an `*engine.Unfinished` (found with `errors.As`) naming what had not ended. The
state is closed at the first Close either way, so its lock is given back.
A process whose end was still being stored at the bound is named as unfinished. The engine does not
cancel the put of an output (an output it could not store would be lost), so a put that hangs may
still write late, after Close has answered: do not remove the state's directory until a later Close
answers nil.

What an embedder does with that answer, in order:

1. Leave the workspace's directories as they are: the tree, and the runtime directory with
   `t/`, `ports/` and `out/` in it. Something may still be using them.
2. Log what was named. Each `Unended` has `What` (`process`, `command`, `call`, `change`
   or `detached`), `Process` (a background process's id, else empty), `PID` (0 where there
   is none) and `Command`, which may be logged as it is:
   - for a `process`, `command` or `call`, the command line as the caller gave it,
     redacted of the values of the workspace's exposed secrets with the values the
     command's redactor still holds, on one line and cut to `engine.UnendedChars` (200)
     characters with `…`; where the redactor holds no values any more and the workspace
     exposes secrets, the program's name alone (the base name of the line's first word);
   - for a `detached` process, the program's name as the system gives it (at most 16
     characters on macOS, 15 on Linux), never its arguments;
   - for a `change`, empty.
   `Unfinished.Error()` says the same, each line cut to 120 characters.
3. Let its own sweep of stale workspaces come for the directories later, or call `Close`
   again, which waits again and, when everything has ended by then, removes what is the
   engine's and answers nil.

On nil the engine has already removed what it made under the runtime directory: `t/` (the
commands' home and temporary directory, whatever a command left there), `ports/` and
`out/` (the commands' output files), each whole. It then removes the runtime directory
itself only if it is empty: a file the embedder put there is left, with the directory,
and Close does not fail on it (tested). An embedder that keeps nothing of its own there
finds the directory gone.

A call in flight when the engine closes answers its caller as before: a foreground
`shell` command answers that it was killed (or its result, when it ended first), and a
command that had not started yet is refused `conflict.workspace_closed`. A program the
embedder runs itself from `Prepare` is not tracked: Close does not wait for it, though
its look ends it (below).

What the engine can reach is what it tracks, the processes it started and their process
groups, which it signals, and what its look finds. A process a command starts that leaves
the command's group (a program that daemonises itself calls `setsid`) is not in them.
The engine holds to one principle for such a process: it lives exactly as long as the
command that started it, on every confinement, as far as the engine can see.

- Under bubblewrap the command's PID namespace does it: the process ends when the
  command does. The engine does not look there.
- Elsewhere every command carries `LOA_WORKSPACE_MARK` in its environment. At a command's
  end (a foreground command, a background process, a check; a kill and a timeout are
  ends) the engine looks for processes carrying that command's marker that are in no
  group it tracks and ends them (the group each leads, then itself); while a background
  process runs, `Engine.Detached` and `RunningDetached` list what it detached, and its
  kill ends that too; `Close` ends everything carrying the workspace's part, says in its
  log how many it ended, and names any that would not end in its `*Unfinished`
  (`What: "detached"`). Whatever names a detached process (`Detached.Name`, a result's
  `detached.names`, the log, `Unended.Command`) gives the program's name as the system
  gives it and never its arguments: what the look read of another process's arguments
  is not the engine's to repeat.
- The look is a best effort. On Linux it reads `/proc/<pid>/environ` of each process the
  engine's user may read: exact, unless a process ran a program again with an
  environment that leaves the marker out. On macOS it reads `sysctl kern.procargs2` of
  each process of the engine's user, and the kernel leaves out the environment of a
  program that is one of the system's own (a platform binary): so by the marker alone the
  engine finds a detached process only when its program is not one of the system's own. A
  detached `/bin/bash`, `/bin/sleep`, `/usr/bin/perl` or the system's `python3` is not
  found that way. Under Seatbelt, in a build with cgo, the engine also asks each process's
  sandbox, through Apple's private `sandbox_check`: every Seatbelt profile of the engine
  allows `file-write-flags` on two empty files in the workspace's runtime directory, one
  the workspace's and one the command's, which no other profile allows, and a process
  keeps its sandbox across fork, exec and `setsid`; so a detached `/bin/sleep` is found
  whatever its program (tried). A build without cgo, and a command under none, have the
  marker alone. A Homebrew python and a project's own build are (tried), and so is node as a
  person installs it, which is not one of the system's programs (reasoned). One look over this Mac's
  927 processes (640 of its user's) took 6.5 to 9.7 ms; it is made at a command's end,
  at a kill, at `Close` and when `process_list` is called, never on a timer.
  `Engine.Looks` says, in a sentence, whether the engine looks and how good the look is.

What each confinement then does, tried for a command that ends, one killed at its
timeout, and a workspace closed while the command runs (`engine/escape_test.go`, whose
detached program is `/bin/bash`, and the same tests with the test's own binary as the
detached program):

| Confinement | A detached program outlives its command and the workspace | What a survivor still has after Close |
|---|---|---|
| bubblewrap (Linux) | no: the command's PID namespace ends it | nothing |
| none (Linux) | no, unless it cleared the marker from its environment | everything its user can reach |
| Seatbelt (macOS) | no in a build with cgo (the engine asks its sandbox); in a build without cgo, only when its program is one of the system's own | the root, writable; not its temporary directory, which it cannot make again once Close has removed the runtime directory (where the embedder keeps a file of its own there, the directory stays, and it can: reasoned, not tried); no network (the proxy's endpoint is closed with the workspace) |
| none (macOS) | only when its program is one of the system's own | everything its user can reach: the root, its temporary directory made again, the network directly |

So nil from Close says that everything the engine tracked has ended, and everything its
look found; only under bubblewrap does it say that nothing the workspace's commands
started still runs. On macOS and with no confinement an embedder's removal of the tree
can still race a detached process the look did not find.

A program the embedder runs itself from `Prepare` carries the marker too: `Close` ends
it, and what it detached, as it does a command's.

## Saving a workspace so that it outlives its host

An embedder that runs a daemon on a machine that can disappear needs a way to say "commit
what is there and send the workspace's branch", before it stops the host and on a cadence,
so that a new host can be rebuilt from the remote alone.

**In process, `Engine.Save(ctx, reason)`.** It checkpoints a dirty tree and pushes the
branch the tree is on to the remote's branch of the same name, through the engine's own
push (`PushTo`, the embedder's path, not the model's `git_push` tool), gated as that is (the
steering check, the plan, the judgement of protected and hidden paths), and never forces. The
tree's head must be on the workspace's branch (`Config.Branch`, which a save requires: with none it
refuses, `CodeSaveBranch`, nothing committed; the daemon sets it to the branch its tree is on at
its start); another branch and a detached head refuse with nothing committed. It takes no branch name. It needs `Remote.Credential` (a way to a credential) and
not `Remote.Push` or a policy of `push: branch`: the leave to push is a model's, and a
workspace whose model may push nothing is still saved by its embedder. It is serialized with
other saves (one lock; a second waits, and the engine's log says so).

**A save is not reviewed work.** It commits what the tree holds and sends it, whether or not
anyone approved it, so an embedder that delivers work on the branch only after a review sets
`Config.SaveBranch` (the daemon: the spec's `save_branch`): a save then pushes the checkpoint to
`refs/heads/<SaveBranch>` (the same gated push, judged against what the remote has there) and
never writes the workspace's branch, which only an approved push (`git_push`) writes.
`SaveResult.SaveBranch` says where it went, and `BranchSaved`, `Pushed` and `Diverged` speak of that ref,
while `Branch` stays the workspace's own. A save branch is another name than `Config.Branch`
(`engine.New` refuses it otherwise). `gitws.Git.PushToBranch` and `PlanPushToBranch` are the push and
its plan to a named ref; `gitws.CloneRequest.SaveBranch` is the rebuild's half: a tree that opens an existing
branch begins from the save ref where the remote has it (`gitws.OpenedFromSaveBranch`, `Cloned.From`
names the ref), else from the branch, else from the ref.

- The checkpoint leaves out the protected paths, as `Checkpoint` does, and also every path
  the owner hides from reading (`deny_read`, the built-in list included), which
  `Checkpoint` carries as it carries any other. The protected ones are named in
  `SaveResult.LeftOut`; the hidden ones are only counted, `SaveResult.LeftOutHidden`.
- `SaveResult` says what was done even where the error says why not all was:
  `BranchSaved` (the remote's branch is at `Head`), `Saved` (that, nothing left out, and the
  tree changed by nothing after the checkpoint, `ChangedDuring`: a save that left a path out is
  not `Saved`), `Checkpoint`, `Pushed`, `LeftOut`,
  `Diverged` (a branch that moved: the remote's head, and how many commits each side has
  that the other lacks where that commit is already in the repository; `Known` says so.
  Nothing is fetched, merged or rebased) and `CheckpointErr` (a checkpoint that could not be made,
  which does not hold back the commits already made: they are pushed).
- Snapshot refs are not sent. `SaveNeverTravels()` says, in words to relay, what a new host
  built from the branch does not have: ignored files, snapshots, running processes and
  their output, the record of answered call ids.

**Through the daemon, `POST /control/save`** (`docs/serve.md`, "Control routes"): the same,
on the daemon's listener behind its token, with the credential in the body where the daemon
takes the caller's. It is a route and not a tool, so a model never sees it.

What a new host needs beyond this is the embedder's: the remote's branch to place a
workspace from, the protected paths a save left out (the answer names them, and counts the hidden ones), and whatever the list of
what never travels names that its work depends on.

**Placing the new host: a plain clone, `gitws.CloneFrom`, or the daemon's `PUT
/control/setup`.** `gitws.Place` makes a work tree of a mirror under git's home, which a
host with one workspace and a volume for the tree alone does not want. `CloneFrom(ctx,
Remote, CloneRequest{Dir, Ref, Branch, Existing, AfterClone})` clones the remote into an empty directory through
the gated argument set (the credential only down the pipe, only when the remote asks, as the
operation `git_fetch`), checks the branch out, and says where it opened: `OpenedFromRemoteBranch`
where the remote already has a branch of that name and `Existing` is `ExistingOpen` (the saved work); with the zero `ExistingRefuse` a branch the remote has is refused, `CodeBranchExists`; else `OpenedFromRef`. `AfterClone` is called once the clone is made and before the branch is checked out, for a marker. It
refuses a directory that holds anything and a branch that is the ref, as `Place` does, and a
clone that fails takes away what it wrote. An embedder that opened the tree at a branch the remote already had tells the engine
(`Config.Restored`: the branch, the commit and when it was made), and `workspace` says `restored` with
`not_restored`, the list a save returned. The daemon does all this at its first call
(`docs/serve.md`, "Setup at first use").

## What each embedder brings

| | Arbor | Workspace daemon | hosted sandbox daemon |
|---|---|---|---|
| Who may call | the node's access rules; the agent's `ws_` tools | the daemon's own token check, or the Uplink's front door | the edge's front door |
| Confinement | the node's sandbox setting | the owner's setting; protects the machine | the edge's; a disposable machine |
| Credentials | the node's connections and secret plane, resolved in process, where nothing is sealed; to a workspace on another host nothing goes (sealing is withdrawn, `docs/decisions/sealing.md`) | the owner's setup: today the repository's credential in a file on its own machine; a keychain or a file through one source, to come; a remote source, only if one comes | released by the edge's own service (the hosted service's repository, `docs/sandboxes-secrets-questions.md`); not sealed |
| Git and gated credentials | the engine's gated git; nothing attached to a request | the engine's gated git; nothing attached to a request until the engine's own attach is built | attached at the edge (seam 10); an exposed secret given to the daemon when the machine starts and at each wake |
| Extensions | none | none: the baseline and no more | all of the hosted sandbox service's extras |
| Wide undo | git snapshots | git snapshots | disk checkpoints, and git snapshots |

## A daemon of the embedder's own as a machine's first process

The engine waits for the processes it started and for nothing else, and it must not be
otherwise: a wait for any child in the process that runs it would take a command's exit
status. On Linux, what a command leaves behind is given to the first process of the
process namespace when its parent ends (with the confinement `none`; under bubblewrap it
stays in the command's own namespace), and stays a dead entry until that process waits
for it. So an embedder whose own daemon over the engine may be a machine's first
process, as the hosted sandbox service's daemon is, must have something else be the reaper: a container
init, or this repository's.

`reaper.Main` is that init, in a package with no engine in it and nothing of this
repository's imported. It is the first thing the `workspace` binary's main does, after
the confinement's helper. An embedder's main calls it first too:

```go
if code, ok := reaper.Main(os.Stderr); ok {
	os.Exit(code)
}
```

Where the process is not the first process (anywhere but Linux, always) it does nothing.
Where it is, it runs the binary again as its one child, with the same arguments and
environment, passes on the signals that stop it, reaps every child, and answers the
child's exit code once the child has ended (`docs/serve.md`, "As a machine's first
process"). An embedder whose binary is also the confinement's helper checks for the
helper first, as `cmd/workspace` does.

A daemon that is not the first process, in a container whose first process does not reap
either, is not served by this: what its commands leave is given to that first process,
not to the daemon. The cure there is the container's (an init, or the daemon as its
command). The init could be offered for that case too, by making itself a child
subreaper (`PR_SET_CHILD_SUBREAPER`), which a flag would ask for; it is not built.

## Environment values for one call

An embedder that resolves a secret on its own side sends its value with the call it is for:
`engine.Call.Env` (an `engine.CallEnv`, a map of names to values that prints and marshals its
names and never a value), read by the `shell` operation and by `Engine.Start`, like `Approved` never
taken from the arguments a caller sent. Through the daemon the same is `_meta` under
`run.loa.workspace/env`, where the owner set `shell.caller_env` (`docs/serve.md`). The command has the
values for itself alone; what it prints is redacted of them as it is taken in, as the output of an
exposed secret is, each shown as `[NAME]` (the label `Config.SecretLabel` gives, so an embedder's own
form of a label holds); the engine keeps them nowhere and lets go of them when the command's output
has ended (a background process holds them for its life). `Engine.CheckCallEnv` judges them (names
the engine sets, the loader's and git's, the shell's startup variables and the ones the policy's `Env`
sets are refused (the table is in `docs/workspace-1.md` §3.7, and `engine.CallEnvRules` is the same list); 32 variables, 4 bytes to 16 KiB a value, 64 KiB in all) and the engine judges them again before it runs
anything, so an embedder that never meets a tool is held to it as well; the refusal is
`req.invalid.params`, naming the variable and never the value. A value of one to three bytes is refused, since no output is redacted of it. Values are for the workspace's own commands, which can read them: on macOS under Seatbelt a command can read another process's environment, so a background process's values are readable by every command there (docs/workspace-1.md §3.7).
