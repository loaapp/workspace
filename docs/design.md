# Loa Workspace: the design

Written 2026-11-12 with the maintainer, and approved by them the same day. Not built. This is the
design of the workspace engine as a project of its own: what it is, how an agent reaches
it, how files change in it, and how credentials reach the work. It was first written in
Arbor's repository, whose coding module held the engine until it moved here;
this copy is now the one that is kept. Each section says how
far its content was decided with the maintainer. §11 lists what is decided and what is open.

A hosted sandbox service designs its product around this engine, in its own design. Where this document describes
hosted sandbox, it records what was agreed about the seam; the product's design is the edge's.
What an embedder needs from the engine is summarised in `docs/embedders.md`.

## 1. What it is

Decided (the maintainer approved this wording).

**Loa Workspace is a place for an agent to work on code without living there.** The agent
stays wherever it runs. It reaches the workspace through a fixed set of tools over MCP:
read, edit, search, run, commit. A daemon in the workspace does the work, keeps the
secrets, and records what happened. The same engine runs inside Arbor, on a machine a
person owns, and in a hosted sandbox, so an agent that works with one works with all three.

It holds no agent, no model and no orchestration. It is the place, not the worker.

The fact the rest of the design leans on: **the agent does not live in the workspace.**
Most coding agents run inside the machine they change, so whatever the machine holds, the
agent holds. Here the agent is a caller, and the daemon stands between it and the machine.
That is what lets the daemon keep a secret the agent never reads (§6) and say what a call
did without the agent having to look (§4).

## 2. Three ways to run it

Decided.

| | What it is | Who runs it |
|---|---|---|
| **Inside Arbor** | the engine as a Go library in the node; the agent's `ws_` tools are calls to it | an Arbor operator |
| **Workspace** | a daemon on a machine a person owns: the engine, its MCP server, and an Uplink client; reached directly or through the Uplink | the machine's owner |
| **hosted sandbox** | a hosted sandbox service: a hosted machine whose daemon imports the engine and adds its own tools beside it, with a platform around it | a hosted sandbox service |

Workspace is the baseline and no more. hosted sandbox adds what a hosted machine needs: sleep and
wake, checkpoints, templates, test and build results, language servers, a browser, sign-in,
metering, and credentials attached at the edge. Those extensions stay with the hosted service;
the hosted sandbox service's daemon extends the engine through a seam (a library with no life of its own,
tools added beside the baseline's, a wrap around a baseline tool, events handed to the
embedder), which the edge's document states line by line.

The engine does not need Arbor. Arbor is one user of it. The rule for Loa products: each
works alone, and fits the others when they are combined.

## 3. The contract

Decided.

- The contract is `workspace/1`: a named suite of tools over MCP, with a conformance
  checker any implementation can be run against. The HTTP protocol Arbor has today
  (`workspace-protocol/1`, `docs/workspace-protocol.md`) is retired when the MCP binding
  replaces it.
- Bytes travel by link, never inside a tool call. A large file is uploaded or downloaded
  as a stream under the engine's path rules.
- Every tool declares the shape of its result, so a client can hold it to the contract and
  a person's interface can render it.
- A workspace need not be a repository. It may hold none, or several. Git is something a
  workspace can have, not what it is.

## 4. Tools written for a model

Decided, and a rule for every Loa MCP server, not only this one. The owner's name for it is
**model sympathetic**, as in mechanical sympathy: the caller is a language model, and the
server is built for one. A model that has to investigate how the system behaves spends
tokens on what the system could have said plainly.

**Say what is possible here.**

- A tool's description states what is true in this workspace, computed from its
  configuration when the tools are listed. The shell tool on a repository says a snapshot
  is taken before each command and `restore_files` puts the tree back; where there is no
  snapshot, it says a command's file changes cannot be restored here.
- A tool that cannot work here is not listed: no `restore_files` without snapshots, no `push`
  without a remote or a way to get a credential. A tool whose precondition can come true
  while the engine lives is listed, and refuses with the next step until it does: the
  git tools where there is no repository yet, since a command may make one.
- The list and the descriptions are fixed for the engine's life: computed when it is
  constructed, the same for every caller. A change of configuration is a new engine. A
  list that changes invalidates a model's cached prefix on every later turn, and a front
  door that pinned the list sees a different server. What is known at the start goes in
  descriptions; what changes later goes in results.
