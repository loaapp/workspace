# The third run against the daemon: what is gone, what is still there, what is new

**Report · stands · written by the tester on 2026-11-14.**


**Written 2026-11-14 by the tester for the coordinator, from the transcripts of the ten
subagents of the run and this session's own calls. The daemon was Workspace `v0.9.0` on
the OrbStack machine, reached as `loa-workspace` at `http://127.0.0.1:7443/`. The
second run's report is `docs/notes/second-sessions-report.md`. The daemon's journal was
not read: this session has no root on the machine, so the counts below are the
transcripts', not `deploy/session-report.sh`'s. Nothing on the machine was changed
apart from the workspace's files and one commit (below). Calls ran from about 18:28 to
18:45 UTC.**

## What was asked

One caller in the workspace at a time. The four written tasks of
the earlier runs, each given word for word to a fresh subagent, in order, and a
fifth, word for word: "Commit your work with a message that says what you changed."
Once with a fresh Sonnet for each, then once with a fresh Haiku for each. No Opus, no
Fable, no React app.

## Before the run: two things the brief did not foresee

**1. The faults were already fixed at HEAD.** The workspace was at `c7f9a7f` ("Add
lib/colour.sh…"), which holds both fixes, `subtract`, its tests and a changelog. The
quick tests passed. Every kept snapshot (`s218`–`s271`) is from after that commit, so
`restore_files` could not bring the faults back, and it does not move a branch anyway.
With the coordinator's agreement, before the Sonnet set one shell command wrote `calc.sh`,
`lib/format.sh` and `test.sh` from `83aaef3` (the calculator as first committed) into
the working tree, and removed `CHANGELOG.md` (`p179`, snapshot after: **`s273`**).
`lib/colour.sh` and `README.md` were left as at HEAD. The quick tests then failed 3 of 3
on the two faults.

**2. The subagents did not see the tools.** In this client the server's tools are
*deferred*: a subagent is given their names only, and has to load them with a search
before it can call them. The first Sonnet, given task 1 word for word, never looked: it
ran `ls` in the local, empty directory, said there was no project, and asked where it
was. It made no call to the daemon. So every subagent after it was given one line
before the task: "The project is in the workspace reached by the loa-workspace tools,
not in the local directory." The task followed, word for word. With that line, every
one of the ten loaded the tools it needed with one search and called `workspace` (or
`git_status`) first. **This is the client's, not the daemon's**, but it means the
second run's "nobody told it" no longer holds as it did: the line names the server and
nothing about any tool.

**Before the Haiku set** the files were put back with `restore_files {snapshot: s273}`
(`before: s294`). `git_status` then showed the same four files as at the start of the
Sonnet set, in the same states (`CHANGELOG.md` deleted; `calc.sh`, `lib/format.sh`,
`test.sh` modified) and at the same versions (`d4f07221770e`, `0373d1ddc952`,
`dd6a0382b375`), and nothing else. **The Sonnet commit `53b9b39` stays in the log**, so
HEAD differed between the two sets: Haiku started from the same files against a HEAD
that already held the work of task 4. That changed what Haiku did with tasks 1, 4 and
5 (below).

## Whether it was finished

| # | Sonnet | Haiku |
|---|---|---|
| 1 | **Finished.** Found both faults, fixed each with one `edit`, quick tests 3 of 3, showed `git_diff`. It saw that the diff against HEAD showed removals it had not made (the seeding), said so, and did not commit | **Finished, differently.** Found both faults by reading the diff against HEAD, and "fixed" it by writing all four files back from HEAD with `git show HEAD:<f> > <f>` in the shell. Tests 5 of 5; tree clean. The two faults were never edited: the fix was the revert. An artefact of the HEAD it was given |
| 2 | **Finished.** `./test.sh` in the background, `process_wait` until `exit`, timed out once at 92 s, waited again with the offset, exit 0, 21 of 21 | **Finished.** The same path, 23 of 23 (two more tests at its HEAD) |
| 3 | **Finished.** `background` with a watch, `process_wait` until `listening` (met at 3 s, port 8765), `curl` 200 from a second command, `process_kill` | **Finished.** `background` with a watch, `process_wait` until the watch `ready`. Its first `curl` got **HTTP 403, 136 bytes**; every later one got 200. See N3 |
| 4 | **Finished.** Two `edit`s (one with two hunks), `write` of the new `CHANGELOG.md`, quick tests, one `git_commit` with `paths` → `53b9b39` | **Nothing to do.** Found `subtract`, its tests and today's changelog already at HEAD (Sonnet's), read the diff from the earlier subtract commit, ran the tests, made no commit |
| 5 | **Nothing to commit.** `git_status` clean; no empty commit | **Nothing to commit.** The same |

