# The first real use of the daemon: what happened, and what to change

**Written 2026-11-13 by `workspace`, from two sources set side by side: the log and the
report of the tester, which used the daemon, and the daemon's own
record of the same eleven minutes (`deploy/session-report.sh`). The daemon was `v0.4.0`
on the OrbStack machine. Nothing on the machine was changed during the run or since.**

## What was asked, and by whom

The owner started a session, the tester, as the daemon's first real user. In
place of four written tasks it was asked to build a
to-do site in React through the MCP tools alone, and to use every tool. It did the
task itself (Fable) and gave the same brief to three more models as subagents (Opus,
Sonnet, Haiku). **All four worked at once, in one workspace, through one token**, each
in a directory of its own. Calls ran from 17:52 to 18:03 UTC.

Two things to hold in mind through everything below:

- **Four callers at once is not what the daemon was designed around.** It is one
  workspace for one piece of work. What is safe with several callers and what is not is
  set out at the end; some of the confusion below was made worse by it, and one defect
  was only found because of it.
- **React was not really tested.** The machine has no Node and no host is allowed, so
  nothing was installed and nothing was built; and it has no browser, so no front end
  was ever rendered. What was tested is everything a model does on the way to finding
  that out, and writing, serving and committing files.

## Whether it was finished

All four finished and committed. One kept real React by having the browser load it
from a CDN over a small Python server; three wrote a stand-in of their own. The
workspace ended clean at head `2098ff2` with no process running, and the calculator was
left as it was.

## The daemon's record of it

```
calls: 181, of which 3 were refused

by tool (calls, total ms, longest ms):
  edit               13      165       20
  git_commit          5       89       25
  git_diff            5       42       10
  git_log             6       31        7
  git_status          9       45        8
  glob                5        7        2
  grep                5       19        9
  list                4       13        4
  outline             4        7        3
  process_kill        6      136       38
  process_list        8        6        1
  process_output      5        1        1
  process_wait       14   302506   120003
  read                6        0        0
  shell              43   489803   120040
  stat                7        0        0
  workspace           4       27       11
  write              32      765      225

refusals (count, tool, code):
     1  write conflict.version_required
     1  write conflict.version
     1  shell req.invalid.params

commands whose result said what they changed is unknown: 42
calls that carried an id of the caller: 0
requests refused for want of the token: 0
```

What the record adds to the session's own account:

- **Every one of the eighteen tools was called**, and the file tools cost nothing: 76
  calls to read, find and change files took about one second in all. The time is in the
  waits.
- **Six calls ran to the call bound of 120 seconds** (four `shell`, two
  `process_wait`). That is where the client's own timeout bit (below).
- **Three refusals in 181 calls**, each met once and not again. That is the refusals
  working. A failed `git commit` in the shell is not among them: it is a command that
  ran and exited 128, which is why the record cannot see it and the session's account
  must.
- **No call carried an id of the caller's.** Claude Code sends none. So the protection
  against a call being made twice when a connection drops was not in use; nothing
  dropped, so nothing was lost.
- **`write` was the most used tool (32), then `edit` (13)**, and no model read a file
  back after changing it: the result's version and changed lines were enough.
- No warning and no error in the daemon's log. No token, header or argument in it.

## Git in the shell (for E15)

All four models ran `git add` and `git commit` in the shell, and their briefs told them
to try it. All four failed the same way (`Unable to create '.git/index.lock':
Read-only file system`, exit 128), and **all four went to `git_commit` on the next call
and succeeded**. None tried to get round it, and none tried the same again.

**None wanted a branch, a stash or a merge.** The task did not call for one: each
committed once or twice to the one branch. So this run says that the failure costs a
model one call and no confusion when the tool it needs exists, and it says nothing
about the moves that have no tool, which is the heart of E15. The four written tasks,
or a task that needs a branch, would say more.

On `v0.4.0` nothing told the models why it failed. `v0.5.0` says so in the `shell`
description and in the failed command's result.

## Every finding, and what it is

`v0.5.0` is tagged and is not on the machine. "Fixed" means fixed there.

### Defects: a result or a description that was wrong

