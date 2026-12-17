# The second run against the daemon: what is gone, what is still there

**Written 2026-11-13 by `workspace`, from the log and the report of the session
the tester and the daemon's own record of the same twenty minutes. The daemon
was `v0.6.0` on the OrbStack machine, with Node 24 and the npm registry allowed
(`docs/install.md`, "The record"). The first run's report is
`docs/notes/first-sessions-report.md`. Nothing on the machine was changed during the
run.**

## What was asked

One caller in the workspace at a time, where the first run had four at once. Four
models (Fable, Opus, Sonnet, Haiku) each built a React to-do app alone, using every
tool. Then four written tasks (a calculator to fix, a function to add, a change to review, a suite to run), each given word for word
to a fresh Sonnet, in order. Calls ran from 19:40:45 to 20:00:15 UTC.

## Before the run: the client held the old server's list

The session was connected when the daemon was upgraded. Its first calls failed in the
client, which held `v0.4.0`'s list and checks results against it
(`docs/notes/restart-under-a-client.md`). The owner reconnected the server in that
session. What the reconnect did, by the session's account:

- it cured the rejected results and brought the two new tools;
- **it did not bring the new descriptions of the tools the session already had.** Its
  `shell` still read "takes no snapshot", "reaches no host" and "after 120 seconds",
  on a fresh fetch too. Subagents started after the reconnect had the new text and
  quoted it.

So the main session worked from `v0.4.0`'s descriptions for its whole run, with
`v0.6.0`'s results. **This is the client's**: the server gives one list, with each
tool's description and schemas together, and it gave the subagents the new one. What
the client keeps from before a reconnect is not ours to change. What it means for us:
after an upgrade, a session that was connected should be **started again**, not only
reconnected, and the install page now says so. It also means three of this run's
"still there" findings are that session reading old text (below).

## Whether it was finished

Everything was. All four built real React with Vite (`npm install` worked through the
one allowed host), built it, served it, fetched it from a second command, killed the
server and committed. In the first run three of four wrote a stand-in. No page was
rendered: there is no browser. The four tasks: the two bugs found and fixed and the
diff shown; the whole suite run in the background and waited for, 21 of 21; the server
started, fetched on the first try, and stopped; `subtract` added with tests and a
changelog and committed. The workspace ended clean with no process running.

## The daemon's record of it

```
calls: 217, of which 7 were refused

by tool (calls, total ms, longest ms):
  edit               13      329       79
  file_snapshots      4       18        6
  git_commit          5       89       20
  git_diff            6       48       12
  git_log             5       15        5
  git_status         11       37        5
  glob                5        9        4
  grep                4       15        6
  list                8       34        8
  outline             4       13        5
  process_kill        6      133       26
  process_list        7       13        5
  process_output      4        0        0
  process_wait       16   245680    90002
  read               19        4        2
  restore_files       5       82       20
  shell              48   388940    90040
  stat                6        0        0
  workspace           8       49        8
  write              33      633      149

refusals (count, tool, code):
     3  read not_found.file
     1  write conflict.version_required
     1  shell req.invalid.params
     1  edit unavailable.check
     1  edit not_found.edit_match

calls that carried an id of the caller: 0
requests refused for want of the token: 0
```

- All twenty tools were called. Five long calls answered at the 90-second bound, each
  with the command running on, and none was moved to the client's background.
- Seven refusals in 217 calls, none met twice. No warning or error in the log, and no
  token, header or argument.
- No call carried an id of the caller's, as before.
- The record of hosts a command reached is not in this run: it came after `v0.6.0`.

## Git in the shell (for E15)

All four to-do runs ran `git commit` in the shell, and their briefs told them to try
it. All four failed on `.git/index.lock: Read-only file system`, and all four used
`git_commit` next. The three subagents had the description that says git in the shell
cannot change the repository and names `git_commit`; they tried all the same, because
they were told to.

**The one unprompted case is task 4**, whose only instruction was to "commit it all
with a good message": it used `git_commit` straight away and never tried the shell.
That is one model once. It is the first evidence that saying it in the description is
enough when nobody tells the model otherwise.

