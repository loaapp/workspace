# The tool layer over the engine: the gap, and the order that closes it

**A plan, written 2026-11-12: the
eighteen tools of the first daemon, each a definition as data and a handler over the
engine. The two questions of §5, which change what a caller sees, were decided the same
day as recommended; the contract says the result in its §10a. Built so far: rows 1 to 5 of
§6: the eighteen tools of the first daemon. Row 6, the descriptions against the budget,
remains. Row 3 also brought the stand-in and the checker to the contract's shapes for `read`
and `write` (`lines`, `files`), gave the stand-in a `workspace`, and added the check
`ChangesSayWhatIsKept`.**

The engine today answers each operation with a reply shaped for Arbor's module: a text
for the agent, a fact, and what Arbor's record takes. The contract (`docs/workspace-1.md`)
asks for something else of every tool: a declared, structured result; versions said in
the call; bounds, cuts and cursors; and a refusal with what is true now and the call
that works next. This page measures the distance, tool by tool, and cuts the work into
pull requests that each stand.

## 1. Where the code goes

| Package | What it holds |
|---|---|
| `contract/` | `workspace/1` as data: the tools' names, input and result schemas, hints, the codes, the bounds as numbers, the header order of the four text-form tools. No handler, no engine |
| `toolset/` | the handlers: built from an engine and a configuration, it answers a `tool.Registry` whose list and descriptions are computed once. A daemon mounts the MCP binding over it; Arbor calls it in process |
| `tool/` | as now: the registry and the checks every call passes. It gains the text form's declaration on a definition |
| `mcp/` | as now, plus the text form: for a tool that declares one, text only, a header and `---` (contract §3.4) |
| `engine/` | gains typed operations beside `Do`, which stays as it is for Arbor until Arbor moves onto the tool layer. Nothing is taken from the face `v0.3.0` ships |

The engine's typed operations are additions: `Do`, `Method` and the replies Arbor reads
do not change, so the commit Arbor builds its bump against stays good.

## 2. Rules that cut across the tools

**Versions.** The contract's version is the first 12 hexadecimal characters of the
SHA-256 of the content, and `absent` for a path that is not there. The engine's hash is
`sha256:` and all 64. The file operations take what the caller was shown (`Shown`) and
hold a write to it, which is the same rule under another name. The tool layer converts:
a version named in a call is matched against the first 12 characters of the file's
hash, and every result carries the 12. The file operations gain a way to be asked by
version, so that the comparison is made once, where the file is read.

**Refusals.** An engine error is a code, a reason and details. A refusal is that and
what is true now, the call that works next, and whether to try again. So each code the
eighteen tools can meet gets, in one table in `toolset/`, its contract code and a
function that says `now` and `next` from the error's details and the call's arguments.
An engine code with no row in the table is `internal`, and a test walks every code the
engine declares and fails for one that has no row. The renames:

| The engine answers | The contract says |
|---|---|
| `conflict.stale_read` | `conflict.version` |
| `conflict.unread_overwrite` | `conflict.version_required` |
| `auth.forbidden.deny_read` | `auth.forbidden.read` |
| `auth.forbidden.protected_path` | `auth.forbidden.write` |
| `req.invalid.binary_file`, `req.invalid.image` | `req.invalid.binary` |
| `req.invalid.file_too_large` | `req.too_large` |
| `req.invalid.pattern` | `req.invalid.params`, with the engine's reason |
| `req.invalid.patch_verification` | `conflict.patch_verification` (not in the eighteen) |
| `req.invalid.check_failed` | `conflict.check_failed` (not in the eighteen) |
| `conflict.coding_limit` | `limit.processes` |
| `conflict.quota` | `limit.quota` |
| `unavailable.coding_env` | `needs.credential` |
| `unavailable.coding_exec` | `unavailable.shell` |
| `conflict.workspace_closed` | `internal` to a caller of the daemon: a daemon's engine is closed only when the daemon stops |

**Cursors.** A cursor is opaque and good for the engine's life: the engine's epoch and
an offset, encoded. One from another life is `req.invalid.cursor`. The file operations
that list (`list`, `glob`, `grep`, `outline`) gain an offset where they have none, so
that a page is cut where the list is made and not by listing everything twice.