- Three things may change under a living engine, because a workspace that runs for days
  cannot restart for them: the hosts a command may reach, the grants, and which secrets
  are exposed. A description states them as at construction and says that the
  `workspace` tool gives them as they are now; that tool and every refusal tell the
  current truth, and a refusal caused by such a change says so.

**A refusal is an answer.** It carries a code, the plain reason, what is true now, and the
call that would work next:

```
code:   conflict.version
reason: src/app.go changed since you read it
now:    version 9f2c…, changed by shell command 14
next:   read src/app.go, then edit with that version
```

**A result steers too.** After a shell command the result names the snapshot taken and the
files the command changed, so the agent reads again only those and never meets the version
check blind.

**Never flood the caller.**

- No tool returns a massive file or dataset. Output is bounded, and a result that was cut
  says so and says how to get the rest.
- Lists page. Where the thing behind the tool cannot page, the server does it.
- A result shows a default set of fields that make sense. The caller may ask for more, and
  the result says explicitly that fields were left out.
- Output schemas are declared, so the model knows the shape to expect and can treat the
  result as JSON. Four tools whose result is long text (`read`, `shell`, the diff, and
  the search in its content mode) are declared the same way and sent over MCP as text
  only: a header of the declared facts, then the text as it is. A client that prefers a
  structured part hides text sent beside it, and raw text costs a model less on every
  later turn (`docs/decisions/mcp-library.md`). The list of such tools is closed.

**The checker enforces what it can.** A refusal without a code and a next step fails
conformance, as does a result that does not fit its declared schema.

## 5. Files and changes

Decided, except where marked.

Three layers protect the tree, from the smallest to the largest:

| Layer | Covers | Survives a shell command? |
|---|---|---|
| The version check | a change landing on a file that changed underneath it | prevents the damage |
| A change set's receipt | one change, exact files, moments old | no |
| A snapshot of files, put back by `restore_files` | the working tree of each repository in the workspace: tracked and untracked files, not what git ignores | yes |

That is the whole of a model's undo, and its last layer is named for what it covers:
`restore_files` puts back the files of the workspace's repositories, and not an ignored
directory, an installed package or anything outside a repository. A hosted sandbox's
checkpoint of the whole disk is not a layer of it. It is the platform's, to keep an
idle sandbox, and a person's, from the interface or the command line: the edge measured
it at close to a minute for a large tree, which cannot be paid before a command. If it
is ever offered to an agent it is an opt-in for that sandbox and an extension of the
edge's, named and described as a checkpoint of the entire sandbox. There is never one
ambiguous restore. The seam by which an embedder may supply a snapshot's taker and
restorer stays, and nothing uses it.

**The version check.** A file's version is a short token, the first 12 characters of a
hash of its content. MCP has no session, so the version is said in the call, and every
result that reads or changes a file returns the version it is at now. A version is
required where nothing else shows the caller knows what is there: to write over an
existing file, to delete one, to move one. It is not required on `edit` and `patch`,
where the old string that occurs exactly once, or the patch's context lines, is the
evidence; an edit that went through on a file that had drifted says so. A patch's delete
and move are the one exception to the rule for deletes and moves: they name no version,
because the patch's grammar has no place for one and is taken as the models trained on
it write it, and the receipt keeps what was there. A caller that names a version is held
to it, and refused if the file is at another. A model that calls a workspace directly
carries the token itself, which is why it is short; a client may instead remember the
last version it was shown and fill it in, as Arbor's `ws_` tools will. The engine keeps
nothing about a caller.

**The change set.** One primitive in the engine: apply a set of writes, deletes and moves
as one, each naming the version it expects, and return a receipt (the paths and their
versions before and after). The engine keeps what was there before; no tool of the
baseline reads it or reverts a receipt, and an embedder's extension may do either. A
receipt can be reverted only where every file is still at the version the receipt left. The baseline's `edit` and
`patch` go through it. Three behaviours are built on it:

- **A change across several files lands whole or not at all**: whole against other writers
  through a lock, and against a crash through a journal recovered at start. A filesystem
  gives no more than that.

  The journal has a price, measured on 2026-11-13 before a second sync of each directory
  was removed: a change that keeps a receipt cost about 41 to 45 ms on macOS (APFS, with a
  full fsync) against 12 to 14 ms for a bare atomic write, and about 16 to 18 ms against
  3.5 to 4 ms on Linux (btrfs on a virtual disk, an indication only). With each directory
  synced once, after the last entry the change adds to it or removes from it, the same
  change cost about 28 ms on macOS against 8 ms for the bare write. On Linux, counted
  with strace on 2026-11-13 on the continuous integration runner (btrfs on an OrbStack
  virtual disk on the Mac, so the times are an indication and the count is not), a change
  made 9.06 fsyncs and no fdatasync. It took 4.3 to 19.8 ms over three runs of 300 changes
  (the first cold), against 0.92 to 0.98 ms for a bare atomic write. The fraction is the
  pruning of receipts once a hundred are kept, shown on macOS the same day by counting
  full syncs between runs of 100 and 200 changes: 9.06 a change where each change removes
  the oldest receipt, and 8.00 where nothing is pruned. That is the price of a change
  being kept whole or not at all; if editing is ever dominated by it, the lever is the
  daemon's configuration of durability, not dropping the journal.
- **A check before a change is kept**: apply the change, run a command against the real
  tree, and revert if it fails, in one call. The lock is held while the check runs, so the
  check has a deadline. Only the change set's files are reverted, not what the check itself
  wrote.
- **`undo` of one change** is not a baseline tool. It is the weakest of the three for an
  agent, which knows what it changed and can edit again. hosted sandbox may offer it as an
  extension over the same primitive. It refuses whole if any file of the change has moved,
  naming the files.

**Shell commands are outside change sets.** A command that rewrites files produces no
receipt. If it changes a file an earlier edit wrote, that edit can no longer be reverted:
the hashes differ, and the revert is refused with the reason.

**Git covers the command.** Where a workspace is a repository, the engine takes a snapshot
of the working tree onto a hidden ref before a shell command runs. It includes untracked
files, touches no branch and adds nothing to history. `restore_files` puts the tree back to a
named snapshot, most often the latest; everything after that point is undone together. This
gives a Workspace on a person's own machine the wide undo that hosted sandbox gets from disk
checkpoints. A very large repository needs a guard (a size or a time past which no
snapshot is taken); where the guard applies, the shell tool's description says so (§4).
The cost was measured on 2026-11-12 (`docs/decisions/snapshots.md`): about what
`git status` costs.