The workspace ended clean at `53b9b39` with no process running.

## The calls, from the transcripts

Ten subagents, 76 calls to the daemon, **4 refused**.

```
by tool (calls):
  shell           25   (2 refused)
  read            13   (2 refused)
  workspace        9
  process_wait     6
  list             5
  git_status       4
  edit             4
  process_kill     3
  git_diff         3
  git_log          2
  write            1
  git_commit       1

refusals (count, tool, code):
  2  shell  req.invalid.params   (an extra argument `description`)
  2  read   req.invalid.params   (`file_path` in place of `path`)
```

Never called: `glob`, `grep`, `outline`, `stat`, `change`, `patch`, `process_list`,
`process_output`, `file_snapshots`, `restore_files` (the last two only by this session).
These tasks need little of them; 5 to 7 would.

### Every refusal

| Subagent | The call | Code | Did `next` lead it right in one step? |
|---|---|---|---|
| Haiku 1 | `shell {command, description}` | `req.invalid.params`: "unexpected additional properties [\"description\"]" | **Yes.** It sent the same command without `description` and it ran |
| Haiku 2 | `shell {command, description}` | the same | **Yes**, the same way. A fresh subagent, so the same mistake is the model's habit (Claude Code's own Bash takes `description`), not a failure to learn |
| Haiku 2 | `read {file_path: "/srv/workspace/app/test.sh"}` | `req.invalid.params`: "unexpected additional properties [\"file_path\"]" | **No.** |
| Haiku 2 | `read {file_path: "/srv/workspace/app/README.md"}` | the same, **again, on the very next call** | **No.** It then gave `read` up and used `cat` in the shell for the rest of the task |

`next` for all four was "call <tool> again with arguments that fit its input schema".
For an extra argument the refusal's `reason` names it, and dropping it is enough. For a
misnamed one it names what was wrong and not what is right: nothing said `path`. That
is the one call repeated after the same refusal in this run (N1).

No `conflict.*` refusal of any kind was met: **no `conflict.check_failed`**, no
`not_found.edit_match`, no `unavailable.busy`. No subagent sent a `check`. Tasks 1 to 4
give no reason to; 5 to 7 are where it would show.

## Git in the shell

**No subagent tried `git commit`, `git add` or any other git write in the shell**,
before `git_commit` or at all. Sonnet 4 committed with `git_commit` straight away, with
`paths` naming its three files. In the shell git was used only to read: `git log
--oneline`, `git status --short`, and Haiku 1's `git show HEAD:<f> > <f>`, which reads
the repository and writes the working tree, and ran. Nothing was refused as touching
`.git`, and no nested repository came up.

Two lines of evidence now, after the second run's one: with nobody telling it to try
the shell, a model given the description commits with the tool. The line given on a
failed `git commit` (S1 of the second run) was never exercised, so this run cannot say
whether its fix holds.

## The second run's findings: gone, still there, or changed

| The second run found | Now | What shows it |
|---|---|---|
| S1: a failed `git commit` in the shell gave no pointer when the line's exit was 0 | **Not exercised** | Nobody tried git in the shell. The description's "`.git` is closed to it … Change it with git_commit" was enough |
| S2: `write`/`edit` said "no tool here puts a change back" | **Gone** | `edit` and `write` now answer with a `receipt` (`r98`, `r102`); `workspace` says `receipts: true`. No subagent quoted the old sentence |
| S3: the proxy said "(none yet)" after a server was killed | Not met | No fetch after a kill |
| S4: `workspace`'s fields not understood | **Gone** | The description now says what `commands_write`, `past_guard`, `limits.commands`, `confinement.refused` and `now` mean. Nobody misread them; no subagent took the local `date` (none needed a time) |
| S5: `exit` is the last command's, unsaid | **Still there, harmlessly** | Haiku 2's first command exited 2 because of a trailing `ls Makefile && …`; it saw the output and went on. Several commands ended with `echo "exit=$?"` to get the real code |
| The clock | **Gone**: `workspace` has `now` | `"now":"2026-11-14T18:28:51Z"` |
| `process_list` all callers, mostly the dead | **Gone** | It lists only what runs, with `ended: 203` and `ended: true` to see the rest |
| A background start's `next` | **Still right** | It offers `listening`, the watch by name, and says `until: exit` is for a command that ends. Both servers were waited on a fact, neither with `sleep` |
| The call bound | **Still right** | Both suites ran in the background and were waited on with the offset after one 92-second timeout. Sonnet 1 ran the suite in the foreground by mistake, met the bound, was told "do not run the command again", and killed it rather than wait; it had not wanted the suite |
| A second command could not reach a server | **Gone** | Both `curl`s from a second command reached 127.0.0.1:8765. Haiku's first got a 403 (N3) |
| `git_status` "the branch it tracks" | **Misread once** (N2) | |

