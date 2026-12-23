# The engine here: one for each workspace, its state on the workspace's disk

**A draft, written 2026-11-12 by `workspace`; the coordinator answered its two questions and
the Arbor side its four the same day, from the engine's code, and their answers are in.** It
is the design on paper of what the engine becomes once it has moved here, before any of
it is built. It was written from reading
the engine in Arbor at `861a8f0c`, and it changes nothing there. Where it proposes, it
says so; nothing in it is decided.

The engine arrives in Arbor's shape: one engine and one store serve every workspace on a
node. The contract's shape is one engine for one workspace
(`docs/workspace-1.md` §1; `docs/embedders.md`). This document is the path from the
first to the second.

## 1. What the engine holds today, and whose it is

The engine's store has three tables. Sorted by who needs each fact:

| Today | What it holds | Whose it is, in the contract's shape |
|---|---|---|
| `coding_workspace` | the session, the app, the partition, the actor's name, the alias opened, the mirror, the clone's path, the branch, the base, the head, the state (open, forked, closed, pruned), the fork's origin, the policy, the times | **The embedder's.** Every one is about a workspace's life or about Arbor's session. One engine is one workspace: it is constructed with its root and its policy and has no row for itself |
| `coding_process` | a process's id, command, directory, process group, state, exit, ports, reason, output's handle, times | **The engine's.** It is the state of the workspace |
| the same row's `waits` | the held calls waiting on the process | **The embedder's.** A held call is Arbor's; the engine tells the embedder when a process changes (seam 5) |
| the same row's `node`, `session`, `app` | which node runs it, and whose it is | **The embedder's**, or nothing: one engine is on one machine |
| `coding_approval` | a person's approval of a command, for a session | **The embedder's** (`docs/workspace-1.md` §7; extraction step c) |

So of the store, only the processes stay, and they stop being rows in a table that many
workspaces share.

Three things this sorting splits that both sides need (from the Arbor side):