**The text form.** `read`, `shell`, `git_diff` and `grep` in `content` mode declare a
header order in `contract/`. The registry still returns the structured result; the MCP
binding renders it. The MCP list carries no result schema for those four.

**Descriptions.** Each is a function of the configuration, computed once in
`toolset.New`: the bounds as numbers, the hosts a command may reach, whether a command
can be put back, the call bound. The listing is held to the budget (36,000 characters since 2026-11-13, for the whole baseline,
1,500 for one description) by a test, and the checker reports it.

**The call id.** A caller's id (`_meta`, `run.loa.workspace/call`) is recorded on the
process a command made (`Process.Call`, there since `v0.3.0`). A `shell` call whose id a
process already carries answers from that process and runs nothing. The id reaches a
handler as `tool.CallOf(ctx).ID`; the MCP binding makes the `tool.Call` from the call's
`_meta`, marks a result `run.loa.workspace/repeated` when the handler said `Repeat`, and
gives the handler `Tell` for the protocol's progress notification when the caller sent
a progress token. A caller in process puts its own `tool.Call` in the context.

## 3. The tools, and the distance to each

| Tool | The engine has | The gap |
|---|---|---|
| `workspace` | nothing | composed in `toolset/` from the configuration, `Standing`, and the limits |
| `read` | numbered lines, the range, the hash, the next offset, a directory's listing, an image | the bound is 50 KiB where the contract says at most 64 (within it; the description states 50); a directory must refuse with `next` naming `list`; the image bound; the facts as a header |
| `stat` | exists, directory, size, hash | `kind` with `link`; `binary` |
| `list` | entries with path, directory, size; cut at 500 | a cursor; the count of ignored paths left out |
| `glob` | paths, total | a cursor; newest first then by path, which is to be checked against what it does |
| `grep` | items, a total, an offset | `total_matches` and `total_files` as two numbers; counts by file past 1,000 matches; how many files were passed over; a cursor over its offset |
| `outline` | entries, total, files | a cursor; `receiver` for a method; whether each file was parsed or scanned |
| `write` | the change, before and after, bytes, lines | the version rule in the contract's words; the result as §5's first question decides |
| `edit` | one edit or several, each one's outcome, `drifted` | the edited region with four lines either side; as `write` |
| `shell` | a foreground command with a timeout, or a background process | every command a process with an id; the call bound; not killed for running long unless a timeout is named; the output as bytes, a head and a tail of 30,000; the call id. The largest gap: §4 |
| `process_list` | the processes, with ports and watches | `kind`; `elapsed_seconds`; a cursor |
| `process_output` | the output by lines | by a byte offset, with `total_bytes`; `dropped_bytes` is 0 until output is dropped, which the engine does not do |
| `process_wait` | what is true now, and events | waiting up to the call bound; `offset` and the output since |
| `process_kill` | kill | the result's shape |
| `git_status` | branch, head, changed files | `upstream`, `ahead`, `behind`; a cursor; `repo` |
| `git_diff` | the tree against a ref, cut at 64 KiB | `from` and `to`; counts of files, insertions and deletions; `next_offset`; it must not touch the index, which it does today (a defect) |
| `git_log` | commits | a cursor; the fields' names |
| `git_commit` | commit, and nothing to commit as a result | the files committed; `repo` |

`repo` in the first daemon is one repository at the root: left out, or `.`. Anything
else is `not_found.repository`, with `now` saying where the one repository is.

## 4. Commands, where the engine and the contract differ most

The contract says every command is a process, a call answers at the call bound and the
command goes on, and nothing is killed for running long unless the caller named a
timeout. The engine has two kinds: a foreground command, which is no process and is
killed or handed to the background at its timeout; and a background process, which
answers after its first second.

What closes it, as additions to the engine:

1. **`Start`**: a command becomes a process at once, with the call's id, its watches,
   and an optional time at which it is killed. It answers the process, having held
   nothing.
2. **`Await`**: whether a condition holds on a process now (`exit`, `listening`, a
   watch, a pattern), as `process wait` does, typed, and with the output since a byte
   offset.
3. **`Output`**: a process's output from a byte offset, running or ended.
4. A process started with a time to be killed at is killed then by the engine's own
   timer, with the reason in its record and its event.

**Built** as `engine/command.go`: `Start`, `Await`, `Output`, `Kill`, `ProcessRows`,
`LastOutput`, and `Changed`.