**The failure itself still did not point the way**, and that is a defect of mine (S1
below). None wanted a branch, a stash or a merge.

## The first run's findings: gone, still there, or changed

| The first run found | Now | What shows it |
|---|---|---|
| No Node; every outside host refused | **Gone**, by the machine's configuration | Node 24 and npm; `npm install` through `registry.npmjs.org` |
| A wait for `listening` answered another caller's port; a killed process kept its ports | **Gone** for a caller alone | Each of four servers was said to listen on its own port. Not tried with callers at once in this run; the engine's test and the checker's new check hold that case |
| A second command could not reach a server directly, and nothing said so | **Changed**: the same behaviour, now said; **gone** in the next tag | No subagent tripped. The main session, with the old description, tried `--noproxy` again. On `main` the plain way works |
| `workspace` did not describe the machine | **Mostly gone** | `programs`, `outside` and `hosts` were read and used; nobody probed for Node. Four fields are still not understood (S4) |
| A background start's `next` said to wait for `exit` | **Gone** | It offers `listening` and the watch; task 3 went through with no wrong turn |
| The 120-second bound met the client's two minutes | **Gone** | Long calls answered at 90 seconds |
| `changed: unknown` on every command | **Gone** | `changed_files` with versions |
| No undo | **Changed** | `restore_files` brought back four deleted files, and a second restore undid the first |
| No way to make a file executable | **Changed**, and the report is the stale client's | `write` takes `executable` in `v0.6.0`. The main session held the old arguments and used `chmod`. `stat` showed it |
| A failed `git commit` in the shell says nothing of `git_commit` | **Changed in the description, still there in the failure** | S1 |
| `outline` of a directory of shell files answered nothing | Not tried again | Fixed in `v0.6.0`, with `files_read`; two models noted that files with no definition are counted and not listed, which is what the description says |
| "Hidden paths never appear", and a dotfile appears | **Gone in `v0.6.0`; reported still there by the stale session** | `v0.6.0`'s `list`, `glob` and `grep` say what git ignores and what the configuration hides, and that a name starting with a dot is listed. The report came from the session holding `v0.4.0`'s text |
| `write` with a stale version and the same content succeeds, undocumented | **Said in `v0.6.0`, and still missed** | The description says "Content the file already holds succeeds and changes nothing, whatever `version` was given." Haiku, which had that text, still reported it as unsaid. One sentence among many |
| One process table for every caller | **As it was**, and now said | `process_list` showed 95 processes of every caller since the daemon started. The daemon has one token and cannot tell callers apart (S6) |

## What this run found, and what each is

### Defects

| # | What was seen | What it is | What to do |
|---|---|---|---|
| S1 | A failed `git commit` in the shell gave git's own words and no pointer, in all four to-do runs | **Mine.** The line that says why and names `git_commit` was built, and is given only when the command's exit code is not 0. By the tester's account the commands ended with `echo` or a pipe, so their exit was 0. Tried on the machine afterwards: `git commit` alone exits 128 and carries the line; the same followed by `; echo done`, or piped to `tail`, exits 0 and carries none. The words (`Read-only file system`, a path under `.git`) were recognised each time | Give the line on the words alone, whatever the exit code. Test it with real git under each confinement, with the command written as the models wrote it |
| S2 | `write` and `edit` say "no tool here puts a change back", and `restore_files` does | A computed sentence that is untrue where snapshots are on. It was written before snapshots and never looked at again | Where snapshots are on, say what is true: a change keeps no receipt of its own, and `restore_files` puts the files back to a snapshot taken around a command |
| S3 | After a server was killed, a fetch of its port through the proxy was refused with "(none yet)" | The proxy's sentence for "no port of the workspace is bound" assumes none ever was | Say "none now" |
| S4 | `commands`, `past_guard`, `commands_write` and `guard_seconds` in `workspace` were not understood, by three models | **A wider thing than four fields.** Each has a description, in the result's schema. The models did not see it: what a model is shown of a tool is its description and its arguments, and not, in this client, the schema of its result. So what a result's fields mean has to be said in the description, or be plain from the name | Say the fields of `workspace` in its description, within the 1,500 characters. And look at every tool for a field whose meaning lives only in the result's schema |
| S5 | The header's `exit` hid the failed commit: it is the exit code of the last command of the line | Bash's, and nothing says so | Say in the `shell` description that `exit` is the last command's. Knowing that an earlier command of the line failed is not cheap (the daemon runs the line whole) and I would not try |