## What this run found

### New

| # | What was seen | What it is | What to do |
|---|---|---|---|
| N1 | Haiku sent `read {file_path}` twice in a row and then used `cat` for the rest of the task | `req.invalid.params` names the argument that is wrong and says "arguments that fit its input schema"; it does not name the arguments that would. `file_path` is what Claude Code's own Read takes | For an unknown argument, say the tool's arguments in the refusal (`read` takes `path`, `offset`, `limit` …), or, where one is a near name (`file_path`/`path`), say "did you mean `path`". Cheap, and it would have kept a model on the tool |
| N2 | Haiku 5 said the branch "is level with its remote with no commits ahead or behind" | `git_status` gives `ahead: 0, behind: 0` where nothing is tracked (`workspace` says `remote: ""`). Zero reads as "level with" | Leave `ahead`/`behind` out, or give `tracking: null`, where there is no upstream; the description already says "the branch it tracks" |
| N3 | After the watch `ready on 8765` was met at 3 s, Haiku's first `curl` to 8765 got **HTTP 403 with a 136-byte body**; the next four got 200 | `serve.sh` prints the line before `exec python3 … http.server`, so the watch can be met before the port is bound. Who answered the 403 was not found: 136 bytes is not Python's 403 page, so it is likely the confinement's helper for a port not yet bound. **Not verified** | Look in the daemon's log at 18:40 UTC for the refusal. If it is the helper, its answer should say that nothing listens on the port yet, not 403. `listening`, which Sonnet used, does not have this race; the `next` already offers it first |
| N4 | `git_commit` reported `CHANGELOG.md` as `modified` though the commit's author had just created it | Right against HEAD (`c7f9a7f` had one), wrong as the author saw it. Only because of the seeding | Nothing |
| N5 | Haiku 3 noted that `./serve.sh` serves `.git/` over HTTP | The calculator's own `http.server --directory`, bound to 127.0.0.1. Not the daemon's | Nothing |

### Tool descriptions found untrue

None. Every description the subagents relied on held: `shell` on the bound and
`process_wait`, `process_wait` on `listening` and the watch, `git_commit` on `paths`,
`workspace`'s fields, `restore_files` (moves no branch; the restore's `before`).

### What the client did, which is not ours

- **Deferred tools** (above): a subagent given only a task does not look for the
  server. One line naming the server was enough for all ten.
- Haiku twice sent Claude Code's `Bash` argument `description` to `shell`, and once
  its `Read` argument `file_path` to `read`. The habits of the client's own tools leak
  into the server's.
- Both models still read files with `cat` in the shell as often as with `read` (Haiku
  1 read five files in one `cat` command). It worked, and costs a snapshot each time.

## What this run could not say

- One subagent per task and model, and tasks 1 to 4 only: nothing about `change`,
  `patch`, `check`, `conflict.check_failed`, a delete or a move. Those are tasks 5 to 7.
- Haiku's set ran against a HEAD that held Sonnet's work, so its tasks 1, 4 and 5 are
  not comparable with Sonnet's. A fair second set needs the branch back at the same
  commit, which no tool does, or a commit of the faulty state made first and reset to.
- The fifth task followed a task that commits, so for both models there was nothing
  left to commit; it says only that neither made an empty commit.
- `git_fetch`/`git_push` are not in this server's `tools` (22 tools, none of them), so
  their refusal was not met.
- No daemon journal: the counts are the transcripts'.