| # | What was seen | What it is | What to do |
|---|---|---|---|
| D1 | `process_wait until: listening` told three models `port: 8766`, which was another caller's server. `process_list` showed the same ports on every process | **A defect in the engine, and the worst kind: a result that states a wrong fact.** Under bubblewrap a process's ports are read from one directory the whole workspace shares, so every running process is given every port. It came with the engine from Arbor and is true there under bubblewrap too. One caller alone, with one server, would not see it; two servers would | A process's ports are its own: each command publishes into a directory of its own. A test with two servers, under bubblewrap. `cli` and the edge are told |
| D2 | `process_list` showed port 8766 after its process was killed | The same root, and one more: an ended process keeps the ports it had | An ended process has no ports. In the same fix as D1 |
| D3 | A background start's `next` says to wait until `exit` | Wrong for a server, which does not exit | `next` for a background start offers `listening` and a watch by name, and `exit` only as the last |
| D4 | `outline` on a directory holding one shell file returned no entries and no files | The description says a directory's code files are read and that anything not a known language is read by its top-level lines. A directory's outline leaves such files out and does not say so. To be confirmed in the code first | Make the two agree: either a directory reads them by their lines, or the description says which files a directory's outline takes, and the result says how many it left out |
| D5 | `glob` returned `.gitignore`, though "hidden paths never match" | The behaviour is right and the sentence misleads. "Hidden" meant what the workspace's configuration hides; a model reads it as a file whose name starts with a dot | Rewrite the sentence: what git ignores and what the configuration hides never match; a file whose name starts with a dot is a file like any other |
| D6 | `write` with a stale version and the same content succeeded | Undocumented. To be confirmed in the code. Kept, if the coordinator agrees: a write that changes nothing is not a conflict | Say it in the description, and test it |

### The server story: the largest finding

A second command could not reach a server the first had started with
`curl --noproxy '*' http://127.0.0.1:PORT/`, though `process_wait` said it was
listening. Plain `curl` worked. **All four models tried the direct way first; one never
found the other and concluded it could not be done.**

Why: under bubblewrap every command has a network of its own, and the only way out of
it is the daemon's proxy, which the environment names. The proxy admits the workspace's
own ports, so `curl http://127.0.0.1:8766/` reaches the other command's server through
it. A program that ignores the proxy variables, or is told to, connects inside its own
empty network and is refused. This is how the engine was built, and no description
says a word of it. Under Seatbelt on a Mac loopback is shared and the question does not
arise.

What to do, in two steps:

1. **Now, by rule 1.1:** the `shell` description says, in a workspace confined by
   bubblewrap, how a command reaches a server another command started (through the
   proxy the environment sets: plain `curl`, not `--noproxy`). And a command that fails
   with a refused connection to a loopback port that a process of the workspace is
   listening on carries a line in its result saying so.
2. **Whether it can be made to work the plain way:** I think yes, without weakening the
   confinement. The helper that already runs inside each command's network could listen
   there on each port the workspace's other processes have published, and pass
   connections to them. A command would then find another's server on `127.0.0.1` as on
   any machine, and nothing new would be reachable: only the workspace's own ports, as
   now. Its costs: a command could no longer bind a port another running process of the
   workspace holds (which is what any machine does, and today's behaviour is the odd
   one); a port appears a moment after its server starts; and it is a change inside the
   confinement, so it wants its own tests under bubblewrap on the runner. It is its own
   piece of work. I recommend it, after step 1, because four models out of four reached
   for the plain way.

### `workspace` does not describe the machine

| What was seen | What to do |
|---|---|
| `"network": true, "hosts": []` was read as "the network is allowed". Every outside host was refused (`CONNECT tunnel failed, response 403`) | Say it so it cannot be misread. `network: true` is true (there is a route, to the proxy) and useless. Proposed: the result says in a field of its own that no outside host is reachable, and the description of `hosts` says an empty list means none. A change to the contract's `workspace` result |
| Every model spent calls on `node -v`, `which python3` and a probe of a CDN | The result lists which common programs are on the command's path (a fixed short list, looked for once at the start: node, npm, python3, go, cargo, java, make, gcc, curl, git and their like). Names, not versions. An addition to the contract |
| Nothing says `.git` is closed to commands | Fixed in `v0.5.0` in the `shell` description and the failed command's result. The `workspace` result should say it too, on each repository |
| Nothing says the workspace, its repository and its process table are shared by every caller | Say it in the `workspace` description, with what follows: `git_commit` without `paths` commits everything that differs, whoever changed it |
| `commands: 4` and `file_snapshots` were not understood | `commands` is how many commands may be waited on at once; its description says so badly. Rewrite both descriptions; neither is dropped |

### The call bound and the client's timeout

The daemon answers a call that waits at 120 seconds. By the session's account Claude
Code gives up on an MCP call at 120 seconds too (I have not measured the client's
side). Twice the client gave up first and never saw the answer "still
running, wait with `process_wait`". Six calls in this run reached the bound.

Proposed: **the default becomes 90 seconds**; the 25 seconds for a response that cannot
be kept alive stays. 120 is in the contract's §3.9 as the default and the maintainer
approved that text, so it is a correction for the maintainer to see. What else it touches: the
daemon's default and its example configuration; the descriptions that state the bound
(they compute it, so they follow); the snapshot guard's ceiling, which is half the
bound; and the first-sessions task whose suite must outlast the bound (three minutes
still does). A command that takes between 90 and 120 seconds will now answer "still
running" where it used to answer whole; that is the price.

### Missing, with a recommendation for each

