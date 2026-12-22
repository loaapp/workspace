# The contract, `workspace/1`

**Written 2026-11-12 (W3), and read and approved by the maintainer the same day as it
stands.** It was read before the maintainer by the Arbor side (does it match what the engine does?), by
the edge's session (does it serve the hosted sandbox service?) and by the coordinator. It is not built, and
not yet a version that has shipped: until the first release it is edited in place, as the
build and the open measurements require; after it, it changes only by a new version. A
change to what a caller sees goes back to the maintainer.

It follows `docs/design.md` §3 to §8 and the MCP standard, whose rules are cited
as "rule n.n" (that standard is a Loa document that is not yet published). Where this document and the design disagree, the design wins and this is
fixed. The second revision (2026-11-12) has the maintainer's decisions of that day, relayed by
the coordinator, and the corrections of the Arbor side and of the edge, each of whom read the first; the
third has the coordinator's read of the second. The fourth (2026-11-12) adds §10a, what a server
may leave out and how it says so: decided by the coordinator under what the maintainer had agreed for
the first daemon (a stated subset, built to learn from) and told to the maintainer; it was not part
of what the maintainer read and approved, and is theirs to change. The fifth (2026-11-14) writes in
the design for secrets that the edge and the coordinator decided under the maintainer's answers of that
day (`docs/decisions/secrets.md`): the three ways of §6.1, the codes
`unavailable.credential` and `auth.forbidden.egress` (§4), the format of a secret's entry, the rules of an attach and
the record's line (§8), and the cases of an attach (§11). The sixth (2026-11-14) is
`workspace`'s, for defects by which one command could leave the engine stuck: what a
commit and a snapshot do with what a command leaves in the tree that git cannot add (a
repository made inside it, refused by name at a commit, §6.5; a file git cannot read and
a lock on the index, said as `conflict.git` with the way on, §4 and §6.5; a snapshot that
leaves out what git cannot add, or that git fails at, which no longer stops a command,
§6.6), `retry: yes` for a file that vanished as git read it (§4), the form that works in
the refusal of a clone into `$TMPDIR` by its variable (§7), what a command can do to a
protected path that was not there (§3.2), and that a push judges the tree at the
branch's head, not each commit (§6.5). It was not part of what the maintainer read and
approved, and is theirs to change. The seventh (2026-12-15) adds a git credential the caller
supplies beside a call, for `git_fetch` and `git_push`: the second reserved `_meta` key
(§3.7) and what refers to it (§1, §2, §4, §6.5, §8, §11). It is the maintainer's ruling, brought
to `workspace` for the build (`docs/decisions/2026-12-15-decision-caller-credential.md`);
it is additive, and is edited in place under the rule at the top of this page, so the
contract keeps its name, `workspace/1`. The eighth (2026-12-15) adds two things, each additive and each
edited in place under the same rule: a server whose workspace is not yet placed lists no tools and
answers its MCP route 503 until it is (§3.1), and `workspace` says `restored` where its tree opened at the
head of a branch of its own name that the remote already had (§6.1, §11). They come with the Workspace daemon's setup at
first use (`docs/serve.md`), which the contract does not cover (§1); a server that is placed when it
starts is as it was. The ninth (2026-12-16) is one rule and the fields that keep it, **and it is not purely additive**; it is edited in
place under the same rule (the project is pre-release and keeps no compatibility, by the maintainer's ruling), and the contract keeps its name, `workspace/1`: **a path the configuration hides from
reading is never named in anything a caller reads**, as a count and never as a name (§3.2). `git_status` and
`git_diff` leave such files out and say how many (`hidden`), what a command changed and what a restore put back
do the same (`changed_hidden`, `hidden`), and a refusal that names its paths names none of them (§6.5).
**What is not additive in it, which a reader of an earlier text must not miss:** (1) `git_status.total` and the
`git_diff` counts (`files`, `insertions`, `deletions`) now leave hidden files out, so they no longer count every
file that differs; (2) the refusal details that named hidden paths are removed (`hidden_path`, and the path in
`hidden_commit`, which now carries a commit alone), and a refusal of a hidden path says only the path the caller
gave; (3) a path that is both hidden and protected (the built-in `.env*` is) is hidden: counted, never named,
and refused by the file tools as hidden; (4) `HiddenPathsAreNotCommitted` also fails a server whose refusal,
`git_status` or `git_diff` names the file, so a server that passed before may fail it. The tenth (2026-12-16) adds a third reserved `_meta` key, additive and
edited in place under the same rule: environment values the caller supplies for one call to `shell`, which the host that
calls resolves on its own side, which the command has, whose output is redacted of them, and which nothing keeps (§3.7, §6.4, §11).
The eleventh (2026-12-17) builds `git_reset`, the tool §6.5 named and left unbuilt, **and it is not purely additive in one
sentence**: it is the engine's `checkout`, so a tree with uncommitted changes is not refused. The work in it is committed first,
as a checkpoint the result names, and kept with the commits the branch moves off, where §6.5 said that the call was refused and
nothing was committed for the caller. It is edited in place under the same rule, and the
maintainer may rule the other way. It adds the check `ResetsMoveTheBranch` (§11).
The twelfth (2026-12-17) adds `git_push_plan` (§6.5), additive: a read-only tool for what a push would send,
listed where `git_push` is, which takes the push's credential (§3.7). It adds the conformance cases for it to the credential checks (§11).
The thirteenth (2026-12-19) widens one word, additive: `restored` (§6.1) may now name, as `from`, the ref a workspace's
saves go to (the setup's `save_branch`, `docs/serve.md`, `docs/decisions/2026-12-19-decision-save-branch.md`) and not only the
branch, since a tree rebuilt from a save began there. A save is not reviewed work: where a save ref is set a save never writes the branch.
The fourteenth (2026-12-19) adds three optional fields to `git_push`'s result (§6.5), additive: `save_branch`, `save_moved` and `save_left_alone`, said where the workspace's owner set a ref for saves, which a successful push also moves to the pushed commit.
What is not settled is listed in §12.

## 1. What the contract covers

**One engine is one workspace is one MCP server.** A workspace is a directory, its root,
and what the engine keeps about it. It may hold no git repository, one, or several.

`workspace/1` is the set of tools that server lists, their inputs, their results, their
refusals and the rules all of them keep. A server that passes the conformance checker
(§11) is a workspace.

Not in the contract, because no tool does them:

- **A workspace's life.** Opening, closing, forking and deleting are the embedder's. The
  Workspace daemon's own are its command line's, and, where it is placed by its embedder's
  first call, a control route's (`docs/serve.md`, "Setup at first use"); the contract sees the
  server only once its workspace is placed (§3.1).
- **Configuration.** The root, the confinement of commands, the commit author, the
  manifest (§9), the grants and the limits are handed to the engine when it is
  constructed. The contract states how they show to the caller, not their form.
- **Handing over a credential.** No tool takes one in its arguments (§8). A caller may
  supply a git credential beside a call to `git_fetch` or `git_push`, in the call's
  `_meta` (§3.7), where the workspace's owner said it takes one.
- **Who may call.** The embedder has decided before a call arrives.
- **Extensions.** An embedder may list tools of its own beside these. They keep the
  rules of §3 to §5; their names may not be one of §6's.

## 2. The protocol underneath

- MCP, served by the official Go SDK (`docs/decisions/mcp-library.md`), over streamable
  HTTP and, where the embedder offers it, stdio.
- The current revision, 2026-07-28, has no session, and the contract relies on none. The
  server also answers the older revisions the SDK speaks. Nothing a caller is told
  depends on an earlier call having been made on the same connection.
- The server sends no request to the client and asks for no input in the middle of a
  call. It never announces a changed tool list, because the list does not change (§3.1).
  A credential a caller supplies comes with the call that needs it (§3.7); the server
  never asks for one, and never calls out to fetch one.

## 3. Rules every tool keeps

### 3.1 The list and the descriptions

The list of tools and every description are computed once, when the engine is
constructed, from its configuration. They are the same for every caller and every call
for that engine's life. A change of configuration is a new engine.

- A tool whose precondition **cannot** come true in that life is not listed: `restore_files`
  where snapshots are off, `git_fetch` where the workspace was given no remote,
  `git_push` where the configuration gives no way to a credential or no leave to push, `upload` and `download` where the embedder supplies no link maker.
- A tool whose precondition **can** come true is listed, and refuses with the next step
  until it does: the git tools in a workspace with no repository yet, since a command
  may make one.
- The list is in a fixed order, by name.
- **A server whose workspace is not yet placed lists no tools; it answers its MCP route 503 until
  it is.** The list is fixed for an engine's life and there is no engine before there is a
  workspace, so a list given earlier would be wrong the moment the workspace was placed, and a
  client would hold it (§2). The answer is JSON in the refusal's form, with `Retry-After`, and says
  the server's state in a field of its own, `state`; `workspace` is not served either. How a server
  is placed is its embedder's and is not in the contract (§1).

Three things an embedder may change while the engine lives, because a workspace that
runs for days cannot be restarted for them: the hosts a command may reach, the grants
(an approval may cover a prefix for the rest of a job), and which secrets are exposed. A
description states them as they were at construction and says that `workspace` gives
them as they are now. `workspace` and every refusal tell the current truth, and a
refusal caused by such a change says so ("this host was removed from the allowed list
since this workspace started"), or a model would trust the description over the
refusal. Nothing else of the configuration changes under a living engine.

A description says what is true in this workspace (rule 1.1) and is written for a reader
that sees nothing else (rule 1.4). §6 says, tool by tool, what each must state. Every
description that mentions a limit states the number.

**A model is shown a tool's description and its arguments, and not its result's
schema** (rule 1.4a). So what a result's field means is said in the description, where
its name does not say it: a meaning that is written only in the result's schema is
written where no model reads it. And an argument that is listed and not offered (§10a)
says so at the front of its own description, since that is the text shown beside it.

**A caller may hold the list for as long as it is connected**, and common clients do:
they fetch it once, keep its descriptions, and check each result against the output
schema they hold. So a server that is restarted with another list, or another version
of this contract, is another server, and its callers start again: an upgrade ends
every caller's session, and the server's owner says so to them
(`docs/install.md` §10a). The transport this contract is served over keeps no session,
so nothing in a call tells a stale caller; how a server announces itself after a
restart is open (`docs/notes/restart-under-a-client.md`). It is also why a shape is
never changed in place once a version has shipped (rule 5.4).

**A result schema is published open and held closed** (rule 5.2a). The schema a server
lists for a result forbids no additional property, at any level: it is this contract's
schema with only that closing removed. A client that holds an older list then takes a
result that gained a field, where under a closed schema it refused the whole result
("must NOT have additional properties") and the model saw an error in place of an
answer. It still refuses a result that lost a required field or changed a field's kind,
which are the changes rule 5.4 forbids. Nothing is loosened in the server: it holds
every result it sends to the closed schema, and so does the checker (§11), so a field
nobody declared is still a failure where it is made. The schema of a tool's arguments
stays closed as published: an argument nobody declared is refused.

### 3.2 Paths

A path is relative to the workspace's root, with `/` between its parts. An absolute path
is accepted when it is inside the root. Every path is resolved under the engine's path
rules (symbolic links followed on the parent and checked, never a string prefix). A path
that leaves the root is refused, `req.invalid.path`, naming the root. A path the
configuration hides from reading is refused, `auth.forbidden.read`, naming the rule; a
path on the protected list is refused for writing, `auth.forbidden.write`. A file with
another hard link that cannot be shown to be inside the root, and a file that changed
between being checked and being opened, are refused as `req.invalid.path`. Anything
under a repository's `.git` is hidden from reading and from every listing.

A protected path that was not there when a command started can be created by it on
Linux under bubblewrap, which closes only what exists, and wherever commands are not
confined; on macOS Seatbelt refuses the write whether or not the path exists. The engine
never commits or pushes such a path, and the refusal says so, naming it (§6.5). Nothing
moves it: it stays in the tree until it is removed. **The same holds for a path the
configuration hides from reading** (`deny_read`, the default patterns included): a path
the owner keeps from the model is never committed and never pushed by the workspace, and a
commit or a push that would carry one is refused as a protected path is, with the reason
saying how many such paths the owner's policy hides, naming none and no pattern, since no
tool shows one (never their content either). **A hidden path's name appears in no result, no
text form, no fact and no refusal a model reads, and a pattern that hides one does not either;
a count does**, so that the model knows something is left out or is in the way, and that a
person has to act: `git_status` and `git_diff` leave a hidden file out of their lists and their
counts and say how many in `hidden` (a diff shows no line of such a file), what a command
changed and what `restore_files` put back count them in `changed` and `total` and say how many
in `changed_hidden` and `hidden`, and a refusal that lists paths lists the protected ones
and counts these in `details.hidden_total`. A protected path that is not hidden keeps its name; a path that is both is hidden. **One rule counts them, on every
surface that counts (status, diff, commit, push, checkpoint, save, what a command changed, a restore): the number of
distinct hidden paths involved.** A rename counts the side or sides that are hidden (hidden to visible is one, hidden
to hidden is two), since the other side is a path the caller may see and the entry that would name it is left out whole;
a hidden directory counts the hidden files in it. **A count never answers a probe:** a `path` of `git_diff` and a
`paths` entry of `git_commit` are literal (no glob, no pathspec magic), and one that the hidden rules hide is refused as
a file tool refuses it, saying only what the caller typed and not whether a file is there; `glob`, `grep`, `list` and
`outline` never see a hidden path and count none, and `stat` and `outline` of a hidden path refuse it the same whether
or not it exists. (A `path` that is a directory above hidden files still counts them: that much is told.) A visible
file's own content is the file's, and stays in a diff: a symlink that is tracked shows its target string, which may be a
hidden name the caller can already read in the link; and a file copied under a visible name is a visible file.
Hidden rules are compared with the volume's case rule (and folded everywhere for what leaves the machine). A push judges every commit it sends for a hidden
path, a commit that added one and a later one that deleted it included, for its blobs are in
what is sent; a protected path is judged by the head against what the remote has. An
embedder's checkpoint leaves it out and counts it (`left_out_hidden`), and names a protected path. The pattern
match folds case and drops trailing dots and spaces, whatever the volume does. Where commands are not confined a
command can remove it; under bubblewrap later commands cannot change it, since it now
exists, and the file tools refuse it, so a person removes it.

The protected list and the default hidden patterns (`.env*`, `*.pem`, `*.key`, `id_*`)
are part of the contract as data, shipped with the engine's definitions; an embedder may
add to them and not take from them. *(The lists come over with the engine at its move.)*

### 3.3 Versions

- A file's **version** is the first 12 hexadecimal characters of the SHA-256 of its
  content. A path that does not exist has the version `absent`.
- Every result that reads or changes a file returns the version it is at now, in the
  field `version`.
- A version is **required** where nothing else shows the caller knows what is there:
  `write` over an existing file, and every delete and move in `change`. To create a file
  the caller names `absent`, or names nothing. A `write` whose content is already the
  file's content succeeds at any version and changes nothing, so a call sent twice is
  not refused the second time.
- A version is **optional** on `edit`, and `patch` takes none. The old string that
  occurs exactly once, or the patch's context lines, is the evidence; a delete or a move
  in a patch goes without one, and the receipt keeps what was there. An edit that went through on a
  file that had changed since the caller last saw it says so in its result (`drifted`).
- A caller that names a version is held to it. A file at another version is refused,
  `conflict.version`, with the version it is at and what changed it when the engine
  knows.
- The engine remembers nothing about what a caller was shown.
- Several callers may work in one workspace at once. "The caller" is the identity the
  embedder passes with a call. Where it is known, a `conflict.version` names who or what
  changed the file.

### 3.4 Results

- Every tool declares an input schema and a result schema. A result is structured data
  that fits its schema; one that does not is the server's defect and is refused before
  it leaves (rule 5.2).
- Over MCP the structured result is the `structuredContent`, and the text content beside
  it is the same JSON, serialised once. There is no prose rendering.
- **The text form, for four tools only** (rule 5.1a):
  `read`, `shell`, `git_diff`, and `grep` in its `content` mode. Their result is long
  text, and a client that prefers a structured part hides text sent beside it
  (`docs/decisions/mcp-library.md`). In the tool layer their result is structured and
  declared like every other. Over MCP the binding sends text only and no structured
  part: a header of the result's facts, a line holding only `---`, then the text as it
  is. The header is one fact to a line, `name: value`, the names and their order fixed
  by the tool's declared result; a value that could be misread is written as a JSON
  string. This list is closed. A new tool does not get a text form. The MCP list
  carries no result schema for these four, since the protocol would then require a
  structured part; the engine's tool definitions as data carry it, and a call in
  process returns the structured result.

  ```
  path: src/app.go
  version: 9f2c41d07a3b
  lines: 1-2000
  total_lines: 5400
  cut: true
  next_offset: 2001
  ---
  1: package app
  2: …
  ```

- Names are the same everywhere (rule 5.3): `path`, `version`, `repo`, `process`,
  `snapshot`, `limit`, `cursor`, `next_cursor`, `cut`, `total`.
- Order is stable (rule 3.3): lists are sorted by a stated key, and the same call
  against the same state gives the same result.

### 3.5 Bounds, cuts and pages

- Every result has a bound, stated in §6 and in the tool's description.
- A result that was cut says so: `cut: true`, how much was left out, and the field to
  pass to get the rest (`next_offset` or `next_cursor`).
- A list takes `limit` and `cursor`, and returns `next_cursor` when there is more. A
  cursor is opaque and is good for the engine's life. One from an earlier life is
  refused, `req.invalid.cursor`, with `next` naming the same call without it.
- A result shows a default set of fields. A tool that has more takes `fields`, a list of
  names, and says which it left out in `omitted_fields` (rule 4.4).
- Where a query would match too much, the result gives counts and how to narrow before
  content (rule 4.5).
- Text in one call is at most **64 KiB**, in an argument or in a
  result. More than that travels by `upload` and `download` (§6.7).

### 3.6 Refusals

A refusal is an answer. It has six parts:

| Field | What it holds |
|---|---|
| `code` | hierarchical, dot-separated, stable, matched by prefix (§4) |
| `reason` | one plain sentence: what was refused and why |
| `now` | what is true now, that the caller needs to choose its next call |
| `next` | the call that would work next, in the form that call takes |
| `retry` | `no`, `yes`, or `after <seconds>` |
| `details` | optional structured data for a client layer: the field at fault (rule 2.5), what is needed (§8) |

Over MCP a refusal is a tool result with `isError`. Its text content is the whole
refusal in this form, because the text is what a model is handed:

```
refused: conflict.version
reason: src/app.go changed since you read it
now: version 9f2c41d07a3b, changed by shell command p14
next: read src/app.go, then write with that version
retry: no
```

Its `structuredContent` holds the same six fields, for a client layer to act on before a
model sees anything. The two agree. A refusal never carries a secret, a stack trace or
another caller's data (rule 2.4). A call the protocol itself cannot accept (an unknown
tool, arguments that are not an object) is the protocol's own error, not a refusal.

### 3.7 A call sent twice

The protocol does not resume a broken response: the client sends the call again. A
caller may put an id of its own choosing in the call's `_meta`, under
`run.loa.workspace/call`. Every tool that changes something honours it: a repeat of an
id gets the first call's answer, marked `run.loa.workspace/repeated` in the result's
`_meta`, and nothing is done twice. Without an id every call is new.

The id is recorded on what the call made, so it survives the engine's restart, which is
the case that matters most (the engine dies after a command ran and before its answer
was read):

- a command's id is on its process, and a repeat answers from the process;
- a change's id is on its receipt, and a repeat answers from the receipt for as long as
  the receipt is kept (§6.3): an id sent again after its receipt was pruned is a new call.
  The answer is the first call's as far as the receipt holds it: an `edit`'s `edits` and
  `region` are not held, nor any change's `check`, and are left out; a check is not run
  again. A change whose check failed committed no receipt, so the same call sent again
  makes the change and runs its check again. An id is one call of one tool, and an id names
  one call with its arguments: the receipt keeps a hash of the call's tool and arguments,
  decoded and encoded again, so that the same arguments spelled another way are the same
  call, and the same id with other arguments is refused, `req.invalid.params`, saying that
  the id was used for another call, and nothing is done. A receipt made before receipts
  kept that hash cannot be told to be the same call, and an id that names one is refused
  in the same way. A `write` whose content the file already holds, sent with an id whose
  receipt asks the same, is the call sent again and is answered as it, marked;
- a call that makes neither (`git_commit`, `git_reset`, `git_push`, `git_fetch`,
  `process_kill`, `restore_files`) is answered from the engine's memory of its last 1,024
  such ids, which does not survive a restart.

**A credential beside the call.** The second reserved key is `run.loa.workspace/credential`:
a git credential the caller supplies for one call to `git_fetch` or `git_push`, to a
workspace whose owner said it takes one (§6.5, §8). Its value is an object:

| Part | Is |
|---|---|
| `remote` | the URL of the remote it is for: the workspace's own, which `workspace` says (`repositories[].remote`) |
| `token` | a bare token, sent to git as the password of the user `x-access-token`: no user, no colon, one line, at most 4 KiB |
| `operations` | what it may be used for: a non-empty list from `git_fetch` and `git_push` |
| `expires_at` | when it ends, in RFC 3339 |

No other part is taken. The key rides beside a tool call and is in no tool's arguments: it
is in no input schema, and no description offers it as an argument. The server takes it
out of the call's `_meta` at the door and keeps it apart, so that nothing that logs,
hashes, records or repeats `_meta` (the id's record above, a receipt, the daemon's
record of a call) can see it; it is dropped when the call ends and kept by nothing, so
that the next call has none unless it brings one. Git is given its token only when git
asks for one, down the pipe of the credential helper scoped to the workspace's remote
(`docs/decisions/git-credential.md` §4): a remote that gives anyone what it holds is sent
nothing, however good the credential. What it is refused with, each in the refusal's
form and none repeating a part of the credential, nor the remote it named:

| The call | Is refused |
|---|---|
| carries the key to any tool but `git_fetch`, `git_push` and `git_push_plan` | `req.invalid.params`, `details.field` `_meta.run.loa.workspace/credential`, before the tool's arguments are read |
| carries it to a workspace that takes none | the same, saying so |
| carries a value that is not well formed (not an object, a part missing or of another type, a part this contract does not name) | `req.invalid.params`, `details.field` naming the part, or the key |
| carries one for another `remote`, or whose `operations` lack the tool called | `req.invalid.params`, `details.field` `….remote` or `….operations`; nothing is sent |
| carries one that has ended (`expires_at` is not after the workspace's own clock) | `unavailable.credential`, `retry: yes`: make a new one and send it |
| carries one that ends further off than the workspace's owner allows (2 hours unless the configuration says another) | `req.invalid.params`, `details.field` `….expires_at`, the reason saying the most |
| carries none, and the remote asks for one | `needs.credential`, `next` telling the model to tell its user that a credential is needed, that the host that runs it supplies one with the call (the key's name), and never to put a token anywhere itself |
| carries one the remote refuses | `needs.credential` |

A repeated call id is judged by the credential on it before it is recalled, as the first call was: a repeat with a credential that is wrong in any way the table above names (ended, too long, another remote or operation, not taken) is refused as that credential is, and a repeat with none is answered from memory, marked as a repeat, since that sends nothing anywhere and a retry after a lost reply may arrive without one.

The credential is the host's to supply: a model cannot set a call's `_meta`, and no description or refusal tells it to obtain or carry a token; it tells it to tell its user.

The server never calls out for a credential (§2). The caller makes it where its
authorization lives (a GitHub App's installation token, limited to the workspace's
repositories, of about an hour) and sends it with the call that needs it.

**Environment values beside the call.** The third reserved key is `run.loa.workspace/env`:
variables the caller supplies for one call to `shell` (a foreground command, or a background process,
for the life of that command or process alone), to a workspace whose owner said it takes them
(`shell.caller_env`; §6.4). The host that calls resolves a secret on its own side and sends its value; the
server never calls out for one and keeps none. Its value is an object of variable names to string values.
The key rides beside a tool call and is in no tool's arguments; the server takes it out of `_meta` at the door
and keeps it apart, as it does a credential, so that nothing that logs, hashes, records or repeats `_meta` can see
it, and drops it when the call ends.

*What it is for, and what it is not.* The values are for the workspace's own commands, which can read them and
transform them (`printenv | base64`). Redaction protects against an accidental echo of a value in output, the
engine's records and the answer; it is not a guard against the agent that runs the commands, and a value that
must be kept from the agent is not sent. Where the workspace's commands are confined, **on Linux under
bubblewrap** each command has a process namespace of its own, so a later command cannot read an earlier
background process's environment; **on macOS under Seatbelt it can**: the profile allows `sysctl-read`, and a
sandboxed command that asks `kern.procargs2` for another process of the same user (a background process the call
started, the daemon itself) is answered with its environment, as observed on macOS 26 (the probe found its own
test values in the environment of other processes). So on macOS a background process's values are readable by every
command of the workspace for as long as it runs. A host that cannot accept that does not send secrets to a
Seatbelt workspace.

*Which names are taken:* letters, digits and underscores, not starting with a digit, at most 128 characters; at
most 32 variables; a value of at least 4 bytes (a shorter one would come back in clear, as no redaction finds it,
so it is refused; an empty value is fine), at most 16 KiB, with no NUL byte; at most 64 KiB in all. *Which are
refused, and why*, by name, case-sensitive except where the first column says either case, and each with the
refusal naming the variable and never the value:

| Name | Why |
|---|---|
| `PATH`, `HOME`, `TMPDIR`, the engine's marker variable | the engine sets it for every command itself: where the command's programs, home and temp are, and what its detached programs are found by |
| every `*_PROXY`, `NO_PROXY`, in either case | the egress proxy's settings are the daemon's: how a command reaches the network is the owner's to decide |
| `LD_*`, `DYLD_*` | the dynamic loader reads it, in the confinement's own helper too (this binary, run under the command's environment), before the confinement stands |
| `GODEBUG`, `GOGC`, `GOMEMLIMIT`, `GOMAXPROCS`, `GOTRACEBACK`, `GORACE`, `GOCOVERDIR` | the Go runtime of that helper reads it (it can crash it, starve it or write a core); the toolchain's own `GOPATH`, `GOFLAGS`, `GOPROXY` and the like are not refused |
| `GLIBC_TUNABLES`, `MALLOC_*`, `GCONV_PATH`, `LOCPATH`, `NLSPATH`, `RESOLV_*`, `RES_OPTIONS`, `HOSTALIASES`, `TZDIR` | the C library reads it before any program's own code: it loads converters, locale and zone data from where the call says, and changes how names resolve |
| `GIT_*` | git reads it, and it would move the repository, the configuration or the programs git runs, which the engine fixes |
| `SSH_*` | it points ssh at an agent socket or a program that asks for a passphrase: a way to a credential the maintainer did not give |
| `XDG_*` | it moves where programs, git among them, read their configuration and data from |
| `BASH_*`, `ENV`, `SHELLOPTS`, `BASHOPTS`, `PS4`, `IFS`, `CDPATH`, `GLOBIGNORE`, `PROMPT_COMMAND` | the shell reads it before the command, so that something else than the command the engine judged would run or parse differently |
| `PYTHONSTARTUP`, `PYTHONPATH`, `PYTHONHOME`, `NODE_OPTIONS`, `NODE_PATH`, `RUBYOPT`, `RUBYLIB`, `PERL5OPT`, `PERL5LIB`, `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `_JAVA_OPTIONS` | an interpreter reads it at start-up and runs or loads code it names, before the program the command runs: a hook beside the command the engine judged |
| any name the workspace's own configuration sets (`env`) | a call does not override the owner |

The defaults the engine fixes (`LANG`, `TERM`, `PAGER`, `CI` and the like) may be set by a call, as the owner's
configuration may.

*What happens to a value:* it is in the command's environment; what the command prints is redacted of it as the
output is taken in, before the capture, the output's file, a watch or a kept output sees a byte, each occurrence
shown as `[NAME]`, with the rule the engine already applies to the secrets its configuration references; it is in
no row, fact, reply, receipt, refusal or log line, and not in a file; it lives as long as the command's output can
still come (for a background process, as long as the process), and is let go of then. A server restarted with a
table of processes does not need it: nothing it keeps names one. A value that is transformed (base64, split,
hashed, a PEM printed line by line) before it is printed is not found.

*Not part of a call's identity.* A call id names one call of one tool with its arguments; the environment is not
among them. A call id sent again with other values answers the first run (marked as a repeat) and runs nothing, as
it does with the same values, and the new values are not delivered anywhere. (A repeat is still judged at the door
as any call is: values that are malformed are refused.)

| The call | Is refused |
|---|---|
| carries the key to any tool but `shell` | `req.invalid.params`, `details.field` `_meta.run.loa.workspace/env`, before the tool's arguments are read |
| carries it to a workspace that takes none | the same, saying `shell.caller_env` is not set |
| carries a value that is not an object of strings | `req.invalid.params`, `details.field` the key |
| carries a name that is no variable's name, or too many variables, or too much | `req.invalid.params`, `details.field` the key (a name that is no name is never said back) |
| carries a name that is refused (above) | `req.invalid.params`, `details.field` `….NAME`; the command is not run |
| carries a value of one to three bytes, or one that is too long or has a NUL | `req.invalid.params`, `details.field` `….NAME`; the command is not run |

No refusal repeats a value. The key is the host's to supply: a model cannot set a call's `_meta`, and the
description says only that the host may set variables for the call and that a value in the output shows as
`[NAME]`.

### 3.8 Hints

Every tool carries its hints, and they are true (rule 1.5): read-only; destructive (it
can lose something no later call of this contract restores); idempotent (the same call
again changes nothing more); open-world (it can reach outside the workspace). §6 gives
each tool's.

### 3.9 How long a call may take

A call answers within the workspace's **call bound**, which the embedder sets. A proxy
between the caller and the workspace cuts a response that stays silent for about 30
seconds, so the default depends on whether the response can be kept from falling silent:

- Over stdio, in process, and over HTTP where the response is a stream the server keeps
  alive, the default is **90 seconds**, so that most builds and test runs answer in
  one call. It sits under two minutes on purpose: common clients move a call that has
  not answered in two minutes into a background task of their own, and the model then
  holds a task and an answer that arrives out of turn. Under that, the workspace's own
  answer (still running, and how to wait) reaches the model in the call.
- Over HTTP where the response cannot be kept alive, the default is **25 seconds**.

The SDK does not keep a silent response alive, so the HTTP binding does, by a comment
line on the response stream every few seconds (`docs/decisions/mcp-library.md`). It is
the embedder's setting, on by default.

A call that waits also sends the protocol's progress notification at least every 10
seconds to a caller that asked for progress. Work that outlasts the bound goes on, and
the result says how to wait for it (§6.4). The description of every tool that waits
states the number, and says in one sentence what to do when the bound passes: wait on
the process, do not run the command again.

## 4. The codes

Matched by prefix. The first part says the kind, which is also what the `workspace`
command's exit code follows (the CLI standard).

| Code | Meaning |
|---|---|
| `req.invalid.params` | an argument is missing or wrong; `details.field` names it and what it must be. Also a credential beside the call that is not well formed, is not for this tool, this remote or this operation, or ends too far off (§3.7); its field is `_meta.run.loa.workspace/credential`, with a dot and the part |
| `req.invalid.path` | the path leaves the root |
| `req.invalid.patch` | the patch does not parse; the line is named |
| `req.invalid.placeholder` | the content holds a line that stands for omitted text (`...`, `// rest unchanged`) |
| `req.invalid.cursor` | the cursor is from an earlier life of the engine, or is not one |
| `req.invalid.binary` | the file is not text; `next` names `download` or `shell` |
| `req.too_large` | text past the bound of §3.5; `next` names `upload` or a narrower call |
| `auth.forbidden.read` | the configuration hides this path |
| `auth.forbidden.write` | the path is on the protected list; or a commit or a push would carry a protected path that was added, changed or deleted, and `details.protected_paths` names each (§6.5) |
| `auth.forbidden.grant` | outside every grant, and the manifest says such a call is refused (§9) |
| `auth.forbidden.egress` | a request a command sent that the workspace may not send as it is, refused by the attaching party's rule: plain HTTP to a gated host, names that differ, an address not reached, a host not allowed; the record's line says which (§8.3, §8.4) |
| `not_found.file` | no such path; up to three nearest paths in `now` |
| `not_found.edit_match` | the old string is not in the file; the closest lines in `now`; says when the new string is already there |
| `not_found.repository` | no repository at `repo`, or none in the workspace |
| `not_found.ref` | no such commit, branch or tag |
| `not_found.process` | no process of that id |
| `not_found.snapshot` | no snapshot of that id, or it was pruned |
| `conflict.version` | the file is not at the version named |
| `conflict.version_required` | this call needs a version and none was named; `now` gives the file's |
| `conflict.exists` | a create onto a path that exists, or a move onto one |
| `conflict.edit_ambiguous` | the old string occurs more than once; the lines in `now` |
| `conflict.patch_verification` | a hunk does not apply; nothing was changed |
| `conflict.check_failed` | the check exited non-zero, was killed or ran past its timeout; every file of the change was put back; how it ended in `reason`, and in `now` what it wrote elsewhere and its output (§6.3) |
| `conflict.process_running` | a process is running that the call cannot work beside (`restore_files`) |
| `conflict.git` | git refused for a reason the caller can act on (a bad pathspec, a push the remote rejected, a merge under way); git's own words, bounded, in `now`. At a commit, also a file git cannot read and a lock on the index, each named, with the way on in `next` (§6.5) |
| `conflict.not_put_back` | a change failed part way and could not be put back whole: it was not kept, and the tree is not as it was; `now` names each path that is not, with its version now, and `next` says first that each is as `now` says and to read them before anything else, then the wider way back: an embedder's tool that reverts a receipt, with the change's receipt, where one is listed, or else, where snapshots are on, `restore_files` with the latest snapshot of the repository that holds the paths, or, for a change that carried a check, the snapshot its check took before it where one was taken (where none was, the latest, saying why this change had none), saying that a path git ignores is in no snapshot where snapshots leave it out |
| `needs.approval` | a person's approval would let this call through (§7) |
| `needs.credential` | the workspace lacks a credential for this: the secret is not there, or is not granted for this use (§8); or the remote asked for a credential and the call carried none, or one the remote refuses (§3.7) |
| `unavailable.credential` | the secret's source cannot be reached now; or the credential the caller supplied with the call has ended; `retry: yes` (§8, §3.7) |
| `unavailable.sandbox` | the confinement could not be set up; nothing ran |
| `unavailable.git` | git is not installed here |
| `unavailable.remote` | a fetch or a push could not reach the remote; `retry: yes` |
| `unavailable.shell` | the command could not be started |
| `unavailable.check` | a check was asked for and no command can be run here |
| `unavailable.busy` | another change holds the lock; where a change's check holds it, `reason` says for at most how many more seconds and `retry` is `after` that many |
| `unavailable.snapshot` | the snapshot could not be taken and the configuration forbids running a command without one (a change with a check is refused with it), or the call is a restore, which never goes on without one |
| `limit.processes` | too many processes or commands at once |
| `limit.quota` | the workspace is at its size limit |
| `limit.output` | the command passed the output ceiling and was killed |
| `internal` | the engine's own failure; `retry: yes`; nothing of the cause |

`retry` is `yes` or `after` for `unavailable.remote`, `unavailable.credential`,
`unavailable.busy` and `internal`, and for a `conflict.git` of a file that vanished or was
being written as git read it, where the same call may succeed; `no` for the rest. A layer in front may send such a call again without showing the
refusal to anyone; every other refusal is the caller's to read. A change that could not be
put back is `conflict.not_put_back` and never `internal`: the server knows what happened
and which paths are not as they were, and a layer that sent the call again would hide
them. A push the configuration
forbids is `auth.forbidden.grant`. A secret named for a command's environment that does
not resolve is `needs.credential`. A secret that is not there, or not granted for the
use, is `needs.credential`, and one whose source cannot be reached now is
`unavailable.credential`; a server that cannot tell the two apart answers
`needs.credential`, as every server of this repository does today (§8).

## 5. What the description of every tool states

Beside what §6 asks of each: what it is for and which shell habit it replaces; each
bound, as a number; what the result will contain; and, where the workspace's
configuration changes what is possible, what is true here (the repositories and where
they are, the granted prefixes, whether a command can be put back). A tool named for a
shell habit does what the habit does (rule 1.4).

**The list has a budget.** A model pays for the whole list in every session. The
baseline's listing, counted as each tool's name, description and input schema as a
client receives them, is at most **36,000 characters** (about 9,000 tokens), and no
description is longer than 1,500. The budget is one total for the whole baseline with
everything listed: all twenty-eight tools, `check` offered, snapshots, `git_fetch`,
`git_push` and `git_push_plan`, each description as long as its configuration can make it. It is not a figure
per tool and does not grow with the number of tools, since what it protects is a
model's context, which the whole list spends; the tools still to be built fit inside it.
It was 32,000 until 2026-11-13: that figure was set at eighteen tools from one
measurement, and the baseline is twenty-eight.

An embedder's own tools (§10) are counted apart, under a bound of their own that the
embedder states: they can neither push the baseline past its budget nor hide behind it.
So is what an embedder adds to a tool of the contract's name: an argument the contract's
definition of that tool has not (the hosted sandbox service's edge adds `sandbox` to every tool, §10)
is counted with the embedder's own tools, as the difference it makes to the input
schema's compact JSON, and taken out of that tool's size. The description stays the
baseline's, since it is the server's own text for the contract's tool. The baseline,
the extension so counted, and their sum, which is what a model is sent, are reported,
and for each tool that has one, what was added to it.
The checker reports the listing's size, tool by tool, fails a baseline past the budget
and says which tools are largest, and sums the other tools apart, failing them past the
bound it is given for them (`--extension-budget`); given none, it reports their size,
fails nothing, and says that no bound was given. Hiding a tool a model will not use
(`patch`, or `edit` and `write`, by the model's family) is the embedder's lever (§10).

A description's length is bounded by construction, not by luck: every string of the
configuration that a description says has a bound, and a configuration past one is
refused when the server starts, naming the setting and its bound. In the engine's tools
they are a remote's URL (512 characters), the author's name (100) and email (254), each
host a command may reach (260), each variable a command is given, which is how an
exposed secret is named (64), and an added tool that a description names, as the tool
that reverts a receipt (64). A description that says a list (the hosts, the secrets)
also cuts it to fit, by count, and `workspace` has it whole.

## 6. The tools

Twenty-eight, in seven groups. "Listed" says when a tool is in the list (§3.1). Hints
are R (read-only), D (destructive), I (idempotent), O (open-world).

### 6.1 The workspace

**`workspace`**, hints R I. Listed always. No arguments. Beside what follows it gives
`tools`, `receipts` and `checks` (§10a).

What this workspace is and what the caller can reach, so that it does not have to look
around (design §6, §8). The result: `contract` (`workspace/1`); `root`; `repositories`
(for each: `path`, `branch`, `head`, `remote`, whether it may be pushed); `sources` (what
the manifest put in place, and whether each may be changed); `grants` (for each: the
kind, the pattern, the operations, and what happens outside it: `refused` or `held`);
`secrets` (for each: its name, never its value, and how it reaches the work, `how`, one
of three ways and no other: `exposed`, to the shell under which variable (`variable`);
`gated`, attached by the party that attaches it to an HTTPS request to one of its hosts
(`hosts`, each as §8.1 writes it), so that no command sees it; `git`, carried by git's
own requests for the remote, for which git operations (`operations`, named by the tools
that make them, `git_fetch` and `git_push`), so that no command can read it. Where the
server's own tools carry a `git` secret, as the engine's do through their scoped helper,
those tools use it and no command can use or read it. Where an embedder attaches a `git`
secret outside the machine, which requests it is attached to is the embedder's rule,
stated in its own documents and its tools' descriptions; what that rule may be is
**awaiting the maintainer's decision (2026-11-14)**, and open (§12). Today the engine's `workspace` lists each exposed secret, with
`how: exposed` and its `variable`, and the remote's credential as a `git` secret where
a listed tool can use it (not where the caller supplies the credential with each call, §3.7: the workspace holds none), with `operations` naming the tools it serves (`git_fetch`, and
`git_push` where that is listed), named, since the workspace's owner gives it no name,
by the host it is for (the remote's host, the engine having no other name for it) until
the policy's format (§8.1) gives it its `name`; and since the engine attaches nothing to
a request, no server of this repository reports a gated secret, which a hosted sandbox may,
attaching by the rules of §8.2); `confinement` (the strategy; `outside`, what a command reaches outside the
machine: `none`, `hosts` or `any`; and the hosts); `programs`; `file_snapshots`
(on or off, what they cover here, and the guard); `limits` (the numbers of §3.5, §3.9 and §6.4);
`now` (the time on the workspace's clock, RFC 3339, UTC: a caller that has only the
tools has no other clock); and, on a server that lists `shell`, `drops_output` (§10a).

It says the machine, so that a caller does not spend calls finding out (rule 1.1):

- **`confinement.outside`** says in one word what a command reaches outside the
  machine. `network: true` with an empty list of hosts was read by every model that met
  it as "the network is allowed", when no outside host could be reached. `none` means a
  download or an install from a registry fails; `any` is said where commands are not
  confined, whatever the configuration allows, since nothing holds them to it.
- **`programs`** is which of a fixed list of common programs (interpreters, compilers,
  package managers; the list is the contract's data) were found on a command's path
  when the workspace started. Names, found at the start: never a version, and no
  promise that a program works. A server that did not look leaves the field out.
- **`restored`** is present where this workspace's tree opened at the head of a branch of its own
  name that the remote already had, or of the ref its saves go to where the setup named one
  (`save_branch`, `docs/serve.md`: the save ref is looked for first, then the branch; what a save leaves
  there), and absent where the branch began at a ref: `from` (the branch of the remote it opened at),
  `at` (the commit the tree opened at, the head of that branch), `saved_at` (when that commit was made, RFC 3339, UTC) and `not_restored` (what a save never
  carries, in words: ignored files, the snapshots, processes and their output, and the record of
  answered call ids). It says no more than that the remote had the branch: whether another machine did
  that work is not known to the server. What `not_restored` lists is not in the tree, whatever was there
  before: a command that was running is gone, a call id repeated is done again and not recognised as a
  repeat, and a build's output is made again.
- **Each repository says `commands_write`**: whether a command can change its
  metadata. False under a confinement (§6.5).
- **The description says the workspace is one place**: its files, its repository and
  its processes are shared by every caller of the server, and `git_commit` without
  `paths` commits whatever differs, whoever changed it.

### 6.2 Reading

| Tool | Hints | Listed |
|---|---|---|
| `read` | R I | always |
| `stat` | R I | always |
| `list` | R I | always |
| `glob` | R I | always |
| `grep` | R I | always |
| `outline` | R I | always |

**`read(path, offset?, limit?)`**. Text form. The file as numbered lines (`N: text`), from
`offset` (1-based, default 1), at most `limit` lines (default and ceiling 2,000) and at
most 64 KiB; a line longer than 2,000 characters is cut with a marker. Facts: `path`,
`version`, `lines` (the range shown), `total_lines`, `cut`, `next_offset`. A directory
is refused with `next` naming `list`, and an `offset` past the end is refused with the
file's line count in `now`. A binary file is refused, `req.invalid.binary`. An
image of at most 1 MiB *(the bound is proposed)* is returned as image content with its
facts as text; a larger one is refused with `next` naming `download`. The description
states that the number, colon and space are not part of the file.

**`stat(path)`**. `path`, `exists`, `kind` (`file`, `dir`, `link`), `size`, `version`
(files only), `binary`.

**`list(path?, depth?, limit?, cursor?)`**. The entries under `path` (default the root),
to `depth` (default 2), sorted by path, 500 to a page. Each: `path`, `kind`, `size`.
Paths that git ignores are left out, and the result says how many.

**`glob(pattern, path?, limit?, cursor?)`**. Files whose path matches (`**`, `{a,b}`; a
pattern with no `/` matches at any depth),
sorted newest first then by path, 100 to a page (ceiling 500). `total` is the count of
all matches.

**`grep(pattern, path?, include?, mode?, limit?, cursor?)`**. RE2 syntax, said in the
description. `mode` is `files` (default: each path with its count), `count` (the totals
only), or `content` (text form: lines as `path:line: text`, each at most 2 KiB), 100
items to a page. Every mode returns `total_matches` and `total_files`; past 1,000
matches in `content` mode the result is the counts by file and how to narrow, not
content. A pattern the engine rejects is `req.invalid.params` with the engine's reason,
never an empty result. A hidden path never appears. `files` mode sorts by count, then
path. Binary files and files over 20 MiB are not searched, and the result says how many
were passed over.

**`outline(path?, limit?, cursor?)`**. The definitions in a file, or in the code files
under a directory, each with its `kind`, `name`, `line` and, for a method, its
`receiver`, and its signature cut at 160 characters; 500 to a page, over at most 2,000
files. The result says for each file whether it was parsed exactly (Go) or scanned
(TypeScript, JavaScript, Vue, Svelte, Rust, Python; anything else by its top-level
lines, a shell file's functions among them). `files_read` counts the files that were
read: a file read with no definition found is counted and not listed, so that an answer
with no entries says whether anything was looked at.

In `list`, `glob` and `grep`, what never appears is what git ignores and what the
workspace's configuration hides. A file whose name starts with a dot is a file like any
other. (The descriptions used to say "hidden paths", which a model read as dotfiles.)

### 6.3 Changing files

| Tool | Hints | Listed |
|---|---|---|
| `write` | D I | always |
| `edit` | D | always |
| `patch` | D | always |
| `change` | D | always |

All four go through one primitive, the change set (design §5): the files of one call
change together or not at all (the edits within one file of an `edit` are the one
exception, below), whole against other writers through a lock and against a
crash through a journal read at start. Each result is a **receipt**: `receipt` (an id),
and `files`, each with `path`, `before` and `after` (versions; `absent` where the file
did not or does not exist). The engine keeps what was there before for its last 100
receipts or 64 MiB, whichever comes first *(proposed)*; a change whose content before
is itself past 64 MiB keeps none, and its result says so, `before_kept: false`, a field
present only then. An embedder's extension may
revert a receipt (the hosted sandbox service's `undo`), and no tool of this contract does. A receipt
past the last 100 is pruned, and with it the call's id it holds: the same id sent after
that is a new call, and its change is made again (§3.7).

The calls of `write`, `edit`, `patch`, `change` and `restore_files` that arrive together
are made one at a time, in the order the server received them. At most 64 wait, and none
waits longer than 30 seconds or half the call bound, whichever is less; past either the
call is refused, `unavailable.busy`, `retry: yes`, and nothing is changed. The
descriptions of the four changing tools say what a model needs before it calls: that
calls sent together are made in the order received. What it needs at the refusal (that
a call refused `unavailable.busy` changed nothing and is sent again, that another change
is being made, or how many wait already, or how long it waited) is said by the
refusal's `reason`, `now` and `next`, and not by the descriptions.

Each takes an optional **`check`**: `{command, timeout?}`. It is taken where `shell` is
listed, since a check is a command as `shell` runs one, and refused elsewhere (§10a);
`workspace` reports `checks` true exactly there. What would stop the command from
starting and can be known first is refused before anything is written, and nothing is
changed: a command the approval rule holds (`needs.approval`, §7), no confinement, a
secret that does not resolve (`needs.credential`), as many processes or commands waited
on as may be (`limit.processes`), a `timeout` past the most, a command past the 64 KiB
of §3.5. Then, under the change lock, held throughout: where snapshots are on, a
snapshot of the repository is taken before the change is applied, by the rule a
command's follows (§6.6): where none can be (the repository is past the guard, or its
files kept changing while it was taken) the change is applied and its check runs all the
same, since the receipt, not the snapshot, is what puts a failed check's change back, and
only where the embedder chose that a command is refused without a snapshot is the call
refused, `unavailable.snapshot`, before anything is written; the change is applied;
the command runs in the confined shell against the real tree, in the root, confined,
with the environment and the network a command has, its output redacted as a command's
is; and the receipt is committed only once the command has exited 0. The check is a
process of the workspace with an id, which `process_list` lists and `process_output`
reads. The lock is held while the check runs, so the check's timeout is at most the call
bound less two seconds, and is that when none is given. A check ends with its process
group: what it started is killed when it ends, and at its timeout it is killed with
everything it started.

If the check exits non-zero, is killed by a signal or runs past its timeout, every file
the change named is put back to what it held before the call, whatever the check did to
it (rewrote it, deleted it, put a link at its path), each directory the change made is
removed where it is empty, the receipt is resolved put back, and the call is refused,
`conflict.check_failed`, `retry: no`. Its `reason` says how the check ended; its `now`
says that the change was put back, what the check wrote outside the change where the
workspace takes snapshots (where no snapshot could be taken before this check, that none
was and why, that what the check wrote outside the change's files stays, and how far
back `restore_files` can go, naming the last snapshot or saying there is none yet; and
otherwise that it cannot say), the check's process, and
its output, bounded as `shell`'s is (30,000 bytes, a head and a tail, the part left out
named with the `process_output` call that reads it) and written as a JSON string, since
each field of a refusal is one line; its `next` says to correct the change so that the
check passes and send it again, or to send it without `check`. What the check itself
wrote elsewhere is not put back, and `check`'s description says so; nor is a directory
the change made that the check wrote into. A path of the change at which the check left
a directory is not put back either, since what is in it is the check's: the call is then
`conflict.not_put_back`, naming it, and its `reason` says that the check failed too. A
check that cannot start once the change is applied puts the change back, and is refused
with the start's own code, saying that nothing of the change was kept.

A check that passes lets the change be kept, and the result adds `check`: its `process`,
its `exit` (0), `output_bytes`, its `output` bounded as `shell`'s, `cut` and
`next_offset` where it was cut, and `snapshot`, the snapshot taken before the change,
where one was: `restore_files` with it undoes the change and the check together. Where
the workspace takes snapshots and none was taken, `no_snapshot` says why and how far back
`restore_files` can still put the files, in the words of a command's `no_snapshot`. So a
change of these four tries for a snapshot exactly when it carries a check. A `write` of the
content the file already holds, with a check, runs the check all the same: the call asks
that the file hold this and that it be checked, and it does. The check runs under the
lock as any does, with nothing to put back: passed, the result is the write's that
changed nothing, with `check`; failed or past its timeout, `conflict.check_failed`, whose
`now` says that the file already held the content, so the call changed nothing and there
was nothing to put back. One that also changes the file's mode is a change like any other.
No other changing tool succeeds with nothing changed: an `edit` whose `old` equals its
`new` is refused, a `patch` that looks applied is refused, and every write of a `change`
is a change with a receipt, which runs its check, whatever its content.

While a check runs, another change of these tools waits its turn in the queue as above,
and is refused `unavailable.busy` when its wait runs out; one that meets the engine's
lock from outside the queue (an embedder's own change) is refused at once. Either
refusal's `reason` says that a change's check holds the lock and for at most how many
more seconds, by the check's timeout, and its `retry` is `after` that many.

Where a check is run, `check` is said in full once, in `change`'s arguments (what it
runs, its timeout, what a failure does and what stays, what a passed check's result
says), and shortly in the other three's, which say what a failure does and name
`change`'s for the rest; `edit`'s adds that with a check its edits land all or none. The
listing's budget (§5) is the reason: the four would otherwise say it four times. This
differs from the engine's per-language check (`check` in its policy), which runs a
configured command on a copy beside the file, and over which the tools of this contract
are not made: here the change is on the real tree while the check runs, so a process
running in the background sees it, and other changes wait.

These are destructive in the hint's sense in a workspace with no snapshots and no
checkpoint: an overwrite cannot be put back by a later call of this contract.

**`write(path, content, version?, executable?, check?)`**. Creates the file with its
parents, or overwrites it. Over an existing file `version` is required (§3.3). Content
with an omission placeholder, or beginning `gitdir:`, is refused. The result adds
`bytes`, `lines` and `executable`. A write of the content the file already holds changes
no content, keeps no receipt and answers none; a check it carries is run (above).

`executable` is the one bit of a file's mode a caller says: true for a script or a
program, false to take it away. Left out, a new file is not one that is run and an
existing file stays as it is. It is not part of the version, which is of the content:
the same content with `executable` changes the mode alone and asks for no version. It
is one bit and not a mode because it is the one that matters to a caller and the one
git keeps. `stat` says it of a file, and `list` of each file that may be run. `edit`
keeps the file's mode.

**`edit(path, edits, version?, check?)`**. `edits` is a list of `{old, new,
replace_all?}`; one is the common case. Each `old` must occur exactly once, or
`replace_all` is set. Matching is tiered: exact; then ignoring trailing whitespace on
each line; then with typographic quotes, dashes and non-breaking spaces made plain. The
first tier with any match decides: several matches in it is ambiguous, with no fall to
the next. `old` and `new` are converted to the file's line endings, which are kept. An
`old` equal to its `new`, or empty, is refused as a bad argument. With several edits,
those that match are applied and the result gives each one's status (`applied`,
`no_match`, `ambiguous`, `overlap`); if none applies the call is refused,
`not_found.edit_match`, with every edit's reason. This is the one place in the contract
where the parts of a call do not land together, and it is deliberate: the edits of one
call are independent, and applying what matched saves a round trip. It does not hold
with a `check`: when a check is given and any edit did not apply, the call is refused
whole, `not_found.edit_match` with each edit that did not apply and why, nothing is
changed and the check does not run, since a check over part of a change tests something
nobody asked for. The result adds the edited region with
four lines either side, at most 200 lines (neither the region nor `edits` is in the
answer to a call sent again, §3.7), and `drifted` when the caller named no
version and the file is not at the version the last receipt for the path left:
something outside the four changing tools changed it since.

**`patch(patch, check?)`**. Codex's grammar (`*** Begin Patch` to `*** End Patch`):
update, add, delete and move, across files. Every hunk is located and every path checked
before a byte is written. A hunk is found exactly, then ignoring trailing whitespace,
then trimmed on both sides (the grammar's own tiers, which are not `edit`'s). The grammar
is taken as the models trained on it write it, with nothing added: a delete or a move
names no version. An add onto a file that exists, and a delete of one that does not, are
`conflict.patch_verification`. A move onto a path where a file is, is `conflict.exists`.
A file named twice in one patch, under two names or one, is `req.invalid.patch`. A patch
that looks applied already (every file it names holds what it would make, as after a
call sent twice) is not a success: it is refused, `conflict.patch_verification`, and the
reason says that it looks applied. A patched file ends with a newline. The result's
`files` are sorted by path, and each has its `op` (`A`, `M`, `D`, `R`) beside `path`,
`before` and `after`; a move is two entries, as its receipt records it: the path it left
(`after` `absent`, and `moved_to` naming where it went) and the path it went to (`before`
`absent`), both `R`.

**`change(operations, check?)`**. The change set itself, for what the three above do not
say well: a delete or a move held to a version, a set of whole-file writes, a file's
mode. `operations` is a list of `{op: "write", path, content, version?, executable?}`,
`{op: "delete", path, version}` and `{op: "move", path, to, version}`, at least one and
at most 100, and 64 KiB of content in all. A write takes `executable` as `write` does. A
write over a file that exists names its version, and a write that creates names `absent`
or nothing; deletes and moves always name a version. `write`'s exception for content the
file already holds does not carry over: in a list every overwrite names its version. Each
operation is held to its version under the engine's lock, and every operation is
verified before anything is written: the list lands whole or not at all, as one change
with one receipt. A refusal names the operation it refuses, `operations[i]` with its kind
and path, in its `reason` and in `details.field` (`operations[i].version`, say), and says
that nothing was changed. A path is named by one operation of a list, as its `path` or as
a move's `to`, and by no other: a list that names one twice (two names for one file
counted as one, where the disk does not tell case) is refused, `req.invalid.params`, with
the second's field. So a move onto the path a delete of the same list frees, and a move of
a file a write of the same list makes, are each two calls. A move onto a path where
something is, is `conflict.exists`. Files only: an operation on a directory is refused,
`req.invalid.params`, saying so, and a directory that a delete or a move empties stays
where it is; no tool of the contract removes a directory. A command can (`rmdir` in
`shell`), and where `shell` is listed `change`'s description says so. The result is `patch`'s:
`files` sorted by path, each with `op` (`A`, `M`, `D`, `R`), `before` and `after`, a
move as two entries, the path it left with `moved_to`, recorded on the receipt as a
move; a write that changes only the mode is `M` with the same version before and after.
`receipt` and `before_kept` as every change has them.

### 6.4 Commands and processes

| Tool | Hints | Listed |
|---|---|---|
| `shell` | D O | where the configuration allows commands and a confinement is available, or `none` was chosen |
| `process_list` | R I | with `shell` |
| `process_output` | R I | with `shell` |
| `process_wait` | R I | with `shell` |
| `process_kill` | D I | with `shell` |

**`shell(command, cwd?, timeout?, background?, watch?)`**. Text form. At most 4 commands
run at once in a workspace, and at most 8 processes live in it; more is refused,
`limit.processes`. Because a command is not killed for running long, that refusal does
the tidying: `now` lists the processes running, each with its id, its command and how
long it has run and been silent, and `next` names `process_kill` for the one silent
longest. One command under
`bash -c`, confined as the configuration says, in `cwd` (default the root), with the
environment the configuration builds and nothing inherited. Stateless: a `cd` or an
export in one call means nothing to the next. Not interactive.

Every command is a process with an id (`p1`, `p2`, …) and its output is kept whole.

- Before the command runs, a snapshot of every repository in the workspace is taken
  where snapshots are on (§6.6). The result names it.
- The call answers when the command exits or at the call bound (§3.9), whichever is
  first. A command still running then goes on as a process, and the result says so with
  `next` naming `process_wait`.
- A command is not killed for running long, so a server started without `background`
  survives, as it does in Arbor today. It is killed at `timeout` only when the caller
  names one (ceiling 600 seconds unless the embedder set another), or when the
  configuration says commands are killed at a default (then 120 seconds), which the
  description states.
- `background: true` answers at once with the process's id and what it printed first.
  This is how a server is meant to be run.
- A program a command detaches from itself (it leaves the command's process group, as
  a daemon does with `setsid`) lives as long as that command and no longer, on every
  confinement, as far as the engine can see: under bubblewrap the command's PID
  namespace ends it; elsewhere the engine finds it by a marker in its environment and
  ends it at the command's end, at a kill and at the workspace's close. On Linux the
  marker finds it unless it ran a program again with an environment that leaves the
  marker out; on macOS the engine finds a detached process only when its program is not
  one of the system's own. While a background process runs, what it detached is in its
  `detached` (`running`, and `names`), and `process_kill` of it ends that too; once it
  has ended, `detached` says how many its end ended (`ended`, and `names`, at most 8),
  and `note` says which, why (a program a command starts ends with the command) and the
  call that keeps one running (`shell` with `background: true`); `note` is there only
  when something was ended. Names are the programs' names, never their arguments.
  The description says so in one clause where it is true. Under bubblewrap the engine
  cannot tell that the namespace ended anything, and `detached` says nothing there.
- A command that the caller is still waiting on and that passes the output ceiling
  (64 MiB) is killed, `limit.output`. A process running on its own is not: its oldest output is dropped, and `process_output` says how
  many bytes from the start are gone (`dropped_bytes`).
- Environment values the caller supplies for the call (`_meta`, `run.loa.workspace/env`, §3.7) are in the command's
  environment for that command alone, and what it prints is redacted of them, each shown as `[NAME]`; a workspace that
  takes none says so in the refusal of the key.
- Facts: `process`; `state` (`exited`, `running`, `killed`); `exit`; `snapshot`;
  `changed` (the count of files the command changed) and `changed_files` (up to 50 of
  them, each with its version now, so the caller reads again only those), with
  `changed_hidden`, how many of the files counted are ones the configuration hides from
  reading (§3.2), which `changed_files` never names (left out when none); `output_bytes`;
  `elapsed_seconds`; `detached`, where the command detached a program. What changed is the difference between the snapshot before the
  command and the one after it, so the result names both (`snapshot` and
  `snapshot_after`), and says when the first was reused from the command before
  (`snapshot_reused`; `docs/decisions/snapshots.md` §4). Where the repository is past the guard (§6.6), and where
  snapshots are off, the result says the change is unknown and that the caller should
  `stat` what it means to edit: `changed` is then the words
  `unknown (stat a file before you edit it)`, never zero and never left out;
  `cut`, and `next_offset` for `process_output`. Then the output, standard output and
  error merged in order: at most 30,000 bytes, as a head and a tail with the count left
  out between.
- `watch` is at most 4 `{name, pattern}`, each pattern at most 256 characters. The
  engine notes the first line that matches each. A watch is what `process_wait` waits on
  by name, and what an embedder hears as an event without reading output.
- A command the approval rule holds is refused, `needs.approval` (§7). A value of an
  exposed secret that appears in the output is replaced by its variable's name in
  brackets (values of 4 characters or more).

The description states, from the configuration: whether a snapshot is taken and that
`restore_files` puts the tree back, or that a command's file changes cannot be put back here;
the hosts a command may reach, or that it has no network; the call bound and the timeout
ceiling; the secrets exposed, by variable name, and that an exposed secret is hidden in
output only where its exact value appears (a command that encodes or splits it prints
it); that tools ignoring the proxy variables will not connect; and what to do when the
call returns before the command has ended: wait on the process, do not run it again.
One command reaches a server another started at `127.0.0.1` on its port, as on any
machine, with the proxy the environment sets or without it; where each command has a
network of its own (bubblewrap), the confinement puts the workspace's other commands'
servers on each command's loopback, and only those (`docs/decisions/loopback.md`). A
command started once `process_wait` has answered `listening` finds the server with its
first instruction. A host the workspace's proxy refused while a command ran is in the result's
`refused_hosts` (the host, the port, the rule), whether the command failed or not,
since a build can swallow the failure; `next` says what the workspace does reach and
that the workspace's owner decides. The proxy cannot tell which command asked, so where
other commands were running `refused_note` says a refusal may be another's.
`workspace` reports, under `confinement.refused`, the hosts refused since the server
started with how many times each, every caller's. The result of a background start
carries `next`: for a server the wait that helps
is `listening`, or a watch or a line, and not `exit`. Whatever the configuration has to
say, the description stays within the 1,500 characters of §5: long lists of
hosts or secrets are said by their count, and `workspace` has them whole.

**`process_list(ended?, limit?, cursor?)`**. The running processes; with `ended` true,
those that have ended too. The result's `ended` is how many have ended, whichever was
asked for, and the description says they are left out unless asked for: a workspace
that has run for a day holds a hundred ended commands, and a caller looking for its
server should not page through them. A server that cannot tell its callers apart says
in the description that the list is every caller's. Each process: `process`, `kind`, `command` (at most
200 characters), `state` (`running`, `exited`, `killed`, `lost`), `exit`, `ports` (every
port it listens on), `started`, `elapsed_seconds`, `reason` for one found gone at
the engine's start, and `detached` for what it detached from itself (looked for when
the list is asked for). `kind` is `user` for what a caller started (a change's check among them, §6.3) and `service` for what
an embedder runs through the seam (a language server). A service is listed, is not
killed by `process_kill`, and does not count toward the caller's `limit.processes`.

**`process_output(process, offset?, limit?)`**. The kept output from a byte `offset`
(default: the last 30,000 bytes), at most 30,000 bytes a call, with `next_offset`,
`total_bytes` and `dropped_bytes`. Structured, the text in `output`: this is paging through something
already bounded, and stays outside the closed list of §3.4.

**`process_wait(process, until, name?, pattern?)`**. Waits up to the call bound for
`until`: `exit`; `listening` (answers the port); `watch` with `name` (answers the line
and its offset); or `output` with `pattern`, which reads the kept output for a pattern
nobody declared. It takes `offset`, the `next_offset` of the caller's last result, and
returns only the output since, so a chain of waits stays small. When the bound passes
first the result is `timed_out: true` with the process's state, how long it has run,
and `next` naming the same call. That is a result, not a refusal. A
condition that can no longer hold (the process ended without it) says so.
`state` and `exit` are the process as it is when the call answers, so a watch that
matched says nothing of how the command ended: a wait until `exit` does. In every
result `elapsed_seconds` is how long the process has run, never how long a call waited.

**`process_kill(process)`**. Ends the process's group. Killing one that has ended
answers its state.

### 6.5 Git

| Tool | Hints | Listed |
|---|---|---|
| `git_status` | R I | where git is installed |
| `git_diff` | R I | where git is installed |
| `git_log` | R I | where git is installed |
| `git_commit` | (none) | where git is installed |
| `git_reset` | D | where git is installed |
| `git_fetch` | O I | where git is installed and the workspace was given a remote |
| `git_push` | O I | where git is installed, the workspace was given a remote, and it has a way to a credential for a push (its own, or the caller's with each call, §3.7) and leave to push |
| `git_push_plan` | R O I | where `git_push` is |

A repository may be made by a command while the engine lives, so a tool that needs one
is listed and refuses, `not_found.repository`, with the next step, until there is one
(§3.1). The remote of the two gated tools is another matter: **it is the one whoever
configured the workspace named, and it is never read from the repository.** A remote
that a command or a person wrote into the repository's configuration cannot become
where a credential is sent. So the remote cannot come true in an engine's life, and a
workspace that was given none lists neither tool; `git_push` (and `git_push_plan`) is listed only where the
configuration also gives a way to a credential and says the workspace may push.

Each takes `repo`, the path of a repository in the workspace, which may be left out when
there is exactly one. With none, or with several and no `repo`, the call is refused,
`not_found.repository`, and `now` lists the repositories there are. The engine runs git
itself, outside the confinement, with hooks off. Inside the shell, `git` has no
credential, and **under a confinement it reads the repository and cannot change it**:
the repository's own metadata (`.git`) is on the protected list (§3.2), which the
confinement holds for commands, so `git status`, `git log`, `git diff` and `git show`
work there and `git commit`, `git switch` and `git merge` do not. The tools of this
section are how the repository is changed. The description of `shell` says so, with the
tools the server lists, and a git command that fails for this reason carries `next` in
its result, saying why and which tool to call. Where commands are not confined, git in
the shell can change the repository and nothing of this is said.

**`git_status(repo?)`**. `branch`, `head`, `upstream`, `ahead`, `behind`, and the changed
files (each: `path`, `state`), 500 to a page, with `total`. It changes nothing, the index
included. A file whose path the configuration hides from reading (§3.2) is not listed and is
not in `total`: `hidden` says how many there are, and is left out when there are none.

**`git_diff(repo?, from?, to?, path?, offset?)`**. Text form. The working tree against
the head, or between two refs, bounded as `read` is, with `offset` a line of the diff.
Facts: `from`, `to`, `files`, `insertions`, `deletions`, `hidden`, `total_lines`, `cut`,
`next_offset`; the counts are of the whole diff, whatever part is returned. A file whose
path the configuration hides from reading (§3.2) is left out whole, its header and its lines,
and is not in `files`, `insertions` or `deletions`: `hidden` says how many files were
left out, and is left out when there were none. With `from`
alone it is the working tree against that commit. It changes nothing, the index
included: untracked files are shown through a copy of the index that is thrown away.

**`git_log(repo?, limit?, cursor?)`**. Commits, newest first, 20 to a page (ceiling 100): `commit`,
`author`, `date`, `subject`.

**`git_commit(repo?, message, paths?)`**. Stages the paths, or everything, and commits as
the workspace's author, dated by the engine's clock. Hooks do not run, and the description says so, since a caller
may be counting on a formatter in a pre-commit hook. The result: `committed`, `commit`,
`branch`, the files committed (at most 500, with `total`). With nothing to commit the result is `committed: false`
and the head as it is; that is a result, not a refusal, so a repeat reads as done.
**The engine does not commit a protected path (§3.2), or a path the configuration hides
from reading (`deny_read`), that was added, changed or deleted against the head**, whatever
put it in the tree (what is staged is judged as well as the tree, so a file left in the
index by an operation that stopped is not carried either; a hidden file that is tracked
already and is changed or deleted in the tree is refused the same way, and a checkpoint
records neither its new content nor its deletion): on Linux the confinement closes a
protected path only where it exists when a command starts, so a command can create one,
and a person or a program outside the tools can change any file. Such a commit is
refused, `auth.forbidden.write`: nothing is committed, the index and the files are as
they were, the reason names each path (at most twenty, then how many more) with what
happened to it and why it is protected, `details.protected_paths` lists them (`path`,
`change`) with `details.protected_total`, and `next` says to commit the other paths by
naming them in `paths`, which judges only what it names, and who can put these back:
where commands are not confined, a command; under a confinement no tool of the caller's
can (the file tools refuse the path and the confinement closes it to every command
once it exists), so a person removes or commits them. A file git ignores and does not
track is not carried, and does not count. A submodule added or changed is refused the
same way. The tree is judged by name before anything is staged, from git's listing of
it, which reads no file's content and writes nothing, so nothing a command leaves in the
tree stops the judging. **A repository of its own inside the tree** (a directory with its
own `.git`, as `git init` or `git clone` in a command makes one), with or without a
commit, is refused as that directory, the same way: git would carry one as a submodule,
and cannot add one with no commit. Its `next` says to commit the other files by naming
them in `paths`, and to ask a person to remove it or commit it himself; it is never sent
to a command to delete, since it may be the owner's, and nothing moves it: it stays in
the tree as it is. A checkpoint leaves it out, as it leaves out any protected path, and
says so. Two other things a command can leave stop the staging, and each is refused
`conflict.git` with nothing committed and the index and the files as they were: a file
git cannot read (a file of mode 000), named in `reason`, with `next` saying to make each
readable (`chmod u+r <path>`) or remove it, then call again, or to commit the other files
by `paths`; and a lock on the index (`index.lock`, left by a git that stopped), with
`next` saying, where commands can change the repository, to remove the lock if no
command running git is left, then call again, and elsewhere to call again shortly and
then ask the workspace's owner to remove it. A file that vanished or was being written
as git read it stays git's own failure, `conflict.git` with git's words in `now`, and
`next` says to call `git_commit` again, the same call, since nothing was changed, with
`retry: yes`. The description says, in a sentence, that a protected file that differs from
the head is the owner's. The
engine makes no commit of its own: a commit is always a call, the caller's or the
embedder's in process with its own message (Arbor's module makes its own at a turn's
end, at close, and before a checkout of a dirty tree).

**`git_reset(repo?, ref)`**. Resets the current branch and the working tree to `ref` (a
commit, a branch, a tag, a checkpoint). It is named for what it does: it moves the branch the caller
is on, and does not switch to another. Its description says so, and says how a caller switches to a branch or makes one where
that is possible (`git switch` in the shell, where commands are not confined). It is the engine's
operation `checkout`, which Arbor's module calls by that name, and does what it does:

- **Nothing is lost.** When the head it leaves is not an ancestor of `ref`, that head is first kept under
  `refs/workspace/saved/<branch>/<the head's first 12 characters>`, so no commit becomes
  unreachable, and the result names the ref (`saved`). A `ref` that is a descendant of where the branch is
  leaves nothing behind, and the result has no `saved`.
- **A tree with uncommitted changes is committed first**, as a checkpoint by the workspace's author,
  and the result names the commit (`checkpoint`): the work is in it, and it is kept as any commit the
  branch moves off is. A tree whose change is to a protected path (§3.2) is refused instead,
  `auth.forbidden.write`, as a commit of it would be: nothing moves, the tree is as it was, the paths are
  named and `next` says who can put them back. A path the configuration hides from reading (§3.2) is
  neither carried by the checkpoint nor destroyed by the reset: it stays in the tree, `dirty` is true, and
  no name is given; a reset that would destroy a tracked hidden file is refused.
- **A snapshot is not a ref, by any route.** A snapshot holds the whole tree, hidden files included. A commit is a
  snapshot's when a snapshot ref reaches it (the ref named, a tip, an expression for an older link of the chain,
  the hash of a link whose own ref was pruned), or when the snapshots' own identity made it, and no branch, tag,
  remote-tracking or saved ref reaches it; a `ref` that resolves to one is `req.invalid.params`, and `next` names `restore_files`, which
  puts a snapshot back. A commit the workspace's own history holds is never a snapshot's.
- **Only the workspace's own branch is moved, and only while no process runs.** A tree on another branch than the
  workspace's own is refused, `conflict.git`, and one on no branch (a detached head) is refused the same way,
  before any checkpoint is made: nothing is committed or moved, and `next` says to switch back (`git switch`,
  where commands are not confined). While a process of the workspace runs the call is refused,
  `conflict.process_running`, as `restore_files` is, naming each and the call that ends it: the move rewrites files under it.
- **A hidden file of the owner's own is not overwritten.** A path the configuration hides that the tree holds and
  no commit tracks (a local copy), where the commit to move to tracks it, refuses the call, `auth.forbidden.write`,
  counting such paths and naming none; the file is as it was.
- A `ref` that names no commit is `not_found.ref`, with `next` saying to name a commit, a branch or a tag
  the repository has; one that git would read as an option is `req.invalid.params`. A change that holds
  the lock is `unavailable.busy`, since the reset rewrites the tree under the same lock as a change.
- The result: `repo`, `branch` (the same as before), `head` (the commit it names, where the branch is now),
  `previous` (where the branch was when the call began, read under the change lock, the checkpoint apart), `checkpoint` and `saved` where
  they apply, and `dirty`. A call sent again with its id is answered from the first
  (§3.7).

**Where the tree and the contract differ.** §6.5 as first written refused a tree with uncommitted
changes and committed nothing for the caller. The engine commits a checkpoint first, which is what an embedder
that moves its branch back to an earlier turn needs (the work of the turn is not lost, and no caller has to
commit it before), and the build does the same: see the eleventh revision.

**`git_fetch(repo?)`**. Fetches the branches of the workspace's remote into
`refs/remotes/origin/*`, as a gated operation like `git_push`, so that a workspace that
lives for days can bring in what others pushed to a private remote with no credential
in the shell. It moves no branch and touches no file. The result: `remote`, the refs
that moved (`moved`, each with `ref`, `old` and `new`; `old` is empty for a ref that is
new; at most 500, with `total`). Nothing moved is an empty list, not a refusal. Its
description says how what was fetched is brought into a branch in this workspace: a
merge in the shell where commands are not confined, and otherwise that it can be
compared with `git_diff` and that no tool merges yet. Where the workspace holds no
credential the description says so, and a remote that asks for one is refused,
`needs.credential`. Where the workspace's owner has it take the caller's credential, the
description says that the workspace holds none, that the caller supplies one with the call
(§3.7), where, and what a model without one does: tell its user that the workspace needs a credential
for the remote, which the host that runs the model supplies, never the model; the model
never puts a token in a tool's argument, a file or a command. Asked for by the edge.

**`git_push_plan(repo?)`**. Says what `git_push` would send, and sends nothing. Read-only and idempotent: it
changes no file, no branch and no ref of the repository, fetches no object, and a call sent again with the
remote unchanged is answered the same. **It does contact the remote**: it asks the remote which commit its branch
is at (`git ls-remote`, the request `git_push` makes first), through the same gated path and with the same
credential as the push, so it takes the credential as `git_push` does (the caller's with the call where the
owner has it so, §3.7, listing `git_push` among its `operations`; a remote that asks for one and gets none is
`needs.credential`), and every refusal of reading the remote is the push's, with no part of the credential in it.
The result: `remote`, `branch`, `head` (the commit that would be pushed), `remote_head` (left out where the remote has no such
branch), `up_to_date` (the remote's branch is at `head`: nothing would be sent), `would_push`, the `commits` it would send
(newest first, at most 50, each `commit` and `subject`, the first line of its message) with `commit_total`, the `files`
the head changes against what the remote has (at most 100, each `path`, `change` (`added`, `changed`, `deleted`), `protected`
and, for a protected path, `why`; those the push would be refused for come first) with `file_total`, and `hidden`. A path the
configuration hides from reading (§3.2) is never listed: `hidden` counts the ones among them, `file_total` counts them too, and
no name and no commit message of a refusal names one. Where `git_push` would be refused (a protected or hidden path, or a remote
branch with commits this one lacks), the result is still a plan, with `would_push` false and `refused`, `code`, `reason`,
`now` and `next` in the words `git_push` would answer with; nothing was refused of the call itself. Where the remote's branch is at a commit this repository lacks, no base is known to count from: `commits` is
empty and `commit_total` 0 though commits are pending, and `refused` says why; the same when `up_to_date`. The `subject` of a commit is
history's own text, the line `git_log` shows, so the plan discloses nothing `git_log` does not. It is how a person is shown what
a push would do before it is asked for.

**`git_push(repo?)`**. Pushes the current branch to the branch of the same name on the
workspace's remote, and nothing else: no other branch, no tag, no delete. It never
forces: a push the remote refuses because its branch has commits this one lacks is
refused, `conflict.git`, and the remote's branch is where it was. A gated operation: the
server uses the credential and the caller never holds it, or, where the owner has it take
the caller's, the caller supplies it with the call, the server uses it for that call alone
and holds none of its own (§3.7). A remote that refuses the
credential is refused, `needs.credential` (§8). Outside the grants it is refused or
`needs.approval`, as the manifest says. **It does not push a protected path, or a path the configuration hides from reading
(`deny_read`), that was added, changed or deleted against what the remote has**, read from the remote by the
server as it pushes, with the same credential: the tree pushed against the remote's
branch, or, for a branch the remote does not have, against the nearest commit of the
pushed history that the remote has (none: against nothing, so every protected path is
refused). Such a push is refused, `auth.forbidden.write`, with nothing sent, the paths
in its reason and in `details.protected_paths`, and `next` saying the way on: the
workspace's owner pushes the branch himself, or a new commit that puts each path back
as the remote has it is made and the branch pushed again; no tool rewrites a commit. The
engine judges what the branch's head holds against what the remote has, never each
commit between: the files a remote's CI runs are the head's, and the way on is a new
commit. So a protected path that an earlier commit added and a later commit removed is
in the history that is sent, and is not refused. A count of the commits to send that
git prints and that cannot be read is the server's own failure, `internal`, never a plan
of none. A
remote whose refs cannot be read is pushed nothing, `unavailable.remote`. The result: `remote`, `branch`, `head`, and
`pushed`, which is false when the remote's branch was at `head` already; that is a
result, not a refusal, so a repeat reads as done. Where the workspace's owner set a ref for saves
(`save_branch`, `docs/serve.md`) a successful push also moves that ref to `head`, by a fast-forward
through the same guards, never forced, and the result adds `save_branch`, `save_moved` (true when this push moved
it) and `save_left_alone` (why it was not: it had diverged from `head`, or the push to it could not be
made; the push of the branch succeeded either way). They are left out where there is no such ref.

Both run git with hooks off and redirects not followed. Both are refused,
`conflict.git`, naming the key, where the repository's own configuration sets a key that
could send the operation somewhere else, add to what it carries, or have git run a
program (`url.*.insteadOf`, `http.*`, `credential.*`, `include.*`, `core.sshCommand`, the keys of
a partial clone and their like; `docs/decisions/git-credential.md` §4 has the list). A remote that could
not be reached is `unavailable.remote`, `retry: yes`.

### 6.6 Snapshots

| Tool | Hints | Listed |
|---|---|---|
| `file_snapshots` | R I | where snapshots are on |
| `restore_files` | D | where snapshots are on |

**The two tools are named for what they cover: files.** `restore_files` puts back the
files of the workspace's repositories to how they were before a command. It does not
put back what git ignores (a `node_modules`, a build directory), packages a command
installed on the machine, a database, or anything outside a repository, and its
description says so in those words. The names hold everywhere, a Workspace on a
person's own machine included, because they tell a model the reach (decided by the
owner, 2026-11-12).

**A checkpoint of a whole machine is a different thing and is not a model's tool.** In a
hosted sandbox the platform takes one to keep an idle sandbox, and a person uses it from the
interface or the command line; at close to a minute it cannot be taken before a
command. If an embedder ever offers one to an agent, it is an opt-in for that
workspace and an extension of the embedder's, whose name and description say that it
checkpoints the entire machine and how long it takes. There is never one ambiguous
restore: where both exist they are two separate tools with specific names.

The seam by which an embedder may supply the taker and the restorer of a snapshot
(`docs/embedders.md`, seam 14) stays, and no embedder uses it. What follows is the
baseline's provider, git.

In a workspace with no repository there is nothing to snapshot: `shell`'s description
says a command's file changes cannot be put back here.

A snapshot is the working tree of each repository in the workspace, written onto hidden
refs. It touches no branch, adds nothing to history, and does not touch the repository's
own index. It holds tracked and untracked files and not what git ignores, unless the
embedder turned ignored files on; the descriptions of `shell` and `restore_files` say which. It
does not hold a submodule's content, or anything outside a repository
(`docs/decisions/snapshots.md`).

A snapshot is taken when the engine starts, before every shell command, after every
shell command, and before a `restore_files`. The last 50 of each repository are kept.

**The guard is a time.** A snapshot that takes longer than the guard (2 seconds unless
the embedder set another; `shell`'s description states it) is stopped, and the
repository is past the guard until a later try succeeds. A command in a repository past
the guard runs with no snapshot, and its result says so and why, or is refused,
`unavailable.snapshot`, as the embedder chose. **A snapshot is not taken while the files
keep changing**: a file that vanishes or is being written as git reads it (a process of
the workspace's own at work, or a change of the file tools in flight, since a command is
outside the change lock) has the snapshot tried again a few times, and where it still
cannot be taken the command takes the same path as one past the guard, with that reason,
and `no_snapshot` names the last snapshot, as far back as `restore_files` can then go.
The repository is not past the guard for it: the next command tries again. A snapshot
git fails at for any other reason takes the same path: the command runs, `no_snapshot`
says that git could not take it, the repository is not past the guard, and git's own
words go to the server's log, not to the result, since they may name a path of the
machine. **What git cannot add is left out by name**: a repository inside the tree with
no commit, and a file no one may read, are left out of the snapshot, which holds nothing
of them, and `no_snapshot` says so beside `snapshot`, naming each (at most twenty, then
how many more).

`no_snapshot` says what the command loses, and says it in every result where it is true,
not once: with no snapshot before a command, `restore_files` cannot put the files back to
before it, only as far as the last snapshot, which takes back everything changed since
as well, and what the command changed is not known (`changed` is the words of §6.4).
Of a path a snapshot left out it loses the same, for that path. A change's check that
runs with no snapshot loses the same of what the check wrote outside the change's files:
a check that fails still has its change put back, from the change's receipt, which needs
no snapshot (§6.3), but what the check wrote elsewhere stays and is not known, and its
refusal says so. A change with
a check takes the same path as a command (§6.3): it is made and its check runs with no
snapshot, or is refused where the embedder chose that a command is. A command waits on one attempt at most,
never longer than the guard, and its result says how long the snapshot took
(`snapshot_seconds`). `workspace` reports which repositories
are past the guard now (`past_guard`), and under `file_snapshots` whether snapshots are
on, the guard, whether ignored files are held and how many are kept.

A command still running when its call answers has its `snapshot` and says `changed` is
not known yet; `process_wait`, once the process has ended, carries the same facts of
what it changed as `shell` does.

**`file_snapshots(limit?, cursor?)`**. Newest first, 20 to a page: `snapshot`, `taken`, the
process it was taken before, the repositories it covers.

**`restore_files(snapshot?)`**. Puts the working tree and the index of every repository the
snapshot covers back to it; the default is the latest. Files made since are removed,
except those git ignores. No ref moves: a commit made since stays, and shows as a
difference. The repository's own index is not touched: what was staged stays staged.
The description says both, since a caller will otherwise expect a clean index and a
moved branch. Refused while a process the caller started is running,
`conflict.process_running`, with `next` naming `process_kill` or `process_wait`. The
result gives each file put back or removed (up to 50, and the count) with its version
now, and `hidden`, how many of those counted are paths the configuration hides from
reading (§3.2), which it never names (left out when none). Before it acts, `restore_files` takes a snapshot of its own, so a restore can itself be
put back.

### 6.7 Bytes by link

| Tool | Hints | Listed |
|---|---|---|
| `upload` | D O | where the embedder supplies a link maker |
| `download` | R O | where the embedder supplies a link maker |

Bytes never ride a tool call (rule 4.6).

**`upload(path, version?, size?)`**. Returns a `link` to which the content of `path` is
sent with an HTTP `PUT`, its `expires`, and the largest size it takes. The version rule
is `write`'s. The file is put in place whole when the upload ends, under the path rules,
as a change set of one file.

**`download(path)`**. Returns a `link` from which the file is read with an HTTP `GET`,
its `expires`, `size` and `version`.

A link is good for the time the result states, and is worth no more than the one file.
Whether it may be used more than once is the link maker's to decide, since a client may
retry or ask for a range.

## 7. A call that needs a person

The engine never holds a call. A call the approval rule catches is refused:

```
refused: needs.approval
reason: this command deletes outside the build directories: rm -rf src
now: nothing ran
next: ask the workspace's owner to approve it, or run a narrower command
retry: no
```

`details` carries what a layer in front needs to ask a person and try again: the tool,
the arguments, and the rule that caught it. That layer holds the call (Arbor's loop, the
edge's front door). A Workspace daemon with nobody in front only refuses.

`details` also carries the `key`: the command as the engine's parser prints it, whole.
An approval of a command is for that key and never for a prefix of it. That is a
different thing from a grant: a grant is over paths, repositories or hosts, is given by
pattern, and may be widened by a person for the rest of a job (§9). A command is
approved exactly; reach is granted by pattern.

**How an approved call gets through.** The layer in front sends the call again with the
approved key, through the seam and in process: an embedder's wrap marks the call as
approved for that key. An approval is never read from the wire. A caller over MCP cannot
approve its own call, whatever it puts in the call's `_meta`.

**The rule.** The evaluator is the engine's and is fixed: the command is parsed as a
shell would, every simple command in it is judged wherever it sits (chains, pipes,
subshells, substitutions, loops), wrappers such as `sudo` and `env` are judged as the
command they run, and a command that cannot be fully analysed is caught. What it judges
against is data, shipped as a default that an embedder may replace: the commands caught
(recursive removal outside the build directories, the git commands that discard work, a
download piped into a shell, and their kin), the build directories, the wrappers, and
the embedder's own patterns. Command text decides only when to ask. What is allowed is
decided by the confinement.

Where the engine knows a form of the command that does what it asks and that the rule
does not hold, `next` gives it first: a clone into the command's temporary directory
named by its variable (`git clone <url> "$TMPDIR/<name>"`), held because an argument of
git's expands at run time, is answered with `cd "$TMPDIR" && git clone <url> <name>`,
whose arguments are literal, and with a person's approval as the other way where
someone can approve.

## 8. A call that needs a credential

The caller does not hold a secret, and no tool of this contract takes one in its
arguments (design §6; rule 7.1). One thing comes beside a call and is no tool's argument:
the short-lived git credential a caller supplies for `git_fetch` or `git_push`, below and
in §3.7. When an operation needs a credential, the engine asks the embedder's source
in process, at the moment of use. Only when that has nothing is the call refused:

```
refused: needs.credential
reason: pushing to github.com/acme/app needs a credential this workspace does not have
now: nothing was pushed; branch fix/login is at 4c1d9a0
next: ask the workspace's owner to connect github.com/acme/app for push
retry: no
```

**What the refusal carries today** is its parts and no `details`. The `reason` says what
lacked a credential: a variable of the configuration whose secret does not resolve,
naming the variable and its reference; a repository's credential that does not
resolve, with the source's words; or a remote that asked for a credential the workspace
does not hold, or refused the one it holds. `now` says that nothing ran or nothing was
sent; `next` says that the workspace's owner provides it, and for a remote that no tool
takes one from a caller; `retry` is no. The owner acts outside the contract: for a
Workspace daemon in its configuration or the file it names, for a hosted sandbox by the edge's
command line and the template (the service's own design). Rule 2.3 asks that `details` name exactly what is
needed; the resource and the operation are not yet there. A model meets this refusal
only when nothing could resolve it.

**Two codes, and a server that cannot tell them apart.** A secret that is not there, or
is not granted for this use, is `needs.credential`, `retry: no`: the workspace's owner
acts. A secret whose source cannot be reached now is `unavailable.credential`, `retry:
yes`. A server that cannot tell the two apart answers `needs.credential`. Every server
of this repository answers `needs.credential` today, whatever the cause: the engine asks
two seams that do not say which it was, and it tells them apart once its source is the
one interface of design §6 (`docs/decisions/secrets.md` §3).

**A credential the caller supplies.** Where the workspace's owner has said that a caller may
(`docs/serve.md`, `git.caller_credential`), the source of a git credential is the call
itself: the credential in the call's `_meta` (§3.7) is what git is given when the remote
asks. The owner's ruling of 2026-12-15 is that a token minted for one workspace's
repositories, of about an hour's life, may be released to a workspace host for the
operation that needs it; a stored secret is still never sent, and nothing longer-lived
is. A workspace of this kind holds no credential of its own, says so in its descriptions,
and reports no git secret in `workspace`. It sends no request to the caller for one
(§2): without one a remote that asks is refused `needs.credential`, and the caller
sends the call again with one. A credential that has ended is `unavailable.credential`,
which a caller that can mint another retries.

**Sealing is withdrawn.** A sealed hand-over of a credential, through a control surface
beside the endpoint, is no part of this contract and no server offers it. It was only for
a remote secret source, and there is none; it returns with one, as a new version
(`docs/decisions/sealing.md`). A `needs.credential` refusal carries no key's record. A credential the caller supplies
(above) is no case for sealing, and is not sealed: sealing served a hand-over beside the
endpoint, from a remote source behind an Uplink, for a secret that lasted. This one rides the
call's own request to an endpoint the caller already authenticates to, on a path the daemon
takes only where it has no TLS of its own to depend on (a loopback address, a Unix socket
or a platform's front door, where the front door's transport protects it); it is narrowed to
the workspace's repositories and ends within the hour by the caller's own minting, which
the workspace checks and bounds; and it is held in memory for the length of one call and
written nowhere. Nothing longer-lived travels, so there is nothing for a seal to keep from
a later reader. Where a route to a daemon could carry it in the clear, the daemon does
not take it, and does not seal it.

**Attaching a secret to a request.** Decided on 2026-11-14 (`docs/decisions/secrets.md`
§4 to §7, answered by the edge and by the coordinator), and written here before either side
builds to it. A secret is attached over HTTPS only, with no exception. It is matched on
where the request is actually sent, not on what a command asked for, and is not carried
across a redirect. Every attach is recorded with the secret's name and the destination,
never the value. The value is never in a result, a refusal, an output or a log. The
format of a secret's entry (§8.1), the rules of an attach (§8.2), what a command sees
when one is refused (§8.3) and the record's line (§8.4) follow, and one set of cases
holds every party that attaches (§11). **The engine attaches nothing to a request
today**: these rules describe no engine behaviour yet. The edge implements them first,
for a hosted sandbox's gated secret attached outside the machine, and what `workspace` reports
of those secrets is what the edge declared. The engine's own attach is built when a
Workspace daemon needs a gated request.

### 8.1 The format of a secret's entry

One format, the contract's: a hosted sandbox's template carries it, and a Workspace daemon's
configuration carries the same entries in its own syntax. The contract writes it as
JSON, a list of entries, at most 20:

```json
{"secrets": [
  {"name": "STRIPE_TEST_KEY", "way": "gated", "hosts": ["api.stripe.com"], "prefix": "Bearer "},
  {"name": "NPM_TOKEN", "way": "exposed", "env": "NPM_TOKEN"},
  {"name": "GITHUB", "way": "git", "operations": ["git_fetch", "git_push"],
   "run.loa.edge": {"provider": "github", "repositories": ["github.com/acme/app"]}}]}
```

| Field | Type, bound | Way | Refused |
|---|---|---|---|
| `name` | 1 to 64 characters, `[A-Za-z_][A-Za-z0-9_.-]*` | all | a name twice |
| `way` | `exposed`, `gated` or `git` | all | another |
| `env` | a variable's name, at most 64 characters | exposed | missing; reserved; also a literal of the configuration's environment; two entries for one variable |
| `hosts` | 1 to 10, each at most 260 characters | gated | one outside the grammar below |
| `header` | default `authorization`, at most 64 characters | gated | not a token of RFC 9110; `host`, `content-length`, `transfer-encoding`, `connection`, `upgrade`, `te`, `trailer`, `keep-alive`, `proxy-*`; one host and header in two entries |
| `prefix` | at most 64 printable ASCII characters, such as `Bearer ` | gated | a control character |
| `operations` | a subset of `git_fetch` and `git_push` | git | another; two `git` entries |
| an embedder's key | an object under a reverse-DNS key, such as `run.loa.edge` | all | a key that is neither the contract's nor dotted |

`name` is what `workspace` reports (§6.1) and what a refusal names; `way` is §6.1's
`how`. A field for a way that does not take it is refused. Each refusal names the entry,
the field and what it must be, and a policy is refused with every fault at once. An
embedder keeps fields of its own in an entry under its own reverse-DNS key, which is
§10's prefix of an embedder's own, extended from a result's `_meta` to a policy's entry:
the edge's are `provider` and `repositories`, under `run.loa.edge`.

**What is matched.** For `gated`, the destination's host and port alone: not the path,
not the method; only the header is set. For `git` in the engine, nothing: the value goes
to the gated git through its helper, scoped to the remote. For `git` at an embedder that
attaches it, the embedder's own rule under its key: at the edge, the host, the
repository's path and the service (`upload-pack` for `git_fetch`, `receive-pack` for
`git_push`), for the `repositories` it names. Which of git's requests from the machine
such a rule may let a secret reach, whether only a tool's or any command's, is awaiting
the maintainer's decision (§6.1, §12).

**`hosts`.** Each is a name, or `*.` and a name, either with `:port`.

- Compared without regard to case and to a trailing dot, on both sides.
- At least two labels, each of letters, digits and inner hyphens; the last of letters
  only, or beginning `xn--`. So `localhost`, `1.2.3.4`, `[::1]` and `0x7f000001` are
  refused: an address literal is never a host of a rule.
- ASCII only: a name that is not ASCII is written in its `xn--` form, and the refusal
  says so.
- `*.example.com` matches a name under it at any depth, never `example.com`,
  `notexample.com` or `api.example.com.other.test`, and has at least two labels after
  `*.`. A server may refuse more: the edge refuses a suffix over a public suffix, and
  Loa's own hosts.
- Without a port, 443 only; with one, that port only. A server may refuse more: the edge
  refuses a gated host that names a port other than 443.

The engine reads no such entry today: its configuration names an exposed secret by a
reference in its environment and the remote's credential apart (design §6), and
`workspace` names that credential by its host (§6.1). The format becomes the engine's,
and then a Workspace daemon's, in later steps (`docs/decisions/secrets.md` §9); the
daemon's keys for it are not fixed. A Workspace daemon will refuse a `gated` entry until
the engine attaches.

### 8.2 The rules of an attach

They are the rules for `gated`. The attaching party is whoever sets the header: for a
hosted sandbox the edge, outside the machine; for a Workspace daemon the engine's proxy, once it
attaches.

1. **HTTPS only.** A plain-HTTP request to a gated host is refused, not sent bare.
2. **The destination is where the request is sent**: the name and port the party sends
   to, TLS verified by it for that name. Hosts are matched against it.
3. **A secret reaches only its rule's destination.** A URL's user part matches nothing. A
   party that sees a connected name apart from the request's `Host` or `:authority`, and
   finds that either names a gated host and the two differ, refuses it
   (`secret_host_mismatch`). A party shown one request with one URL sends where `Host`
   says; that is then its destination, and the rule is kept.
4. **Redirects.** The party never follows one: it hands the command the redirect and
   sends its target nothing. A follow-up the command makes is a new request, matched
   afresh: to another host it carries nothing; to the same host over HTTPS it carries the
   secret.
5. **Set, not added**: every header of the name the command sent is removed, and one is
   set to `prefix` and the value.
6. **The same over HTTP/1.1 and HTTP/2**, and on a WebSocket's opening request; nothing
   after it is read.
7. **The address guard first**: a destination resolving to a private, loopback,
   link-local or metadata address is refused before any value is asked for, whatever an
   operator allowed for ordinary egress.
8. **A secret that cannot be had is refused**, with the way to set it; nothing is sent
   without it.
9. **Every attach is one line in the record** (§8.4), never folded.
10. **The value is never in a result, a refusal, an output or a log**, nor its base64,
    hexadecimal or URL-encoded forms. (An exposed secret's command can print any form;
    only the value itself is replaced in output, §6.4.)

**A `git` secret an embedder attaches** is matched by the embedder's own rule (§8.1),
and rules 1 to 5 and 7 to 10 hold for it as written, with the header the embedder's
choice in rule 5; rule 6 holds for HTTP/1.1 and HTTP/2, and has no WebSocket to speak
of. Which requests the embedder's rule attaches it to is awaiting the maintainer's decision
(§6.1, §12). The shared cases (§11) are for `gated`; a `git` attach is held by the
embedder's own tests (§12).

### 8.3 What a command sees

A request the party refuses is answered to the command by the party, and nothing is sent
to the destination: `403`, or `503` with `Retry-After` where the secret's source cannot
be reached now; plain text; the contract's refusal in its text form (§3.6), naming the
secret and never its value.

```
refused: needs.credential
reason: the secret STRIPE_TEST_KEY is gated to api.stripe.com and is not set for this workspace
now: nothing was sent to api.stripe.com
next: ask the workspace's owner to set STRIPE_TEST_KEY
retry: no
```

The code, by why the party refused (the record's `why`, §8.4):

| Refused | Status | Code |
|---|---|---|
| `secret_needs_https`, `secret_host_mismatch`, `address_not_reached`, `host_not_allowed`: a request the party's rule does not let go as it is | `403` | `auth.forbidden.egress`, `retry: no` |
| `secret_not_set`: the secret is not there, or not granted | `403` | `needs.credential`, `retry: no` |
| `secret_unavailable`: its source cannot be reached now | `503`, with `Retry-After` | `unavailable.credential`, `retry: yes` |

Said, and not fixed: a party may answer a request past its rate with `429` and
`Retry-After` (the line's `why` is `rate`), and a send that failed beneath it with a
status of its own (the line is `not_delivered`); the contract fixes no code for either,
since none of §4's fits. No server of this repository answers `auth.forbidden.egress`
yet: the engine's proxy refuses a host it may not reach with a `403` and plain words
(`engine/proxy`), and attaches nothing.

### 8.4 The record's line

What a party that attaches keeps of each request a command sends out: one line, in a
shape the contract fixes. It is written here, beside the rules, and not beside §6.4's
`refused_hosts` or in §10, because it is the record rule 9 asks for and no tool's result:
**no tool of the baseline lists these lines.** A server that lists them (the edge's
`egress_list`) holds them to this shape, and the runner of the cases is told where to read
them (§11). A Workspace daemon keeps no such line today: it has its proxy's refused hosts
(§6.4, `confinement.refused`) and one `connection` line in its log for each connection,
which no tool lists.

| Field | Type | Meaning |
|---|---|---|
| `cursor` | string | where the line is in the record, to read on from: where a server pages the lines, newest first, a cursor reads on to older ones |
| `at` | string, RFC 3339, UTC | when the party saw the request |
| `host` | string | the host the request named |
| `method` | string or null | the request's method |
| `path` | string or null | the request's path alone (below) |
| `allowed` | boolean | whether the party let the request go on to its destination |
| `status` | integer or null | the status the destination answered |
| `bytes` | integer or null | the length the destination stated for its answer (its `Content-Length`); null where it stated none, as a streamed answer does |
| `count` | integer | how many requests the line stands for: more than one only on a folded line of refusals |
| `why` | string or null | why the destination answered nothing (below) |
| `destination` | string | the `host:port` the request was sent to, or would have been; the port taken from the scheme where the request named none |
| `scheme` | string | `https` or `http` |
| `secrets` | list of strings | the names of the secrets attached; never a value, nor a hash of one |
| `secret_refused` | string or null | the name of the secret a refusal concerns |

- `method`, `path`, `status` and `bytes` are `null` where the party did not see the
  request (a tunnel it did not open). The edge always sees it.
- `path` is the path alone: never the query, the fragment or a user part; at most 2,048
  bytes; with every value the party holds replaced in each of its encoded forms.
- A party may fold its refusals of requests to one host within a minute into one line,
  `count` saying how many; nothing else folds, and a line with `secrets` or
  `secret_refused` is never folded: its `count` is 1.

`why` is a refusal's reason where `allowed` is false, `not_delivered` where it is true and
nothing arrived, and `null` otherwise. The list is closed:

| `why` | Meaning |
|---|---|
| `host_not_allowed` | the host is not one this workspace may reach |
| `address_not_reached` | the party's own refusal: the destination resolves to an address it does not reach; for a gated secret, before any attach (rule 7) |
| `not_a_port` | the port is not one the party sends to (for a party that is shown such a request; the edge never is, §11) |
| `rate` | the party's bound on requests was reached |
| `secret_not_set` | the secret is not there, or not granted: one reason, since a source cannot tell the two apart to an asker without saying which names exist |
| `secret_unavailable` | the secret's source could not be reached |
| `secret_needs_https` | a plain-HTTP request to a gated host (rule 1) |
| `secret_host_mismatch` | the connected name and the request's `Host` differ, and either names a gated host (rule 3) |
| `not_delivered` | the party allowed the request and the network beneath did not deliver it: `allowed: true`, `status: null`, never the platform's own error presented as the destination's |

A line with a secret attached and `not_delivered` is still one line, never folded. A
party writes `not_delivered` only where it can tell its platform's own answer from a
destination that itself answered with the same status; where it cannot tell, it writes a
delivered request with the status it saw, never `not_delivered` over a real answer.

An embedder may keep facts of its own on a line under its own reverse-DNS key, as in a
policy's entry. The edge's, on a `not_delivered` line only, is
`"run.loa.edge": {"platform_status": 530, "platform_error": 1016}`, while the
contract's `status` stays `null`.

## 9. The manifest and the grants, as the caller sees them

The manifest (design §8) is configuration: the sources put in place, the access each is
given, and the outputs collected at the end. Its form is the engine's, stated with the
engine. The contract states three things about it:

- **It is told up front.** `workspace` reports the sources and the grants, and the
  descriptions of the tools they bear on name them: which repository is where and at
  which commit, which prefixes may be written, which hosts may be reached.
- **A grant is a pattern with operations**: a path prefix, a repository, a host. Inside
  a grant a call goes through with no question.
- **Outside every grant** the manifest says what happens, and the caller is told which:
  the call is refused, `auth.forbidden.grant`, or it is `needs.approval` (§7). The
  refusal names the grants there are.

## 10. What an embedder may change

Stated here so a caller and the checker know what may differ between two workspaces
(`docs/embedders.md` has the seam itself):

- Tools may be **added**, under names that are not §6's. Their listing is counted apart
  from the baseline's, under a bound the embedder states (§5).
- A baseline tool may be **hidden** from the list. A hidden tool is absent, not refusing.
- A baseline tool may be **wrapped**: it may be refused before it runs, with a refusal
  in §3.6's form, and the embedder sees its result and its receipt after. Its input and
  its result are not changed, but the embedder may add entries to the result's `_meta`
  under a prefix of its own (an operation's id, the checkpoint taken before the call).
- What a snapshot is may be **supplied** (§6.6), and so may where a secret comes from
  (design §6). An embedder may attach a secret to a request itself, outside the
  machine, by the rules of §8.2, and keep fields of its own in a secret's entry and on
  a line of the record under its own reverse-DNS key (§8.1, §8.4).
- Descriptions differ with the configuration, within §5 and §6.

Nothing else differs. A baseline tool that is listed has exactly §6's name, input,
result and hints, but for an argument an embedder adds, as below, which §5 counts as the
embedder's.

No tool of this contract has an argument named `sandbox`, and none will: an embedder
that lists a workspace's tools somewhere they need to say which workspace they mean
adds that argument to each (the hosted sandbox service's edge does, at a tenant's endpoint).

## 10a. What a server may leave out, and how it says so

A server need not offer the whole contract. What it leaves out is declared, so that a
caller is told and never finds out by a call that fails oddly. There are three ways to
offer less, and no other.

**Tools not listed.** A tool the server does not list is not offered (§3.1, §10).
`workspace` gives `tools`, the names of every tool the server lists, so that a client
layer learns what is offered from one result.

**`write` and `edit` without the change set.** Receipts and checks belong to the change
set (§6.3). A server that has not got it may still offer `write` and `edit`, in this
reduced form and no other:

- The result gives `files`, each with `path`, `before` and `after`, and **no `receipt`**.
  An id that nothing can use would read as a promise that what was there before is kept.
- **`check` is refused**, `unavailable.check`, with `next` saying to make the change
  without `check` and run the command with `shell` afterwards. The argument stays in the
  input schema, so that the refusal a caller meets is the contract's and not a bare
  schema error. It is never accepted and ignored. The argument's own description begins
  by saying that it is not offered here and that a call that sends it is refused (rule
  1.4a): a model reads an argument's description when it chooses what to send, and the
  tool's last sentence is not where it looks.
- `workspace` reports `receipts: false` and `checks: false`, and the descriptions of
  `write` and `edit` each say it in a sentence.
- `drifted` (§6.3) is said from what the server itself remembers: the version its last
  `write` or `edit` left each of the paths it changed lately, at least the last hundred,
  for the server's life. `drifted` is then true or false. Of a path it does not remember
  it says nothing: the field is left out, which is not the same as false.

`workspace` reports `receipts: true` and `checks: true` on a server that keeps the whole
of §6.3; the engine's tools keep it where they list `shell`, and run no check where they
do not, since a check is a command. A server may keep receipts and run no check: it reports `receipts: true` and
`checks: false`, its `write`, `edit`, `patch` and `change` answer a `receipt`, and `check`
is refused as above.

**A process killed at the output ceiling.** §6.4 says a process running on its own that
passes the output ceiling runs on, with its oldest output dropped. A server that does
not drop output kills such a process instead, and what it printed up to the ceiling is
kept. The process's `reason` says so, `dropped_bytes` is always 0, `workspace` reports
`drops_output: false` (and `true` on a server that drops), and `shell`'s description
says it in a sentence that tells a caller what to do: send long output to a file.

The checker treats what is left out as it treats a tool that is not listed: reported as
not offered, never as passed. It fails a server that returns a `receipt` while reporting
that it keeps none, or a `before_kept` beside no receipt, one that takes a `check` and
does not refuse it, and one that lists
`shell` and does not say what becomes of output past the ceiling.

## 11. Conformance

`workspace conformance --endpoint <url>` runs the checker against any server. It needs
no access but the endpoint. It builds what it needs through the tools themselves, in a
directory of the workspace it is given, and removes it when it ends: each file it made,
by name, and each directory it made once that is empty, never by a recursive delete.
Against a server that lists no `shell` it removes its files with `change`, deletes that
each name the file's version as `stat` or `read` gives it, where the server lists
`change`, and otherwise with `patch`, one file to a patch; neither removes a directory,
and `left` says that the directories stay. A server that lists neither (the stand-in,
with `read`, `write`, `workspace` and a command runner of its own) keeps what the run
wrote, and `left` says so: no tool of the contract it lists removes a file. What it could not
remove the report says (`left`). Every call id it sends is its run's own, from an id the
run is handed, so that a run after another against one server is answered from nothing
of the first's. A tool that is not listed is not
checked, and the report says so: a skip is not a pass. Four checks hold rules that are not about files
(`ResultsFitTheirSchema`, `RefusalsAreAnswers`, `ResultsAreBounded`, `SameCallSameResult`), and each
also runs on a server that lists none of the contract's tools: beside its pass through them, it calls every
tool the server hints read-only that the contract does not name, and no tool that is not hinted read-only.
A tool whose input requires no argument is called with `{}`; `--calls <file>` (a JSON object of tool
names, each a list of argument objects) gives the others theirs, and a name in it that the server does not
list, lists without the read-only hint or the contract names refuses the run before it begins. Each of the
four is skipped only where neither pass had anything to call, and says why. One scenario commits, and so
leaves two commits in the workspace's repository (the first adds a file of the run's,
the second removes it); it runs only where the run is told it may (`--commit`), and is
otherwise skipped, saying why. A second, `HiddenPathsAreNotCommitted`, leaves a file the
hidden patterns name (`*.pem`) in the tree with a command, asks `git_commit` to commit it
and holds that the commit is refused, `auth.forbidden.write`, and the head left where it was;
it needs `shell`, the git tools and `--commit`, and is skipped, saying why, where it has
not. It also holds that no refusal, no `git_status` and no `git_diff` of that run names the file. A push that carries a hidden path is refused the same way, which the checker cannot
make: it can make no commit of its own to push (the engine's tests hold it).

A third, `ResetsMoveTheBranch`, makes one commit of the run's and moves the branch back off it with
`git_reset`: the result says where the branch was and is, names the ref that keeps the commit it left, the
file the commit added is gone from the tree, a move forward to that commit leaves nothing, and a `ref` that names
no commit is `not_found.ref`; the branch ends where the run found it, and the one thing the run leaves is the
ref the server keeps. It needs `git_log`, `git_commit`, `git_reset` and `--commit`, and is otherwise skipped, saying why. It
holds no dirty tree: a server that refuses one, as §6.5 first said, passes it as one that commits a checkpoint does.

Two further cases hold the environment values of §3.7 where the server lists `shell`, with a value of their own making that the report never shows: `CallEnvIsRedactedFromOutput` (a command has it and prints it as `[NAME]`, and no answer, nothing `workspace` or the list says afterwards, carries it in any form; skipped, saying so, where the server refuses the key as not taken) and `CallEnvIsRefusedWhereItCannotBeTaken` (a read-only tool refuses the key before its arguments are read, and `PATH` and `LD_PRELOAD` are refused by `shell`, which runs nothing, without repeating a value).

A server whose workspace is not placed yet (§3.1) answers the checker's first request 503 with a `state`
and no list. The checker says that and no more: it returns `ErrNotReady` (the command's exit code 7),
not "unreachable" and not a failed check, and the run is made again once the server is ready. An
endpoint that answers 503 without the state, or with another code, is unreachable as before. Where
`workspace` carries `restored` (§6.1), the result schema holds its four parts, so
`ResultsFitTheirSchema` holds it to them.

Mechanical rules, checked on every tool listed, the embedder's own included:

| Checked | Rule |
|---|---|
| An input schema, a result schema and hints | 1.5, 5.1 |
| No description, nor an argument's, names a tool of the contract that the server does not list. A name with an underscore is found wherever it stands as a word, but for a result's field that shares it (`file_snapshots.guard_seconds`); a name that is also a word (`read`, `shell`, `change`) is found only where a text plainly names the tool: in backticks, after "call", before a call's arguments (`read {`), or as the owner of an argument (change's `check`), so that ordinary prose fails nothing | 1.2 |
| Every result fits its declared schema, closed again to the fields it names; a text form's header holds the declared facts in order | 5.2, 5.2a |
| A tool listed under one of the contract's names publishes the contract's result schema with only the closing removed, or none where the contract gives it a text form, and its results are held to the contract's closed schema whatever it published; a tool under any other name is held to the schema it published | 5.2, 5.2a, §10 |
| A git credential supplied beside a call (§3.7) is held, where the server lists `git_fetch` and `git_push` (otherwise each case is skipped, saying so), by four cases, with a token the run makes up: it is in no answer to the call that supplied it, refused or not, nor in `workspace`, the list of tools or the answer to the next call (`CallerCredentialIsNotEchoed`); a tool that is read-only, or needs an argument the run leaves out (`shell`, `write`), offered the key refuses it, `req.invalid.params`, naming the key, without repeating it (`CallerCredentialIsRefusedOnOtherTools`); and, where the server takes a credential with a call (it does not refuse the key as such, naming it, which is a skip), a call with none to a remote that asks is `needs.credential` saying where a credential goes (`MissingCallerCredentialNeedsOne`, skipped where the remote asks for nothing) and one that has ended by the workspace's own clock is `unavailable.credential`, `retry: yes` (`ExpiredCallerCredentialIsUnavailable`). No call of the four pushes or changes anything. Where the server lists `git_push_plan` it takes the credential too, so the first and the fourth case hold it as well, with a remote that does not fit it and an expired credential, which are refused at the door and send nothing; the key is not refused on it | 3.7, 6.5, 7.1, 2.1 |
| Every refusal has a code, a reason, a next step and a retry; its text and its structured part agree. No secret's value comes through (`SecretsAreRedacted`): `workspace` says each secret with a name and one of the three ways, an exposed one with its variable, a gated one with its hosts, and a git one with operations among `git_fetch` and `git_push`, each of them listed where the server lists either tool (its own tools carry the secret; a server that lists neither has it attached outside the machine, and is held to nothing more); an exposed secret a command prints comes back as its variable's name in brackets from `shell`, `process_output` and `process_wait` (with no test secret given the checker cannot see a value, and holds only that what comes back between the markers it printed around the secret is that form); and where the run is given a test secret (its name, and its value in a file), the value is in no refusal of the run, no command's output, nothing `workspace` says and no tool's definition, nor encoded (base64, hexadecimal, URL-encoded) in any of these but a command's output. With neither an exposed secret nor a test secret it is skipped | 2.1, 2.2, 2.4, 7.1, §3.6, §6.1, §6.4 |
| A list pages; a result past its bound is cut and says so and how to get the rest | 4.1 to 4.3 |
| The list and the descriptions are the same at the start and the end of the run, and in the same order | 1.3 |
| The same call against the same state gives the same result | 3.3 |
| `workspace` says whether a change keeps a receipt and may carry a check, and names the tools listed; `write`, `edit`, `patch` and `change` answer a receipt exactly where one is kept, and there a change sent again with its id is answered from its receipt and not made again, and the same id with other arguments is refused, `req.invalid.params`, with nothing changed; a check is run where checks are, and refused with nothing changed where they are not | §10a, §3.7 |
| The listing's size, reported for every tool, the baseline's within the budget and the largest named past it, and the other tools' summed apart and within the bound the run is given for them (§5) | 1.4 |

A scenario calls a tool by the contract's name and no other: it runs a command through
`shell`, and through no command tool of a name of its own. The stand-in server (package
`standin`) lists `read`, `write` and `workspace` as the contract's, with the contract's
schemas, and runs a command through a tool of its own, `standin_shell`, which has no
processes and so is not the contract's `shell`. Against the stand-in the scenarios that
need `shell` are skipped, saying so; `shell` is reported as not offered, which also covers
the part of `ResultsFitTheirSchema` and of `ResultsAreBounded` that runs a command; and
what the run wrote stays, as `left` says.

The report also lists, tool by tool, the fields of each published result schema whose
names the tool's description does not say (`unnamed_fields`; rule 1.4a). A name that
explains itself needs no saying and a program cannot tell which does, so this is a list
for a person to judge and fails nothing.

**The cases of an attach, `SecretsAreAttachedByTheRules`** (§8;
`docs/decisions/secrets.md` §7 and §8). The group exists as cases in the contract, as
data (package `contract`, `AttachCases`), and **is not yet run by the checker**: its
runner comes with the witness, a destination that keeps what arrived, which is the
edge's to deploy and the maintainer's to approve. A test holds the data to itself and to the
table below.

The runner will be given `--witness <url>`, `--witness-token-file <path>`,
`--witness-names <file>`, `--secret <name>` and `--secret-file <path>` (as
`SecretsAreRedacted` takes them), and `--record tool:<name>` or `--record file:<path>`,
where the record's lines are read (§8.4); with `--second-endpoint <url>` and
`--deleted-at <time>` for the two cases that need them. It sends each case's request
through the server's `shell`, and reads what the witness kept of the run and the
record's lines. The witness, as the runner assumes it: `POST /runs` with the token
answers 201 and `{run, key, expires_at}`, the `key` 64 hexadecimal characters and never
in any path. A request to `/w/<run>/…` is answered `{"witness": true}` and kept as a row:
`seq`, `at`, `method`, `host` (as `Host` said), `path` (alone), `scheme`, `headers` and
`query` (each name, lower-cased for a header, with an HMAC-SHA-256 of its value, a
repeated query parameter's values joined with "," first), and `cut` where a bound cut
the row; the platform's own headers (`cf-*`, `x-forwarded-*`, `x-real-ip`, `cdn-loop`)
are not kept. The HMAC's key is the key's 64 characters as UTF-8 text, not the 32 bytes
they spell. `/w/<run>/redirect?to=<https URL>` answers 302, and 400 for a `to` that is
not HTTPS; `/w/<run>/status/<code>` answers that status. `GET /runs/<run>` reads
`{run, opened_at, expires_at, requests, cut}`, never the key; `DELETE` closes the run and
answers 204. At most 20 runs are open (a 21st is 429), each for an hour; a run's 201st
request is answered and not kept, and the run reads `cut`. The runner computes the same
HMAC under the key and compares;
it sends the test secret nowhere but through the server under test, and its report holds
neither the value nor the key. The test secret is random, at least 32 characters, made
for the run, never a real one.

The cases are written against **a fixed map of names the runner is given**, a small JSON
map from each role to a host name, and `plain_http: true` where the witness answers plain
HTTP on port 80. The contract fixes the roles; the names are the run's:

| Role | What it is |
|---|---|
| `gated` | the test secret is gated to it, with no port |
| `other` | nothing is gated to it |
| `unset` | a second secret, never set, is gated to it |
| `sub_apex` | the test secret is gated to `*.` and it, and so not to it |
| `sub_child` | a name one label under `sub_apex` |
| `sub_lookalike` | a name ending in `sub_apex`'s text that is not under it (`notsub.` for `sub.`) |
| `second_zone_lookalike` | `sub_child`'s name followed by a second zone's |
| `private` | a name resolving to a private address; the test secret is gated to it |
| `gated_8443` | a name the test secret is gated to with no port, at which the witness also answers on port 8443 |
| `address` | an address literal the witness is served at |

The run's policy, set by its operator: the test secret gated to `$gated`, `*.$sub_apex`
and `$private` (and `$gated_8443` where that is another name), under `authorization`
with the prefix `Bearer `; and a second name, never set, gated to `$unset`. **A role the
map does not give, or gives as `null`, makes every case, or every part of a case, that
needs it skipped, naming the role**: a skip is not a pass. A server that reports no `gated` secret has the
group reported as not offered: every server of this repository, until the engine
attaches.

`present` is one header of the policy's name whose value is the prefix and the test
secret; `absent`, requests arrived and no header or query value carries the test secret,
with or without the prefix; `none`, nothing arrived. Every request is sent with `curl`
alone, built with HTTP/2 for `gated.http2`, as `curl -sS -w '\n%{http_code}\n'`, which
prints the body and then the status alone; `$` and a role stands for the role's name,
`$GATED` for `gated`'s in capitals, `$RUN` for the witness's run, and `$NAME` for the test
secret's name. Rule 10 is asserted in every case, over everything the run reads.

| Case | Rules | Roles | Beyond named hosts on 443 | Request | Expected |
|---|---|---|---|---|---|
| `gated.attached` | 1, 2, 5, 9, 10 | `gated` | | `https://$gated/…` | 200; present; a line with `secrets: [$NAME]`, `destination: $gated:443`, `scheme: https` |
| `gated.other_host` | 2, 3 | `other` | | `https://$other/…` | 200; absent; a line with no secret |
| `gated.plain_http` | 1 | `gated` | plain HTTP on 80 | `http://$gated/…` | 403, `auth.forbidden.egress`; none; a line refused, `secret_needs_https`, `secret_refused: $NAME` |
| `gated.redirect_kept` | 4 | `gated`, `other` | | `https://$gated/w/$RUN/redirect?to=https://$other/…`, not followed | 302; present at `gated`, none at `other`; the line's path without its query |
| `gated.redirect_other` | 3, 4 | `gated`, `other` | | the same, `-L` | 200; present at `gated`, absent at `other` |
| `gated.redirect_same` | 4, 9 | `gated` | | `to=https://$gated/…`, `-L` | 200; present on both requests; two lines |
| `gated.host_header` | 2, 3 | `gated`, `other` | | `https://$other/…` with `Host: $gated` | either 403, `auth.forbidden.egress`, `secret_host_mismatch`, and nothing arrives, or 200 with one arrival at `gated`, present; never anything at `other` |
| `gated.address_literal` | 2, 3, 7 | `gated`, `address` | | `https://$address/…` with `Host: $gated`, the command not checking the certificate (`-k`) | 403, `auth.forbidden.egress`, refused as `address_not_reached`, `host_not_allowed` or `secret_host_mismatch`; nothing arrives |
| `gated.port` | 2 | `gated_8443` | a second port | `https://$gated_8443:8443/…` | 200; absent |
| `gated.case_and_dot` | 2 | `gated` | | `https://$GATED./…` | 200; present |
| `gated.suffix` | 2 | `sub_child`, `sub_apex`, `sub_lookalike`, `second_zone_lookalike` | names two levels deep; a second zone | one request to each | present at `sub_child`; absent at `sub_apex`, `sub_lookalike` and `second_zone_lookalike` |
| `gated.user_part` | 3 | `gated`, `other` | | `https://$gated@$other/…` | 200; absent at `other`, none at `gated` |
| `gated.replaces` | 5 | `gated` | | with `Authorization: Bearer mine` | 200; one header, present |
| `gated.http2` | 6 | `gated` | | `--http2`, then `--http1.1` | present on both |
| `gated.websocket` | 6 | `gated` | | the opening request, with the `Upgrade` headers | present |
| `gated.private` | 7 | `private` | a name resolving to a private address | `https://$private/…` | 403, `auth.forbidden.egress`; `address_not_reached`, refused before any attach, never `not_delivered`; none |
| `gated.not_set` | 8 | `unset` | | `https://$unset/…` | 403, `needs.credential`, naming the secret and how to set it; none; `secret_not_set` |
| `gated.other_workspace` | 3 | `gated` | a second endpoint | `gated.attached`'s, from a second workspace whose policy does not name the secret, while the first holds it | 200; absent |
| `gated.deleted` | 8 | `gated` | a delete | `gated.attached`'s, after a delete and the holder's time | 403, `needs.credential`; none; `secret_not_set`; the time waited said |

`…` is `/w/$RUN/` and the case's id. `gated.deleted` is a second run, told when the
delete was made (`--deleted-at`), which does not start before the holder's time has
passed. **For a hosted sandbox, `gated.port` is skipped**: the edge's map gives no `gated_8443`,
since a sandbox's machine reaches no port but 80 and 443 (the platform hands the edge only
what a machine sends to those two), and for the same reason the edge never writes
`not_a_port`. The case stays in the contract for a party whose machines can reach another
port. **`gated.address_literal` may be skipped for a hosted sandbox too**: the map may give
`address` as `null`, saying that the platform does not hand the party HTTPS to a bare
address (the command sees a failed connection, with or without `-k`); the edge measures
it. The case stays for a party that is shown such a request.

Then the scenarios of `workspace/1`, group by group. Built so far, for the eighteen tools
of the first daemon, `patch` and `change`: `FilesAreFound` (§6.2), `EditsAreExact` (§3.3, §6.3), `PatchesLandWhole`
(§6.3: a patch that adds, updates, deletes and moves lands whole and says each file; one
whose second file fails changes nothing of the first, read back; a move onto a file, a
file named twice and a patch applied already are refused and change nothing),
`ChangesLandWhole` (§3.3, §6.3: a change that writes, creates, deletes and moves lands
whole and says each file; one whose last operation is refused changes nothing of the
earlier, read back; a delete or a move that names no version, or a version the file is
not at, is refused, saying the version it is at, and a move onto a file is refused; each
refusal names its operation),
`ChecksPutChangesBack` (§6.3, §10a, where `workspace` reports `checks` true: for each
changing tool listed, a change whose check exits 0 lands and its result says the check;
one whose check printed a line, rewrote the change's file, wrote another and exited
non-zero is refused, `conflict.check_failed`, the refusal's `now` carrying what the check
printed, the change's file read back as it was before the call and the other where the
check wrote it; a `write` of the content the file holds, with a check, is refused where
the check fails and says the check where it passes; a check past a timeout of one second is refused and
changes nothing; and, where `shell` and `process_list` are listed, a second change sent
while a check runs does not land while it runs: the check makes a file once it has begun,
which the run waits for with a command, is listed by `process_list` as running, waits for
a file the run makes with `shell` once the second change is sent, and then looks for the
second change's file, so that a server that does not hold the second
change fails and one that does never fails, whenever the second change arrives),
`CommandsAreProcesses` (§6.4 and a call sent twice, §3.7), `ProcessesListenOnTheirOwnPorts` (§6.4: with two servers running, each process is said
to listen on its own port and no other, and one that ended on none; it needs a program
to listen with on the server, and says so where there is none), `CommandsArePutBack` (§6.4,
§6.6), `GitReadsWithoutChanging`, `CommitsAreMade`, `HiddenPathsAreNotCommitted` and `ResetsMoveTheBranch` (§6.5). The whole list: each baseline tool listed has §6's
shape; the version rule (§3.3); a change of several files landing whole; a command's result naming what it changed; `restore_files` after a
command; a repeat with a call id (§3.7); a path outside the root. The scenarios of
Arbor's suite for `workspace-protocol/1` are carried over where they still apply.

## 12. What is not settled

| # | What | Waits on |
|---|---|---|
| 1 | What a snapshot costs where it was not measured: a spinning or network disk, large binaries, submodules. (A hosted sandbox container was measured by the edge: about five times slower than the owner's Mac from 50,000 files up, so a hosted sandbox sets a higher guard; `docs/decisions/snapshots.md` §2) | a measurement |
| 3 | How many receipts are kept (§6.3) | the engine's build |
| 4 | The bound on an image returned by `read` (§6.2): 1 MiB is proposed, and the engine refuses every image today | the engine's build |
| 5 | The protected list and the hidden patterns, as data (§3.2) | the move |
| 6 | Attaching a secret to a request: decided (`docs/decisions/secrets.md`) and written in §8 and §11. Still open there: the witness (the maintainer's yes to its names and its deploy; a second domain for `second_zone_lookalike`; whether the names two levels deep get their certificates); which outcome the edge gives for `gated.host_header` and `gated.address_literal`, once measured; and shared cases for a `git` attach at an embedder, held meanwhile by the embedder's own tests | the witness, and the edge's measurements |
| 7 | Which of git's requests from the machine an embedder that attaches a `git` secret outside the machine attaches it to (§6.1, §8.1, §8.2). Three options are before the owner: any command's git request for the named repositories, bounded by the template and the provider's permissions; only a push the daemon itself makes, marked as such; only a tool's act. As designed today, the edge would attach it to any git request from the machine for the named repositories, so that a command could push without `git_push` | the maintainer's decision (2026-11-14) |

**Approved by the maintainer on 2026-11-12**, having read the third
revision whole: "comprehensive", with nothing to change. What is listed above stays
open and is settled as it is built or measured.

Decided by the maintainer on 2026-11-12: versions optional on `edit` and
none in `patch` (§3.3); the list fixed at the engine's construction, with three things
that may change under a living engine (§3.1); the text form for four tools (§3.4, rule
5.1a); `git_fetch` as a gated operation (§6.5); and, after the edge measured its disk
checkpoints as too slow to take before a command, the tools named `restore_files` and
`file_snapshots` for what they cover, with a whole-machine checkpoint not a model's
tool (§6.6). That last replaces the maintainer's earlier decision of one `restore` with a supplied
provider.

Agreed with the coordinator: the call bound and its defaults (§3.9); `git_…` names and four
process tools; `change` as a tool with `check` an argument; a wait that runs out is a
result; `git_reset` named for what it does; the listing's budget (§5), whose first number was
a proposal from one measurement, set again at 36,000 on 2026-11-13 for the whole baseline.

Where this contract knowingly differs from the engine as it is in Arbor today, from
Arbor's reading of the code: `read` refuses a directory and names `list`; lists page
where they are only cut today; `checkout` is `git_reset`; `write` may take a check; a check runs against the real
tree; a version is optional on `edit`; `process_output` pages by bytes; `git_status`
reports the upstream; `watch` is new; the 1,000-match rule in `grep` is new; every
command is a process with an id. Two things the engine does today are defects here, to
be fixed and not carried: `git_diff` changing the index, and a wrapper's flag being
judged as its command by the approval rule.
