# Open defects

One row each: what is wrong, how to see it, what it lets a command do and what it does not,
and what would fix it. A row leaves this list when it is fixed, with the pull request that
fixed it in the commit's message.

## B1. Under bubblewrap, a hidden or protected path is masked only where it exists, and not in a pruned directory

**What.** `engine/sandbox` covers a `deny_read` match or a protected name for bubblewrap with a
mount, and a mount names a path that exists. `existing()` (`engine/sandbox/glob.go`) finds them
by walking the clone when a command starts, and

- skips the contents of `node_modules`, `vendor`, `target`, `.venv`, `venv` and `__pycache__`;
- stops after 50,000 entries (`maxWalk`);
- finds only what is there when the command starts.

So a file the policy hides (`*.pem`, `.env*`, a spec's `deny_read` pattern) or protects that
lies in one of those directories, beyond the 50,000th entry, or is created later, is not masked
by the OS rule. Seatbelt does not have this limit: its rule is a regular expression over every path.

**See it.** On Linux with bubblewrap: `mkdir -p vendor/x && echo k > vendor/x/id.pem`, start a
confined command `cat vendor/x/id.pem`: it prints `k`; the same file at the top of the tree is
refused. Likewise `echo x >> vendor/x/.github` for a protected name there.

**What a command can and cannot do with it.** It can read the content of a hidden file in a
pruned directory or past the walk's bound (a vendored key, a `.env` in `node_modules`), and
write a protected name there or in a path it creates. It cannot get that content to the model or
the repository by the workspace's own means: the file tools refuse a hidden or protected path (the
tool layer matches by name, with no walk), `git_commit`, a checkpoint and `git_push` never carry a
hidden path (a push judges every commit), `git_status` and `git_diff` count and do not name it, and
the network reaches only the proxy's allowed hosts. What it can do is print the content in the
command's own output, which the model reads, or send it to an allowed host.

**Fix.** Mask by a rule at the command's start for what matches, and deny by default (an empty
mount) for a pruned directory that holds a match; or document the limit in the tools'
descriptions. Until then `deny_read` under bubblewrap is as strong as the walk.