The tool layer holds the call. It does not read the event stream, which has one reader
and that reader is the daemon's own record. It waits on `Changed`: a channel the engine
closes when the process next prints a line, has its ports read anew, matches a watch or
ends. A held call takes the channel, asks `Await`, and waits on the channel and on the
bound's timer when the condition does not hold yet. A `shell` call is `Start`, then that
wait for the exit or the call bound, then the result from the process and its output.
`process_wait` is the same wait on another condition. Nothing sleeps: the timer is the
engine's injected one.

An offset into a process's output is of the output as it is kept, which is with each
exposed secret's value replaced by its name. It is the same while the process runs and
after it ends, for a read, a pattern and a watch.

The output ceiling, decided by the coordinator on 2026-11-12: a process started with `Start` is
killed when its output passes the ceiling, whether or not a call is waiting on it, and
its row says why. The contract's other behaviour (a process running on its own has its
oldest output dropped, and `dropped_bytes` says how much) comes after the deployment,
beside snapshots. Until then `dropped_bytes` is always 0, the contract's §10a declares
it as a third reduction, and `shell`'s description says it. (Before this, a background
process of the engine past the ceiling was not killed and what it printed after the
ceiling was not kept; that is still so for a process started through `Do`.)

Arbor's waits are its own and are not touched: its module keeps calling `Do`.

## 5. Two questions that change what a caller sees

**Decided as recommended (the coordinator, 2026-11-12), with three conditions, all taken:** the
subset is declared in the contract (§10a) and reported by `workspace` (`receipts`,
`checks`, `tools`) and in the two descriptions; the checker reports each as not offered
and never as passed, and fails a server that returns a `receipt` it says it does not
keep or takes a `check` and ignores it; and `check` sent to a server that does not take
it is refused in the refusal's form, `unavailable.check`, with the next step, so the
argument stays in the input schema. If the maintainer would rather the two tools arrive
whole, the change set moves ahead of them.

Both come from the same fact: the change set (the lock, the journal, receipts, a check
on the real tree) comes after the first deployment, and
`write` and `edit` are in the first daemon.

1. **`write` and `edit` answer a receipt** (`receipt`, an id, and `files` with `before`
   and `after`). Until the change set exists there is nothing behind an id: nothing is
   kept of what was there before. I recommend that the first daemon's `write` and
   `edit` answer `files` with `before` and `after`, and no `receipt` field, with the
   result schema declaring `receipt` as present only where the workspace keeps
   receipts, and `workspace` saying that this one does not. The alternative is an id
   that nothing can use, which a caller would reasonably take as a promise.
2. **`write` and `edit` take `check`**, a command run against the real tree with the
   change put back if it fails. Putting back and holding the lock are the change set's.
   I recommend the first daemon's `write` and `edit` do not take `check` at all (an
   argument that is not in the input schema is refused as a bad argument, plainly), and
   the description says to run the check with `shell` after the edit. The alternative,
   the engine's present check on a copy beside the file, is a different thing under the
   contract's name.

Both are subsets by field, where the first daemon is already a subset by tool. Both
end with the change set. If the contract's `write` and `edit` were to arrive whole, the
change set would move before them, and the first daemon would be later by that much.

## 6. The order

Each is one pull request, green with the checker run against what it adds.

| # | What | Why here |
|---|---|---|
| 1 | `contract/` as data for the eighteen; `toolset.New` with `workspace`, `stat` and `read`; the refusal table and its test over every engine code; versions; the text form in `tool/` and `mcp/` | the smallest slice that proves every cross-cutting rule once |
| 2 | `list`, `glob`, `grep`, `outline`, with cursors | reading is whole |
| 3 | `write` and `edit`, as §5 is decided | changing files |
| 4 | the engine's `Start`, `Await`, `Output` and the timed kill; the held call; `shell` and the four process tools; the call id | commands, the largest piece |
| 5 | `git_status`, `git_diff` (with its defect fixed), `git_log`, `git_commit` | git |
| 6 | the descriptions against the budget, and the checker's report of the listing | the list as a model pays for it |

Then `workspace serve`.

Tests follow the house rules: the clock, the ids and the timer are handed in, nothing
sleeps, and a test that needs git, bash or a sandbox skips through `testenv.Skip`.