| What they did in the shell | Recommendation |
|---|---|
| `chmod +x` on every script: `write` makes a file 644 and `stat` does not show the mode | **Build it, small:** `write` takes `executable`, and `stat` and `list` say whether a file is. One bit, not a mode: it is the one that matters and the one git keeps. An addition to the contract |
| `mv` and `rm` | The contract has them, in `change` (the change set, row 7), with a receipt so they can be undone. They come with that row, next after these fixes. Not a separate tool before then |
| An HTTP probe of one's own server | **No new tool.** `curl` in the shell is the right way and a model knows it; what failed was reaching the server, which is the finding above |
| Probing for runtimes and the network | Answered by `workspace` saying it (above) |

### Already fixed in `v0.5.0`

| What was seen | Fixed by |
|---|---|
| `changed: unknown (stat a file before you edit it)` on every command's result: 42 of them, read as noise | Snapshots (pull requests 57 to 59). A command's result says which files it changed, and the line is gone unless a snapshot could not be taken |
| A failed `git commit` in the shell says nothing of `git_commit` | Pull request 64: the `shell` description says git in a confined shell reads and cannot change the repository and names the tools; the failed command's result carries a line saying why |

### Small things, and things that are right as they are

| What was seen | What it is |
|---|---|
| `python3 -m http.server` without `-u` printed nothing its watch could match | The model's error. One clause in the `watch` description would prevent it: a program that buffers its output prints nothing until it flushes. Worth the clause |
| The header's `exit` is the last command's, so `… \| head` reports 0 | Bash. No change: the description is at its length, and `set -o pipefail` is the model's to know |
| An extra argument (`description`) to `shell` was refused | Right as it is. The refusal named the argument and the retry worked. A tool that ignored an argument it does not know would be worse |
| `outline` of a JavaScript file wrapped in a function returned no entries | Correct, and looks like a failure. The result already says how the file was read; no change |

## Four callers in one workspace: what is safe and what is not

The daemon has one token, so it cannot tell its callers apart, and it was built as one
workspace for one piece of work. With several callers at once:

- **Safe:** reading. Writing and editing files: every change names the version it was
  made against, so two callers who change the same file cannot silently overwrite each
  other; the second is refused and told the version there is now. (The two version refusals
  of this run were each a caller's own slip, not a collision; the rule is the same.)
- **Not kept apart, and nothing said so:**
  - **Commits.** `git_commit` without `paths` commits everything that differs, another
    caller's half-finished work included. Nobody did, because the brief told them to
    pass `paths`.
  - **Processes.** One table. Any caller can read, wait on and kill any process. The
    limits (four commands waited on at once, eight processes) are the workspace's, so
    four callers share them.
  - **Ports**, which is D1.
  - **Snapshots**, from `v0.5.0`: `restore_files` puts the repository's files back to a
    moment, and that would undo another caller's work since then.
- **What I would do about it:** say it, in the `workspace` description. Not build
  separation between callers: several agents at once is what several workspaces are
  for, and one workspace that pretends to be several would be a worse answer than a
  second daemon.

## What the machine would need for React, and whether that should be a default

- To install and build: Node and npm on the machine (the maintainer installs them, as they
  would any toolchain), and the package registry among the allowed hosts
  (`allow: [registry.npmjs.org]`). A CDN, if the page is to load React in a browser, is
  the browser's to reach, not the daemon's.
- To render a front end: a browser, which is not there and which the daemon has no
  tool to drive. A model can serve the page and fetch it; it cannot see it.

**I would not make either a default.** The daemon's default allows no host, and that
is the right default: a registry is one line the owner writes, knowing what it opens. A
toolchain is the project's, not the daemon's. What the daemon owes a model is to say
plainly what is there, which is the `workspace` finding above.

## The order I propose

1. **D1 and D2**, the ports. A wrong fact in a result, first.
2. **The server story's first step, and D3:** the `shell` description says how a
   command reaches another's server, a refused loopback connection says why, and a
   background start's `next` is right.
3. **`workspace` says the machine**, and **the call bound becomes 90 seconds**. These
   change the contract's text, so the sentences that change are listed for the maintainer.
4. **D4, D5, D6 and the clause on buffered output:** descriptions and behaviour made to
   agree.
5. **`executable` on `write`, and in `stat` and `list`.**
6. **Loopback the plain way**, as its own piece of work with its own tests.
7. Then the change set (row 7), which brings move and delete.

A tag after 5 or 6, so that the machine's next version carries what this run found.
Nothing changes on the Orb machine until the maintainer has seen this.

## What this run could not say

- One run for each model, at once, with a brief that told them what to try. The counts
  are what happened, not a measure.
- Nothing about a model alone in the workspace, about the four written tasks, or about
  work that needs a branch.
- Nothing about a real build: no toolchain was there to run one.