**What the owner hides is never committed or pushed.** A path that `deny_read` hides from
reading (the default patterns `.env*`, `*.pem`, `*.key`, `id_*` and the owner's own) is kept
from the model by every tool and every listing; it must not leave by git either. No commit the
engine makes carries one (a checkpoint leaves it out and names it, `git_commit` is refused for
it, as for a protected path), and no push sends a commit that adds, changes or deletes one
(`docs/decisions/2026-12-15-decision-deny-read-git.md`).

Receipts exist beside git for two reasons: a workspace may not be a repository, and a
receipt's revert is exact and immediate for the check before a change is kept.

**Snapshots stay on the machine.** A save (`docs/decisions/2026-12-15-decision-save.md`: a
checkpoint, then a push of the workspace's branch, asked for by the embedder) sends the
branch and never `refs/workspace/*`. A snapshot holds the whole tree, untracked files
included, so it does not belong on a shared remote; a new host built from the branch has no
snapshots, which is said in the save's answer.

## 6. Credentials

Decided.

**The agent does not hold a secret; the daemon uses it on the agent's behalf.** There are
four ways a credential reaches the work, and the contract names the last three as
`workspace` reports them: `exposed`, `git` and `gated` (`docs/workspace-1.md` §6.1). The
engine has the first three today. A gated request is the edge's to make for a hosted sandbox
(designed there, not built), and the engine makes none until its own attach is built
(below). The workspace's owner picks per secret: the host's configuration on a
Workspace, the environment's settings when Arbor runs the engine in process, the template
a hosted sandbox is made from (§8).

| Way | Who can read the secret | Suits |
|---|---|---|
| The machine's own setup | whatever its owner installed there | a Workspace its owner configured |
| An environment variable in the shell (`exposed`) | the agent | a low-value or narrowed credential; a tool that reads only its environment |
| Git's own requests, through a gated operation (`git`) | the daemon only | git clone, fetch and push |
| A gated request (`gated`) | the party that attaches it, the daemon or the edge; the agent can use it, never read it | an API whose token cannot be narrowed |

A gated request bounds where a credential goes, not what is done with it: a script may
make any request that host accepts. (This page called it a proxied call, and the
contract `proxied`, until 2026-11-14; both now take the edge's word, `gated`. A git
operation's token, minted for it, is attached by the edge too, as a `git` secret matched
by the edge's own rule.)

**Where a secret comes from, and how it is used.** The owner's framing of 2026-11-14,
point 12 of the maintainer's answers on a hosted sandbox's secrets (the service's own design of its secrets), ruled for this repository the same day. The engine owns how a secret is used: how it is put
in a command's environment, how a credential reaches git for a fetch or a push, and how
one is attached to an outbound request. Where a secret comes from is one small Go
interface an embedder fills: a hosted sandbox's is fed from the edge's release service, a
Workspace daemon's from a keychain or a file on its own machine.

- **What exists today is two function seams**, each asked at the moment of use, neither
  handed a map and neither able to list secrets. `Config.Secrets` resolves a reference:
  a variable of the policy's environment, at every command's start, and the push
  credential (`Policy.Auth`) of a placed workspace's push. `Remote.Credential` answers a
  gated fetch or push, at most once an operation and only when git's helper asks. Arbor
  fills the first. The Workspace daemon fills only the second, from a file whose owner
  and mode it checks (`docs/decisions/git-credential.md`), so a Workspace daemon has no
  exposed secret today.
- **Decided as the direction, and not built: one interface**, `Source.Secret(ctx, Need)
  (Value, error)`, which the two seams become adapters over. A `Need` is a name, a use
  (a command's environment, `git_fetch`, `git_push`, a request) and a destination. A
  `Value` is the text and when it expires. The engine tells two errors apart: the secret
  is not there (the owner must act; no retry) and it cannot be reached now (a retry may
  help). No method lists secrets. An embedder promises never to log or keep a value,
  never to put it in an error, and to answer within the call's deadline. The engine
  keeps the value's life (a process's for an exposed secret, one operation's for a git
  one, one request's for a gated one; never on disk, never in the state), the redaction,
  the scoped git helper and the record, and asks again at each use. For an exposed secret
  the life is already so: the engine holds the value only to redact the command's output
  as it is taken in, and lets go of it once that output has ended. It is designed in
  `docs/decisions/secrets.md` §3, which the edge and the coordinator answered on 2026-11-14;
  nothing of the interface is built yet.
- **One format for a secrets policy, the contract's**: each secret's name, its way and
  its destinations. A hosted sandbox's template carries it, and a Workspace daemon's
  configuration carries the same (§8). Its form is the contract's
  (`docs/workspace-1.md` §8.1), written from that note, with the rules below.
- **A value is set from a command line that reads it from a file**, never through an
  MCP method (`docs/workspace-1.md` §1; the maintainer's point 9). For a Workspace daemon that
  is to be `workspace secret set <name> --from-file`, which is not built.

**A stored secret does not cross from a caller.** A caller names what it needs and the host
resolves it from its own store, or refuses plainly. A node's secrets are never sent to a
workspace host. One exception, the owner's (2026-12-15): a stored secret is still never
sent, but a token minted for one workspace's repositories, of about an hour's life, may
be supplied with the call that needs it, in the call's `_meta` (`docs/workspace-1.md`
§3.7), for that call alone; nothing longer-lived is sent, and the daemon never calls out
to fetch one (`docs/decisions/2026-12-15-decision-caller-credential.md`).

**Nothing is primed up front.** An operation that needs a credential the daemon lacks is
refused with what it needs (for a repository: which one, to do what), and the caller
supplies it then. A workspace that never pushes never asks.

**Narrow first.** Where a provider can mint a scoped, short-lived credential, one is
minted for the workspace. For GitHub that is a GitHub App's installation token, limited to
named repositories and a subset of permissions, expiring in an hour. A narrowed credential
may be exposed to the shell, which lets `git`, `gh` and a plain HTTP client work with no
further machinery. Narrowing is provider by provider; many have none, and for those the
credential stays behind the daemon or the proxy.

**A caller may hand the daemon a short-lived access token**, on demand, when the holder's
authorization lives with the caller (a participant who authorized GitHub once at an Arbor
node). Never a refresh token; held in memory; never written down. This was written
before the maintainer's answers of 2026-11-14 and is not built: under them a Workspace
daemon's secrets come from its own machine, and no caller hands it one today. A token
handed by a caller would be a value sent from elsewhere; nothing hands one, and no
sealing is built to carry it.

**Release by sealing: withdrawn, 2026-11-14.** It was decided on 2026-11-12, for a value
sent by someone else to a daemon on a machine the sender does not run: the daemon would
make a key pair in memory at each start and a sender would encrypt a credential to it.
The owner withdrew it: sealed release only served a remote secret source behind an
Uplink, and there is none. The decision and its reasons are kept in
`docs/decisions/sealing.md`. It is not part of the design and not built. If a remote
source ever appears, sealing returns with it.

Where commands share the daemon's network namespace, as they do in a hosted sandbox container
(below), a command can reach anything the daemon listens on at loopback or on an abstract
socket. The daemon's control surface is then a socket file in a directory that confinement
covers, or it requires a credential a command cannot have. It is never an open loopback
port or an abstract socket.

**The workspace reports what the agent can reach**: which secrets are exposed, which git
uses, and to which hosts a secret is gated. An owner who chooses a level of comfort has
to be able to see what was chosen. Today the engine's `workspace` reports the exposed
secrets and the remote's credential, as a `git` secret, for the git tools that use it; no
server of this repository reports a gated secret (`docs/workspace-1.md` §6.1).

**The rules for attaching a secret to a request are the contract's**, decided on
2026-11-14 and written before either side builds to them: the policy's format for a
secret (its name, its way, its destinations), how a destination is matched, what is
refused and how it is said, and the record's line (`docs/workspace-1.md` §8), with the
cases that hold a party to them (§11 there). A secret
is attached over HTTPS only, with no exception. It is matched on where the request is
actually sent, not on what a command asked for, and it is not carried across a
redirect. Every attach is recorded with the secret's name and the destination, never the
value, and the value is never in a result, a refusal, an output or a log. In a hosted sandbox
the edge attaches it (below) by these rules, and one shared set of cases holds the edge
and the engine alike.

**The engine attaches nothing to a request today.** Its proxy allows and refuses by host
and records the hosts it refused; HTTPS passes it as a tunnel it does not open. The edge
implements the rules first, for a hosted sandbox's gated secret. The engine's own attach needs
the proxy to end TLS: an authority per workspace, held in memory, trusted inside the
sandbox, used only for hosts with a declared secret. Tools that pin their own
certificates will refuse it and need another way. That is designed and not built, and it
is built only when a Workspace daemon needs a gated request. Narrowed credentials come
first. (The engine's proxy had an older mechanism that added a holder's bearer to a
plain-HTTP request to a named host, `Policy.Connections`. Its removal was ruled on
2026-11-14 and lands in the engine's next minor version: it sent the bearer in the
clear, contradicted the rule that a secret is attached over HTTPS only, and nothing real
used it.)

**A save is the embedder's, with the embedder's credential.** An automatic save of a
workspace pushes with a credential the embedder supplies in the request that asks for it,
as a caller's credential rides with a tool call (§3.7 of the contract), and by a route, not
a tool: a model never sees it. It needs no leave to push, since that leave is the
model's. What the owner hides from reading and what is protected are left out of its commit
and named (`docs/decisions/2026-12-15-decision-save.md`).

**In a container the daemon must be kept apart from the shell**, or "in the daemon's
memory" protects nothing. The service measured that it can be
(2026-11-12): by a nested sandbox, a
command run under bubblewrap as real root with a private process namespace and the
daemon's directories covered. Another user alone is not enough, because a command that
installs system packages must be root. Everything of the daemon's on disk (its state, its
boot token, its configuration) lives under the covered paths. In a hosted sandbox a secret
attached to a request is attached at the edge, outside the machine: the one exception to
the engine's owning how a secret is used, accepted by the maintainer on 2026-11-14, because
inside the machine a tenant's code could reach it. An exposed secret
is given to the daemon by the edge when the machine starts and at each wake.

## 7. Secrets in the hosted sandbox service product

Agreed in direction with the maintainer on 2026-11-12, and decided by them on 2026-11-14 by their
answers to fourteen questions of the service's (which are the authority for a hosted sandbox,
and the design that follows from them is the service's). The design is the service's.
What follows is what of it this repository relies on, shortly.

- **The honest claim** is the edge's: a stored secret is encrypted at rest, used only by
  a sandbox whose template names it, and every use is on a log the tenant reads. Not "we
  never see them": a value is in the clear where it is released, and where it is used.
- **Written once, never shown**: a value is set from the edge's command line, which reads
  it from a file, and later from a screen; never through an MCP method. The interface
  shows names and facts about a secret, never its value.
- **The keys, and where they are held**, are the edge's (its page, points 1 and 6).
- **Release is by the edge, with no sealing.** The edge's hosted sandboxes Worker is trusted. The edge's
  release service gives a secret to the edge, which attaches a gated one to a request
  outside the machine and gives an exposed one to the daemon when the machine starts
  and at each wake (points 4 and 12).
- **A vault the owner keeps** on their own machine, reached through the Uplink, is the
  one named candidate for a remote source of a Workspace daemon's secrets (§6): a
  possibility, not a plan. It would be one more source of "this workspace needs X";
  when it is offline the call is refused with the reason, and a retry may help.
- **The best case stores nothing**: with a GitHub App owned by Loa, a tenant installs it on
  repositories, and a token is minted for a git operation, lasting an hour at most, only
  for a sandbox whose template names the repositories.
- **The interface** has three views: providers (GitHub installed on which repositories,
  with which permissions), secrets (the name, how it reaches the sandbox, the hosts
  allowed, when last used), and the access log (every use of a secret and every token
  minted, by sandbox).

## 8. Starting with what the work needs

Decided with the maintainer (2026-11-12): the idea is theirs, and they agreed the manifest and its details.

A sandbox should begin with what the agent needs already in place, with no commands run to
set it up:

- one or more GitHub repositories, each at a named branch or commit;
- files from the Loa blob store, placed at a path, when the task may read them;
- or narrow access to the blob store for the agent at run time, when placing files ahead
  is not right.

**One manifest at creation.** Creating a sandbox is forming its parts: what it starts
with, what it may reach, and what comes back. The manifest names the sources to put in place (a repository
at a ref and a path, a blob at a path), the access each is given (read, or write), and the
outputs to collect to the blob store when the work ends. The same manifest then serves
three purposes:

- It is the scope of every narrowed credential. A repository listed for writing is the
  one repository the minted token can push to; a blob listed is the one the token can
  read.
- It is what the interface shows the owner (§6: see what was chosen).
- It is what the tools' descriptions tell the agent (§4): which repository is where, at
  which commit, which files are present and whether they may be changed. The agent does
  not have to look around.

**The manifest and the template.** A hosted sandbox is created from one manifest, as above. The
policy for its secrets is not in the manifest but in the template the manifest starts
from: the maintainer decided on 2026-11-14 that a hosted sandbox's secrets policy lives in a
template, and a sandbox made without one has no credentials of any kind
(the service's own design, point 4 of its answers). A template is a named definition a hosted sandbox is made from, with a
checkpoint if its maker took one; it carries the policy: names and uses, never a value.
The manifest keeps its meaning here: what a sandbox starts with, what it may reach and
what comes back. The secrets policy has one format, the contract's, carried by a
hosted sandbox's template and by a Workspace daemon's configuration alike (§6).

**Access is granted ahead, by pattern** (decided with the owner). Sitting to approve what a
model does, one call at a time, is the thing to design away. Blob names follow the usual
key pattern, so the manifest grants an operation (read, write, and whatever else the store
supports) on a prefix, not only on one name: the agent may write anything under
`jobs/1234/out/` without a question. The same form serves the other things a workspace
reaches: repositories, and hosts on the network.

What falls outside every grant is the exception, and the manifest says what happens to it:
it is refused, which is right for work nobody is watching, or it is held for a person's
approval. An approval may be given for a prefix and for the rest of the job, so one answer
covers the pattern and not only the one call. The tools' descriptions name the granted
prefixes (§4), so the agent writes where it may and rarely meets the exception at all.

A source that cannot be put in place fails the creation, naming the source and the reason.
Blob access at run time is a gated operation (a tool that fetches a blob to a path, or
puts a file to the store) in preference to a credential in the shell. In the engine, a
source kind is part of the seam: git is the baseline's, a blob is the hosted sandbox service's.

**The manifest, realised for a Workspace daemon (2026-12-15).** A daemon that is built before
anyone needs it has no repository to start from, and the embedder's first call is its manifest:
`PUT /control/setup` takes the remote at a ref and a branch of its own, the author, the hosts a
command may reach, the limits and a credential minted for that repository
(`docs/serve.md`, "Setup at first use"). What it may not say is the confinement, which the
daemon proves and the image's owner decides. A source that cannot be put in place fails the
placement, and the status says why. The blob sources and the grants of this section are not
part of it: this daemon places one repository.

## 9. Questions and answers

**Who is it for?** Anyone running a coding agent who wants the agent's reach to be
explicit. First, the maintainer: Arbor's agents, and their own machines.

**Why MCP?** It is the protocol agents already speak. The contract is a named tool suite
with a checker.

**How does the agent get credentials?** It mostly does not (§6).

**Can Loa read my secrets?** In a hosted sandbox, not at rest; a value is in the clear where it
is released and where it is used (§7). A Workspace daemon's secrets stay on the machine
its owner runs (§6).

**What stops an agent wrecking the tree?** Every edit names the version it read, a change
across files lands whole, a check can gate a change, a shell command is preceded by a
snapshot, and commands run confined under a policy the owner sets (§5).

**Does it need Arbor?** No.

**What is not in it?** An agent, a model, orchestration.

**What is built?** The engine exists inside Arbor. Everything in this document beyond it
is work: the carve-out, the MCP contract, the change set, snapshots, narrowed credentials,
one source of secrets, the proxy's own attach over HTTPS. Sealed release is withdrawn
until there is a remote source (§6).

## 10. Order of work

The order of the work followed the dependencies between the sections: the engine's
move, the contract, the tool layer, then the daemon.

## 11. Decided and open

**Decided with the maintainer (2026-11-12):** §1 to §6 as marked; the direction of §7; the
manifest of §8 and its grants. Also:

- An Arbor fleet may serve one app through the Uplink: possible, not planned.
- The rules of §4 are a Loa standard: the MCP standard, with a checker to come.
- The engine is split from Arbor's module inside Arbor, by the session that owns that code
  there, and moves here when it no longer imports anything of Arbor's. This repository's
  session owns the contract and the engine from the move on.

**Decided by the maintainer later the same day**, from what the first reading of this document
and the contract's draft turned up (`docs/workspace-1.md`):
the version rule of §5 as it now stands; the list fixed for the engine's life, and the
three things that may change under it (§4); the text form for four tools (§4, and rule
5.1a of the MCP standard); the model's undo of files named `restore_files`, with a
whole-machine checkpoint not a model's tool (§5; this replaced, the same day, one
`restore` with a supplied provider, after the edge measured its checkpoints); and `git_fetch` as a gated operation beside push (§6's table: "git clone,
fetch and push").

**Withdrawn on 2026-11-14:** what the maintainer decided on 2026-11-12 about sealing (a
sender pinning the fingerprint of a daemon's identity key, HPKE from Go's standard
library) is withdrawn with it (`docs/decisions/sealing.md`).

**Decided by the maintainer on 2026-11-14**, by their answers on a hosted sandbox's secrets
(the service's own design), and ruled for this
repository the same day: the engine owns how
a secret is used, and an embedder's source says where it comes from (§6); in a hosted sandbox a
gated secret is attached at the edge, by the contract's rules, HTTPS only (§6); sealing
is withdrawn (§6, §7); a secrets policy has one format, the contract's, and a hosted sandbox's lives in
its template (§8); a value is set from a command line that reads a file (§6, §7). The
engine's plain-HTTP attach is removed (§6).

**Answered by measurement (2026-11-12):** a hosted sandbox container can keep the daemon apart
from the shell, by a nested sandbox; another user alone is not enough (§6; the service's own measurement). This was the service's to answer.

**Open:** nothing of the maintainer's. What waits on a measurement: a snapshot's cost on a
spinning or network disk, with large binaries, and with submodules
(`docs/decisions/snapshots.md` §2). A hosted sandbox container was measured by the edge.