- **A wait.** The held call is Arbor's, but its condition is judged inside the engine:
  a wait on output registers a pattern that the process's line reader tests as each line
  is printed, and a wait on listening is answered from the ports the watcher reads. So
  the waits can leave the row only once the engine tells the embedder, in process, that
  a process exited, began listening, or printed a line matching a named watch (seam 5;
  the contract's `watch`, `docs/workspace-1.md` §6.4). Without those events the module
  would have to poll. The events come first; the waits move onto them.
- **Where a repository's git directory is.** §4.
- **What the engine must still be told of a workspace it has no row for:** its root, its
  policy, the author of its commits, the scope its secret references resolve in, and
  where a process's whole output is kept. All are handed in at construction (§2), or are
  the engine's own files (§3); none is lost with the row.

What the engine will hold that it does not today:

| New | What it is |
|---|---|
| Receipts | each change set's record, with what was there before, and the journal that makes a change land whole across a crash (`docs/workspace-1.md` §6.3) |
| Call ids | the id a caller gave a call, recorded on the process or the receipt it made, and a bounded memory of the rest (§3.7) |
| Snapshots | an index for each repository, and what the guard knows of it (`docs/decisions/snapshots.md`). The snapshots themselves are refs and objects in the repository |
| A process's whole output | kept as a file, where today it goes to the node's blob store |

## 2. The engine's face

Proposed.

```go
e, err := engine.New(engine.Config{...})   // one workspace
defer e.Close(ctx)                         // quiesce: nothing is lost that is on disk
```

`New` is given, and validates strictly (an unknown or contradictory setting is an error,
not a default):

| Given | What |
|---|---|
| `Root` | the workspace's directory |
| `StateDir` | where the engine keeps its state (§3). The embedder chooses it, and it is under a path that confinement covers |
| `Policy` | typed: what a command may reach, the hidden and protected paths added to the contract's, the environment a command gets, the limits, the timeouts, the approval rule's data, the snapshot settings, the call bound |
| `Manifest` | the sources and the grants (`docs/design.md` §8) |
| `Clock`, `IDs`, `Random` | handed in, as now |
| `Limiter` | optional: an embedder with many workspaces hands every engine the same one, and the engine asks it before starting a process (the node's ceiling) |
| `Author` | who commits, for this workspace; a call in process may carry its own |
| `Secrets`, `IsSecretRef` | the embedder's resolver, and what it treats as a reference |
| `Credentials` | the resolver for "this workspace needs X" (seam 9) |
| `Events` | where every event goes, in order and numbered (seam 5) |
| `Links`, `Snapshots` | optional providers (seams 11 and 14) |
| `hosted sandbox` | the node's detected strategies and the helper's command line, made once by the embedder and shared |
| `Logger` | `slog` |

What goes away from today's `Deps`: `Store`, `Home`, `Roots`, `Node`, `PruneEvery`,
`Blobs`, `Notify`, `Credential` and `LostReason` as they are. A store is not handed in;
pruning, the home of clones and the list of roots are the embedder's; the reason for
processes found gone is given at `New` (seam 6).

The typed operations are methods of the engine (`Read`, `Edit`, `Shell`, and so on), each
taking and returning Go types. The tool layer (`tool/`, already here) sits over them and
is where a definition, a schema and a refusal's form are held; the MCP binding sits over
that. Arbor calls the tool layer in process.

**An engine holds running processes**, so it lives as long as its workspace is in use.
An embedder with many workspaces keeps the engines of the workspaces that are open and
constructs one when a call arrives for a workspace that has none. Constructing an
engine is cheap: it reads its state directory and starts no process of its own. An
engine with a running process is never discarded.

**What an engine does on its own while it lives**, which one watcher does for a whole
node today (from the Arbor side; a tick of 500 ms):

- reads which loopback ports each of its running processes listens on, records them,
  and gives them to the workspace's proxy endpoint, which admits loopback only to the
  workspace's own ports. Without this a command cannot reach the server it just started;
- sizes the tree while processes run, and kills the workspace's processes when it is
  past its quota;
- at `Close`, kills every process and closes the endpoint.

What the watcher does today that becomes the embedder's: noticing a held wait whose
deadline passed, and removing the trees of workspaces closed longer ago than their
keep.

## 3. The state on disk

Proposed. `StateDir` holds everything the engine must find again after it stops, as
ordinary files:

```
version                     the format's number, one line
lock                        held while an engine is using this directory
processes/<id>/meta.json    one process: command, directory, state, exit, ports, kind,
                            the caller's call id, times; replaced whole by rename
processes/<id>/output       what it printed, appended as it prints
processes/<id>/watches      the first line matched for each declared watch
receipts/journal            appended and synced before a change set touches a file;
                            read at start to finish or undo a change a crash cut short
receipts/<id>/meta.json     the paths, their versions before and after, the call id
receipts/<id>/before/<n>    what was there before, for each file
calls                       a bounded memory of call ids that made neither a process
                            nor a receipt, with their answers
snapshots/<repository>      the snapshots' index for that repository, and the guard's state
tmp/                        scratch; emptied at start
```

**Files, not a database.** The engine's state is a few hundred small records, each read
by its id or listed whole, with one append-only journal. The SQLite driver adds 3.9 MB
to a static linux/amd64 binary (6.4 MB against 2.6 MB for the same program without it),
and the engine is copied into every hosted sandbox image, where its size is a feature
(`docs/embedders.md` need 2). Files are also what a checkpoint of the disk saves
without anyone thinking about it. The cost is that the moved SQLite and memory stores
and their contract suite are replaced, not kept; their tests' cases carry over to the
file store.

**Agreed with the coordinator (2026-11-12): files, on four conditions**, because a durable store
kept by hand is where a project of this kind gets hurt.

1. **The store stays an interface with two implementations, memory and files, and one
   contract suite over both.** The memory one models the failures: a crash between a
   write and its rename, a journal whose last record is torn, a full disk, a directory
   from a newer version. The cases of the SQLite and memory stores that arrive are
   carried into that suite before those stores are deleted, not after.
2. **The durability rule is stated once and tested.** A record is written to a temporary
   file, synced, renamed over the old one, and the directory synced. The journal's
   append is synced before the change it describes touches the tree. A torn tail is
   found by a length and a checksum on each record and dropped at start, never guessed
   at.
3. **One writer.** `New` takes the operating system's advisory lock on a file in the
   state directory or fails, saying plainly that another engine has this workspace. The
   lock goes with the process that held it, so nothing is taken over (§8, step 1).
4. **The version is in the directory from the first release**, and migration has a test
   from that release on: an old directory opened by a newer engine, and the refusal for
   a directory newer than the engine.

**Versioned, and migrated forward at start** (need 6):

- `version` is written when the directory is made. `New` reads it first.
- An older number: `New` runs each step from that number to its own, in order, under the
  lock, before anything else is read. A step is a function from one format to the next.
  A step that fails leaves the directory as it was, and `New` fails with the reason.
- A newer number: `New` refuses, naming both numbers. An older engine never guesses at a
  newer format. (A hosted sandbox restored from an old save runs under a newer engine; the
  other direction is a platform's mistake.)
- A fixture of every format that has shipped is kept in the tests, and each is migrated
  and read by the current engine. Before release there is one format and no steps.

**What is not in the state directory:** the workspace's files; a secret, ever; the
policy and the manifest (handed in at every `New`, so the embedder's current settings
always win).

**After a stop.** A process found in `meta.json` as running, whose process group is
gone, is marked `lost` with the reason given at `New`, and an event says so. An engine
that starts under a restored disk finds every process lost, which is right.

**When the root and the state are not from the same moment.** On a hosted sandbox the two may
be saved and restored together; on a Workspace they are not, and either may be put back
without the other. The engine must come up sane in every case, and the rule is that
the state never claims more than the tree shows:

- *The root is older or newer than the state* (the tree was restored, or edited while no
  engine ran). A receipt is good only for files still at the version it left; its
  revert already refuses otherwise, naming the files, so a receipt whose files have
  moved is inert, not wrong. The journal at start finishes or undoes a change only
  where every file is at the version the journal recorded for one side or the other;
  where it is not, the entry is dropped and an event says a change could not be
  recovered. A snapshot's index is only a cache: git compares it with the tree, and a
  wrong one costs time, not correctness. The snapshots themselves are in the
  repository, so they travel with the root.
- *The state is older than the root's processes* cannot happen: processes do not
  survive a stop.
- *The state is missing* (a new directory beside an old root): the engine starts empty.
  Earlier snapshots are still in the repository's refs and are found there.
- *The embedder tells the engine the tree was replaced* while it runs (seam 6): the
  engine does at once what it does at start.

## 4. A workspace that is not a repository, or holds several (E2)

Proposed.

- **The engine does not clone, and has no branch of its own.** Today `Open` makes a
  mirror, a work tree and a session's branch. Putting a repository in place is a
  **source** (`docs/design.md` §8): the baseline's git source puts a repository at a ref
  at a path under the root, when the workspace is made. The embedder calls it; Arbor's
  module calls it with its alias, its mirror and its session's branch, which stay
  Arbor's ideas. The mirror that many of a node's workspaces share is an option of the
  git source (a reference repository the embedder names), not something the engine
  keeps.
- **Repositories are found, not declared.** At `New`, and after every command, the
  engine looks for repositories under the root: a `.git` at the root, and in
  directories to a depth the policy sets (2 by default), not entering one repository to
  look for another, and never following a link out of the root. A command may make one
  (`git init`, `git clone`), and the next call sees it.
- **The git tools take `repo`**, a path, and default to the only one. With none they
  refuse and say so (`docs/workspace-1.md` §6.5).
- **Everything else works with no repository**: the file tools, the shell, processes,
  receipts. Listings then walk the tree, where today they ask git which files are
  tracked; the ignore rules of a workspace with no repository are the policy's hidden
  patterns alone.
- **Snapshots are for each repository**; a workspace with none has no snapshots, and
  `restore_files` is listed and refuses until a repository exists, unless the embedder
  supplies its own provider.
- **A fork** is the embedder's: Arbor's module opens a new workspace with a git source
  at the commit its own records name. The engine's `Materialize` goes.
- **A repository's git directory may be outside the root.** Today a workspace is a work
  tree of a mirror, so its `.git` is a file that points into the mirror, and every
  command's confinement lists the mirror as a path the command may reach, or `git` in
  the shell does not work. That holds for any repository whose git directory is
  elsewhere, whoever put it there. So for each repository it finds, the engine asks git
  where its directory and its common directory are, and makes them reachable by a
  command as the policy allows, without the embedder naming a mirror. Push goes to the
  remote the repository itself has configured.
- **The git source also takes a repository away**: removing a work tree is an operation
  against the mirror, so the source that put it there offers its removal, for the
  embedder to call when it prunes.

## 5. What Arbor keeps, and builds on its side

For the Arbor side to say whether this is right and what it costs.

- Its own table of workspaces, with everything in `coding_workspace` today, in its own
  stores (the Postgres one included). Listing a session's workspaces, closing, pruning
  after `coding.keep` and deleting a session's are queries on that table, followed by
  removing a root and a state directory.
- The held calls: the module holds a call on a process and answers it when the engine's
  event says the process changed. The engine keeps no `waits`.
- Approvals remembered for a session, and the asking.
- A map of live engines by workspace, and the node's limiter handed to each.
- At a node's start the module constructs the engine of every workspace that had a
  process recorded as running, not only of those with a held call, or a lost process is
  never marked. So that it need not construct every engine to find out, the engine
  offers a function that reads a state directory and says whether it records a running
  process, without taking the lock. The other workspaces' engines are made on demand.
- The state directories live under the node's coding home, so they survive a restart
  of the node on the same machine; never in a temporary directory.

## 6. The order, as releases Arbor can follow

Each is one or a few pull requests here and one version for Arbor to bump to. Before
release there is no backwards compatibility, so each changes a shape once.

| Release | What changes | What Arbor does at the bump |
|---|---|---|
| `v0.1.0` | the move; nothing else | switches its imports |
| `v0.2.0` | `enginetest` from the ported fixture; approvals leave the engine; the events of seam 5 (a process exited, began listening, matched a named watch), with the waits moved onto them | takes the approvals and the waits into its own module, answering a held call from an event |
| `v0.3.0` | `engine.New` for one workspace (`Root`, `StateDir`, the typed policy, the limiter), its state as files, versioned, and the workspace's row gone from the engine, together: they are one change seen from two sides | takes the workspace table into its own stores, constructs an engine for each workspace, and removes the engine's tables; its Postgres store is rewritten once |
| `v0.4.0` | sources; repositories found; a workspace with none or several; `Open` and `Materialize` gone | opens through the git source |
| `v0.5.0` | the engine's defects | bumps |
| then | the tool layer over the engine's operations, the contract as data, the change set and versions (step e) | moves its `ws_` tools onto the tool layer |

The cut between `v0.2.0` and `v0.3.0` is Arbor's: narrowing the SQL store to processes
as a step of its own would have Arbor rewrite its Postgres store twice, and moving the
workspace's row out while one engine still serves many workspaces means handing the
engine a root and a policy on every call, which is most of the per-workspace engine
already.

## 7. The events, and the waits moved onto them (the third piece of `v0.2.0`)

**Agreed with the Arbor side (2026-11-12), who read it against Arbor's module and added six
points, all taken and marked below. Built and tagged in `v0.2.0` the same day
(`engine/events.go`), with one thing more that the Arbor side found in the building: a reader's
place is a cursor, an epoch and a number, because a number alone cannot say which
numbering it was read from. Where this section says a reader's number, read its cursor.** It follows Arbor's five conditions: a callback that
is the wake and not the only copy; a read beside it; numbers for each workspace; a stated
answer for a restart; and nothing more for Arbor's local provider of its HTTP protocol.

**What the engine does today.** A wait is a row on the process (`Waits`: the agent, the
call, the condition, the deadline). The watcher tells the embedder "this workspace's
processes moved" (`Deps.Notify`), the workspace's next step sends the operation `process
notice`, and the engine answers it with the calls whose condition holds
(`PendingAnswer`). The engine therefore knows what an agent's held call is, and when it
times out. Neither is the engine's to know.

**What the engine does after.** It says what happened, in order. The embedder holds the
calls and decides when one is answered or has waited long enough.

```go
// Event is one thing that happened to a workspace's processes.
type Event struct {
    Seq     uint64    // counts from 1 for each workspace, with no gaps
    Kind    string    // process.started, .exited, .listening, .matched, .lost
    Process string    // p1, p2, ...
    At      time.Time // the engine's clock
    State   string    // exited, killed, lost               (exited, lost)
    Exit    int       //                                     (exited)
    Reason  string    // why it was killed or lost           (exited, lost)
    Ports   []int     // every port it listens on now        (listening)
    Watch   string    // the watch's name                    (matched)
    Line    string    // the first line that matched, with secrets replaced (matched)
    Offset  int64     // where that line begins in the output (matched)
}

// Deps.Events is the wake: workspace `actor` has events up to `upTo`.
// Called from one goroutine, in order, outside every lock of the engine.
// It must return soon. An error is logged and the engine calls again at its
// watcher's next tick, with the newest number, until it returns nil.
Events func(ctx context.Context, s SessionRef, actor string, upTo uint64) error

// EventsAfter reads the workspace's events after number `after`, oldest
// first, at most `limit`. `last` is the newest number there is. `gap` is
// true when events after `after` are no longer held, or `after` is past
// `last`: the reader then lists the processes and goes on from `last`.
func (e *Engine) EventsAfter(ctx context.Context, actor string, after uint64, limit int) (events []Event, last uint64, gap bool, err error)
```

- **The read is the copy.** The engine keeps each workspace's last 1,024 events in
  memory. An embedder's step reads from the number it last committed in its own state,
  so a lost wake, a wake that failed and a step run twice are all harmless.
- **The wake is coalesced** (Arbor's point 4, today's rule in the new terms): after a
  wake returned nil, the engine does not wake for that workspace again until
  `EventsAfter` has been called for it; then it wakes again if there are events past
  what that read returned. A process that prints matches or changes ports quickly costs
  the embedder one post, not one for each event.
- **Numbers are a workspace's**, so they keep their meaning when an engine is one
  workspace's.
- **A restart is a gap.** The events are in memory and the numbers begin again at 1 when
  the engine starts. `Recover`, which marks the processes a stop left running as lost,
  raises `process.lost` for each in the new numbering and wakes the embedder. A reader
  whose committed number is past `last`, or simply is from before the restart, is
  answered `gap`: it lists the workspace's processes, which is the whole truth, answers
  the calls it holds from that list, and goes on from `last`. **A gap loses nothing**
  (Arbor's point 1): `process list` carries, for each process, everything the events
  carried: its state, exit, reason and ports, and its watches, each with its name, its
  pattern and, where it has matched, the line and the offset. Chosen over `Recover`
  returning what it marked: one rule covers the restart and a ring that rolled.
  *(When the state is files, `v0.3.0`, the numbers can be kept and a restart need not be
  a gap. The reader's rule does not change.)*

**Watches replace the waits' patterns.** A watch is a name and a pattern on a process;
the engine raises `process.matched` for the first line that matches each, once.

- Declared when the process starts: `shell` with `background` takes `watch`, at most 4
  of `{name, pattern}`, each pattern at most 256 characters (the contract's
  `docs/workspace-1.md` §6.4).
- Added to a running process: `process` gains the action `watch` (`id`, `name`,
  `pattern`). The lines already printed count: if one matches, the event is raised at
  once, and the reply carries the match (the line, the offset, the event's number), so
  the caller learns in that call what the engine already knew (Arbor's point 2). This is
  what a wait on an undeclared pattern becomes.
- **A watch is keyed by its pattern** (Arbor's point 3). A `watch` on a pattern the
  process already watches answers the watch there is, under the name it has, and adds
  nothing; so several waits on one pattern, or a wait tried again after it timed out,
  are one watch, and nothing needs removing. A process has at most 16 watches, the four
  it may be started with among them; a seventeenth is refused, naming the bound.

**The `process` operation.** `list`, `output` and `kill` are unchanged. `wait` no longer
holds anything: it answers what is true now. With `until` of `exit`, `listening` or
`output` (a pattern, or a watch's name) it answers the result when the condition holds or
can no longer hold, exactly as it does today, and otherwise `{"waiting": true}` with the
process's state and the newest event number. `notice` is gone, with `PendingAnswer`, the
row's `Waits`, `Deps.Notify`, and the reply's `held` and `answers` as the engine's own
operations set them.

**What Arbor does with it** (corrected by the Arbor side; Arbor's to build):

1. One waits component in Arbor, which both its module and its local provider of the
   HTTP protocol stand on. Held calls are rows in a table of Arbor's: the workspace, the
   call, the agent, the condition (keyed to a pattern, not to a watch of its own) and
   the deadline. They are not in the actor's state, because a deadline has to be noticed
   with no step running, and the module's service can scan a table and cannot read
   actors' states. The provider keeps its held waits in the reference server's database
   and survives its own restart with them.
2. An agent's wait: the module calls `wait`. A result answers the call. On `waiting`,
   for a pattern it calls `watch`, which may answer the match at once; otherwise the
   call is held in the table.
3. On a wake the module posts to the workspace's actor, as today. The actor's step calls
   `EventsAfter` from the number committed in its state, which is the one thing that
   does live there, and answers each held call whose event came. On `gap` it lists the
   processes and answers from the list.
4. A deadline that passed is noticed by the module's service, which posts to the actor
   as for a wake; the step answers `timed_out`.
5. The `coding.process` facts are raised by Arbor from the events, which also ends the
   defect of every process's fact repeating after a restart.

Confirmed: `process.exited` with the state `killed` covers a kill by `process kill`, by
a timeout and by the engine stopping, each with its reason.

**What stays as it is in `v0.2.0`:** the engine's watcher, which reads the ports and
sizes the tree; the processes' rows in the store, without `Waits`; `Deps.Output`.

**Tests.** The engine's process tests that hold a call and read a notice are rewritten
onto events, each keeping what it asserts: a wait until exit, until listening, until a
matching line, a line printed before the wait, a process that ends before its condition,
a process found lost at start. New: the numbers have no gaps; a read after a rolled ring
and after a restart is a gap; a wake that fails is repeated; a watch matches once; four
watches at most; `EventsAfter` is bounded. No test waits on time: the clock is the
test's, and an event is a fact a test waits on.

## 8. `v0.3.0` in steps

**Proposed, for the Arbor side and the coordinator to correct before any of it is built. the coordinator has read it
(2026-11-12): the steps and their order stand, with the lock as it is now written in
step 1, the journal left out of step 1 as proposed, and the tag and Arbor's bump landing
the same day (below). the Arbor side has read it too, from `v0.2.0`'s code: its answers to the
four questions at the end are written into the steps, and the questions are gone.**
`v0.3.0` is the
engine for one workspace, its state as files, and the workspace's row gone from the
engine, together (§6). It is the release that costs Arbor the most, so it is cut into
pull requests that each stand, and Arbor bumps once, at the tag. Between tags `main`
may hold the engine in both shapes; nothing imports `main`.

**What `v0.2.0` leaves in the engine that is not one workspace's:** the `Store` with its
workspace rows (`Create`, `Get`, `List`, `Materialize`, `SetHead`, `Close`, `Prune`,
`Closed`, `Delete`, `DeleteSession`) and its process rows keyed by actor; every
operation taking the workspace's row as an argument; `Open`, `Ready`, `Close`,
`Checkpoint` and `Prune`, which read and write that row; the map of live workspaces;
and limits counted across a node.

**Step 1. The state of one workspace, as an interface with two implementations**
(`engine/state`). Nothing uses it yet.

- The interface is what one engine needs to find again: a process by its id, the list,
  create and save; later, receipts and call ids. No workspace rows, no sessions, no
  node.
- `state/memory` and `state/files`, and one contract suite over both
  (`state/statetest`), with the coordinator's four conditions as its cases:
  1. the memory one models the failures: a crash between a write and its rename, a
     record half written, a full disk, a directory from a newer version;
  2. the durability rule, stated once and tested: a record is written to a temporary
     file, synced, renamed, and the directory synced;
  3. one writer, by the operating system's advisory lock on a file in the directory
     (`flock`, through the standard library or `golang.org/x/sys`), held for the
     engine's life. It goes when the process goes, however it dies, so there is nothing
     to take over and nothing to guess: no process id is read from a file to decide
     whether a holder is alive, since ids are reused and a directory restored from a
     checkpoint carries a stale file. The file may say who took the lock and when, for
     the refusal's reason only, never for the decision. Tested: a second open in the
     same process, and one from a child process, is refused plainly; a holder killed
     without closing leaves a directory that opens at once. On a filesystem that has no
     such lock the engine refuses to start, with the reason; it does not run unlocked;
  4. the version in the directory from this first release, with the test that an older
     directory is migrated at open and a newer one is refused.
- The process cases of today's `storetest` are carried into `statetest` in this step,
  before the old stores are deleted in step 3, not after.
- Receipts and the journal are not in `v0.3.0`: they come with the change set (step e of
  the order above). The interface is shaped so that they are added to it, and
  the coordinator's condition for the journal applies then and is not to be lost (adding it is
  an addition to the interface, not a change of what step 1 ships): its append is
  synced before the change it describes touches the tree, and a torn tail is found by a
  length and a checksum on each record and dropped at start, never guessed at (§3).
- A process's whole output becomes a file of the state (`processes/<id>/output`), where
  it goes to the embedder's blob store today. That ends defect D3. The blob store holds
  more than that today (the Arbor side): a diff past 64 KiB and a foreground command's whole
  output are stored there under the app's name. They become files of the state too,
  kept by their digest, so the engine needs no blob store and knows no app.

**Step 2. Placing a repository becomes functions that keep no row.** Today `Open` clones
a mirror, adds a work tree on the session's branch and writes the row; `Ready` makes a
fork's row real; `Prune` removes a closed workspace's tree. In this step they become
functions over `gitws` that write no row: `Place`, `PlaceAt` (a fork, at a commit) and
`Remove`. The engine's `Open`, `Ready` and `Prune` call them and go on writing the row,
so nothing changes for a caller yet. This is the half of `v0.4.0`'s git source that
`v0.3.0` cannot do without, since Arbor must be able to place a repository once the
engine no longer keeps the row.

What they are handed and decide nothing of (the Arbor side):

- the credential, as a value. Today `Open` resolves it through the policy and the
  embedder's hooks; the embedder resolves it and hands it in, for a clone and for a
  fetch into a mirror that exists;
- the path the tree goes to and the name of its branch. Both are Arbor's naming, done
  inside the engine today (`clonePath`, `BranchOf`);
- the home for mirrors. One mirror for each remote, shared by workspaces, stays this
  module's;
- the roots a local workspace may be under.

What stays inside them, because each is a rule that should be written once: the check
of a local workspace (its path made canonical, inside one of the roots, the top of a
clone); that a workspace works on a branch of its own and not on the ref it was opened
from; and the default branch when no ref is named. They return the tree's path, the
mirror, the branch, the base and the head. `Remove` removes the tree and its branch's
work tree entry, says in its result what it did to the branch, and leaves the mirror.

As built (`engine/gitws/place.go`), with what the Arbor side asked of them:

- `Place(ctx, PlaceRequest)` and `PlaceAt(ctx, PlaceAtRequest)` answer a `Placement`:
  the tree, the mirror, the remote, the local clone, the branch, the base and the head.
  `PlaceAt` leaves the remote and the local clone empty: a fork's are its origin's.
- A refusal has a code of its own and a neutral reason, with the path or the name at
  fault in a detail, so that an embedder puts its own setting's name on it by the code:
  `req.invalid.place_source`, `auth.forbidden.local_root`, `req.invalid.local_clone`,
  `req.invalid.branch_is_ref`, `conflict.tree_exists`, `conflict.branch_exists`,
  `not_found.commit` (a fork's commit that is not in the repository).
- `CreateBranch(ctx, repo, branch, commit)` makes a branch at a commit with no work tree
  (a fork's branch, made before its tree is placed): the same commit again is done, another
  commit is `conflict.branch_exists`, the default branch `req.invalid.branch_is_default`, a
  commit the repository lacks `not_found.commit`.
- `RemoveWorkspaceRefs(ctx, repo, branch, PruneOptions{Grace})` answers `RefsRemoved{Refs,
  Pruned, Objects, Took}`. Under the repository's lock it deletes the branch, the heads a
  checkout saved of it (`<SavedRefs><branch>/<12 hex>`, matched exactly) and its snapshots
  (`refs/workspace/snapshots/<branch>/<n>`, all of them, and no other workspace's) and, in a
  mirror, the remote-tracking ref a fetch of the pushed branch left
  (`refs/remotes/<remote>/<branch>` for each remote, in the same `update-ref` transaction, so
  the mirror holds nothing of the session; `PruneOptions.KeepRemoteTracking` keeps it, and a
  person's local clone keeps its own), expires their reflogs, and in a mirror prunes with `git gc --prune=now`: what the workspace alone
  reached is gone when the call returns. A branch that ANY work tree has checked out, a
  person's own checkout in a local clone included, is `conflict.branch_checked_out`; the
  default branch is refused when the repository names one; a name that is not a branch is
  `req.invalid`. In a local clone the engine cannot tell a branch it made from one a person
  made (nothing marks it), so only a workspace's branch may be named. There only refs are
  removed and nothing is pruned (`Pruned` false): git's reachability cannot see work a person
  has not yet made a ref of. A second call removes nothing. Nothing is pushed or deleted on a
  remote.
- Snapshots are a workspace's own: `SnapshotOptions.Branch`, the branch the engine was
  configured with (`Config.Branch`), keys them, so an id (`s3`) means one thing for the
  workspace's life, a detached tree still snapshots, and a head that moves to another branch
  changes nothing. `Snapshots` and `SnapshotOf` take the branch. A workspace with no branch of
  its own (an engine with no `Config.Branch`) is keyed by the branch its tree is on, else by
  the tree's path; such a workspace is not one RemoveWorkspaceRefs can remove. A branch renamed
  afterwards (`git branch -m`, which only strategy `none` lets a shell do) leaves its snapshots
  under the old name. Numbering and the keep window (default 50) are per workspace.
  `Snapshot.Ref` names the ref. The snapshots' private index is not a root for git's gc, so a
  prune can take blobs only it names (a snapshot stopped after it added the files); the one
  failure that follows, write-tree's "error building trees", is answered by rebuilding the index
  from the repository's and taking the snapshot once more.
- The prune is safe now because of a hold on the repository's objects (`hold.go`): every
  git command the engine runs holds it shared while it runs, a snapshot holds it shared from
  its first object to its ref, and the prune holds it exclusively. The hold is **in this
  process**, like the mirror locks: one process owns a mirror and one `Git` a home; a second
  process or a second `Git` over the same home is not held off. Both waits take the context
  and end with it, unavailable and retryable. A prune waiting behind a long fetch or push
  simply waits within its context, and while it waits every new git command of that
  repository queues behind it. What the hold does not cover is a git the engine does not run:
  a `git commit` typed in a workspace's shell under strategy `none`, or another process's,
  can lose its commit to a prune between its objects and its ref (it fails with "nonexistent
  object"); under seatbelt and bubblewrap the mirror is read-only to the shell and this does
  not arise. An embedder that cannot accept it gives `PruneOptions.Grace`
  (`DefaultPruneGrace`, an hour), which keeps younger objects and so keeps the removed
  workspace's recent content until a later prune.
- A tree or a branch that is already there is refused, never adopted. After a crash
  between a place and the caller's record of it, the caller removes what it did not
  record and places again. So that the place made again succeeds, a branch of that
  name is taken when it is checked out in no tree and its tip is the commit the place
  would start it at: `Remove` leaves a tree's branch, and such a branch holds nothing
  (the Arbor side found that the two rules met, building Arbor on them). Any other branch of the
  name is still `conflict.branch_exists`.
- `Remove(ctx, mirror, tree)` always leaves the branch: it is what keeps a last commit
  reachable when it was never pushed. A tree already gone succeeds and says so.
- Two places on one repository at once are safe: a test holds it.
- `Adopt`, a field of both requests, answers a tree that is there as it stands. It is
  only how the engine's own `Open` repeats while the engine still keeps the row, and it
  is removed in step 3 with the row.

One thing is tighter for a caller: the provider's open (`OpenWithPolicy`) now refuses a
branch that is the ref it opens from, as `Open` always did.

The quota is not part of placing: it is the watcher's, and goes to the engine's
configuration in step 3.

**Step 3. The engine for one workspace.** The change of face.

- `engine.New(Config)`: the root, the state (step 1), the typed policy (validated
  strictly: an unknown or contradictory setting is an error), the author and the scope
  for secret references, the clock and ids, an optional limiter shared across a node's
  engines, the events' wake, the resolvers, the sandbox node, the reason for processes
  found gone.
- Every operation loses the workspace argument: `Method(ctx, call, op, args)`.
  `EventsAfter(ctx, from, limit)`; the wake loses its `actor`. `Recover` is part of
  `New`: the processes the state says were running are marked lost and raised.
- `Watch(ctx)` is one engine's tick (its ports, its quota, its owed wake), and **the
  embedder ticks** (the Arbor side): Arbor keeps its one loop and calls `Watch` on each live
  engine, and its tests step that tick by hand. The engine makes no ticker of its own;
  a daemon that wants one writes three lines.
- `Close(ctx, reason)` kills the processes and releases the state's lock. It makes no
  commit and does nothing to a tree that is dirty: the embedder asks for a checkpoint
  first if it wants one, so the last checkpoint of a dirty tree is two calls
  (`Checkpoint` stays, as an operation the embedder asks for, never one the engine
  decides). An operation after `Close` is refused with one code,
  `conflict.workspace_closed`, which an embedder maps to its own closed reply.
- **The typed policy is a plain value**: it is stored as JSON and handed back unchanged,
  and its strict validation is a function that needs no engine, so that an embedder
  refuses an open before anything is placed. `Judge(command, patterns)` stays pure.
  Arbor judges an agent's command where the agent's turn runs, which may be a node that
  holds no engine for the workspace, and reads the patterns from its own row; nothing
  is asked of the engine for that.
- Nothing of the engine names an app, a session or a partition: the commit's author is
  handed in whole; the scope for secret references is the resolver's own; the texts
  that say `ws_read path="artifact:<ref>"`, which is Arbor's tool and Arbor's form of
  reference, say the state's reference and leave the wording of the next step to the
  tool layer (defect D12).
- Gone: `Store` and its two stores and `storetest`; `Workspace` as a row; `Open`,
  `OpenWithPolicy`, `Ready`, `ReadyActor`, `Materialize`, `Prune`, `End`,
  `DeleteSession`; the live map; `Deps.Node`, `Home`, `Roots`, `PruneEvery` and
  `Blobs`.
- `engine.PeekRunning(stateDir)` says whether a state directory records a running
  process. It takes no lock and reads a directory another process may hold: each
  record is whole or absent by the durability rule, so what it reads is true of some
  moment. For a directory from a newer version, or one it cannot read, it answers that
  it cannot say, with the reason, and the embedder constructs the engine to find out.
  After a node's start Arbor constructs engines only for workspaces with a held wait,
  which it knows from its own table, or a running process, which this says.
- The engine's tests move onto the new face with their assertions kept, on a fixture in
  `enginetest` that places a repository (step 2) and constructs an engine over it.

**As built** (2026-11-12; `engine/engine.go`, `engine/workspace.go`), where it differs
from the list above or adds to it:

- `engine.New(ctx, Config)`: `ctx` bounds the construction only. `Config.State` is a
  `state.State` the embedder opened (`state/files` in its directory), and `Close` closes
  it. `Config.Runtime` is a short directory of the workspace's own, required, for its
  sockets and its commands' temporary files; `Config.Hidden` the directories no command
  reads. `Config.Branch` is the branch `push` pushes, and with none `push` is refused;
  `Config.Local` says the tree works beside a person's clone.
- The engine asks git where the tree's repository is (`gitws.CommonDir`) and lets a
  command reach it, so the embedder names no mirror (§4's rule, taken now).
- The wake for the processes `New` found lost is owed, and made at the first `Watch`:
  the embedder does not yet hold the engine while it is being constructed.
- `Close(ctx, reason)` also ends the commands running in the foreground, and nothing
  starts once it has begun.
- The state directory is the embedder's to place and to remove. `state/files.Open`
  makes a directory that is not there. Once `Close` has returned, nothing of the engine
  uses the directory and it is safe to delete at once; the kept outputs go with it, so an
  embedder that wants them for as long as the tree removes the two together.
- `Limiter` is a concrete type (`engine.NewLimiter(max)`), handed to each engine: the
  machine's count of running background processes. The workspace's own bounds (8
  background processes, 4 commands at once) stay inside each engine.
- `Policy` lost what the engine never read: the repository's URL and ref (the placing
  functions take them), `keep`, `checkpoint` and `browser`. What is left of the
  repository's rules are `push` and `auth`. `ParsePolicy` reads it strictly, and
  `Policy.Validate` needs no engine.
- `Standing(ctx)` answers the branch, the head, whether the tree is dirty and the
  sandbox, typed; it replaces `Opened`, whose reply and fact carried the row's fields
  and are now the embedder's to compose. `Checkpoint(ctx, reason)` stays. `CloseMethod`,
  `CloseArgs`, `ClosedReply`, `NeverOpenedReply`, `BranchOf`, `ShortID`, `IdentityOf`
  and `Home` are gone: each was Arbor's naming or Arbor's reply.
- A process's whole output is the state's (`processes/<id>/output`), written once at
  its end with references' values replaced; `output_ref` is gone from a process's view,
  and `wait` says `output_bytes`. A foreground command's whole output and a long diff
  are kept by digest and read back with `read`'s `artifact:<ref>`, as before. The texts
  no longer name `ws_read`.
- No text of the engine names a tool of Arbor's: where a text points at the next step
  it names the engine's own operation and action, and a layer in front says it in its
  own tools' names.
- The process carries the id of the call that made it (`Process.Call`). Honouring it
  for a repeat comes with the tool layer.
- `enginetest.Fixture` places a repository and constructs an engine over it;
  `enginetest.Blobs` is gone with the blob store.
- Tests that went with what they tested: the open's row, the prune on a timer, the
  fork's row made real, the final checkpoint at close. Their assertions about placing
  are `gitws`'s (`place_test.go`); those about rows and keeping are Arbor's at the bump.

**Step 4. What Arbor does at the bump** (Arbor's to correct and build): its own table of
workspaces with everything the row held; `Place`, `PlaceAt` and `Remove` called by its
module at open, fork and prune; a map of live engines, one constructed for each
workspace on demand and, at a node's start, for each whose state records a running
process (`PeekRunning`); the node's limiter handed to each; its Postgres store of the
engine's `Store` deleted, since there is none; state directories under the node's
coding home.

**Order and size.** Steps 1 and 2 are each one pull request and change nothing for a
caller. Step 3 is the large one and is one pull request, because a half-changed face
does not build.

**The tag and the bump land the same day** (the coordinator). When step 3 has merged, Arbor's
pull request is written against that commit's pseudo-version, or a pre-release tag, and
is green before `v0.3.0` is tagged. Then the tag is pushed, the CI maintainer told first, and
Arbor's pull request is pointed at it and merged. Arbor is never pinned to a version it
cannot follow.

**Open, and the maintainer's** (the Arbor side is asking the coordinator): Arbor's local provider of its HTTP
protocol and its reference server are a second embedder in Arbor, and would need a
table of workspaces of their own at this bump. Whether they are carried across
`v0.3.0` or retired with it follows from the decision that `workspace/1` over MCP
replaces the HTTP protocol. It does not change these steps; it changes how large
Arbor's side of the tag day is.

## 9. Questions

For the Arbor side:

1. Is §1's sorting right? Is there a fact in the three tables, or in the engine's memory,
   that both sides need and that this would split badly?
2. Engines made on demand (§5): what does Arbor's watcher do today that this loses, beside
   finding lost processes at start?
3. The mirror as an option of the git source (§4): does anything but opening and forking
   use the mirror?
4. Is `v0.2.0` a sensible first step for Arbor to follow, or would you rather take the
   narrowing and the per-workspace engine in one bump?

For the coordinator:

5. Files in place of SQLite for the engine's state (§3). **Answered: yes, on the four
   conditions now in §3.**
6. The state directory outside the workspace's root, under a path confinement always
   covers; for a Workspace daemon, beside the daemon's own data. **Answered: yes**, with
   what happens when the root and the state are not from the same moment, now in §3.

**Answered by the Arbor side (2026-11-12)**, from the code on Arbor's main, to a summary of this
document and before reading it as written: 1, the sorting is right, with the three
things §1 now names; 2, what the watcher does is now in §2 and §5; 3, the mirror is
also needed by the sandbox on every command, now in §4; 4, the releases are cut as §6
now has them. the Arbor side reads the document itself after its step 0.