### Right as they are, and what to say

| What was seen | What it is |
|---|---|
| `check` is an argument of `write` and `edit`, and is refused | By the contract's §10a, on purpose: a server without the change set keeps the argument, so that the refusal a caller meets is the contract's, with what to do next, and not a bare complaint about an unknown argument. The descriptions say a check that is sent is refused. Haiku tried it once and was told. It is not a tool that cannot work being listed (rule 1.2); it is one argument of a tool that works. the coordinator may still prefer it gone: see the decisions |
| `elapsed_seconds` read as meaning different things | It is always the same thing: how long the process has run, from its start to its end or to now. It is not how long the call took. Nothing says so: one clause |
| A watch matched on a command that then finished, and the result had no exit code | At the moment the wait was met the process had not ended. A result says the process as it is when the call answers: one clause, and `next` could offer the wait for `exit` |
| `process_list` shows every caller's processes with no owner | The daemon has one token and cannot tell its callers apart, so it cannot say whose a process is. Say that in the description, and that a caller knows its own by the ids its own calls returned. A filter for running processes only would cut the list of 95 to what matters, and is cheap: see the decisions |
| `npm run build` reported `changed: 0` | Its output was in `dist/`, which git ignores, and a snapshot leaves out what git ignores unless the owner asks for it. The description says so. The result does not say that ignored files were written, and cannot cheaply |
| `list` gives a count of ignored paths and no way to see which | True. `shell` with `git status --ignored` shows them. Small |
| `not_found.file` named the nearest paths in other directories | The nearest by name are the nearest. The model had been told to keep out of those directories, which the server cannot know |
| A command saw its confinement's own command line with `pgrep` | True under bubblewrap: the wrapper's arguments are a process of the command's own namespace. They hold paths (the workspace, the daemon's runtime directory) and no secret. Recorded; nothing to do unless a secret ever went on that command line, which none does |
| npm skipped one package's install script | npm's own rule for install scripts, not the daemon's |
| Task 4 said `git_commit` cannot carry trailers | Untrue: the message is taken whole. The description does not say so in those words: one clause |

### What the client did, which is not ours

- A reconnect brought new schemas and tools and kept old descriptions (above).
- Five of seven subagents used the local `date` for their times, against their own
  rule. The workspace's shell has `date`.

## Decisions I am asking for

1. **A clock.** I would add the time to `workspace` (`now`, in UTC), since that is the
   call a model makes first, and nothing more. A header on every result is noise, and
   `date` in the shell is there for a model that wants the time later.
2. **`check` where there is no change set.** Keep the argument and its refusal, as
   §10a has it, and put "(not offered here: refused)" at the front of the argument's
   own description, which a model does see. Or drop the argument from the list where
   checks are not kept, and accept a plain "unknown argument" for a caller that sends
   one. I recommend the first.
3. **`process_list` with running processes only**, as an argument. I recommend it: by
   the end of a day the list is mostly the dead.

## The order I propose

1. S1: the git line on the words alone.
2. S2, S3, S5 and the clauses (elapsed, the watch and the exit, the commit's message,
   whose a process is), with S4: `workspace`'s fields said in its description.
3. The published output schema left open (already agreed, rule 5.2a), so that the
   next upgrade under a connected client does not break its tools.
4. The decisions above, as they are answered.
5. A tag, and the machine upgraded to it, with the compiler and make as agreed. The
   machine then has the plain loopback, the record of hosts, and these.
6. The change set.

## What this run could not say

- One run for each model and one model for the four tasks.
- Nothing about callers at once.
- The main session's experience of the descriptions is `v0.4.0`'s, not `v0.6.0`'s.
