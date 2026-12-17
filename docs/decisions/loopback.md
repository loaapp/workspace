# One command's server on another command's loopback

**Written 2026-11-13 by `workspace`. Approved by the coordinator as a plan, on three conditions,
each answered below. It changes what happens inside the confinement, so it is proved by
trying, under bubblewrap, on the runner.**

## What was wrong

Under bubblewrap every command has a network of its own, whose only device is
loopback. A server one command started was therefore not on another command's
`127.0.0.1`. It could be reached, but only through the proxy the environment names,
which carries a request for a port of the workspace to the command that holds it. A
client that ignored the proxy, or was told to (`curl --noproxy`), was refused. Nothing
said so. In the daemon's first real use four models of four tried the plain way first,
and one never found the other (`docs/notes/first-sessions-report.md`). Under Seatbelt
loopback is shared, and the question does not arise.

For a day the tools said how (`v0.6.0`). This makes the plain way work, and the saying
comes out.

## What it does

The helper that runs inside each command's network already does two things: it carries
the proxy's port out to the proxy, and it publishes each port the command binds as a
socket in the command's own directory, `<runtime>/ports/c<n>/<port>.sock`. It gains the
other half: it listens, inside the command's network, on each port the workspace's
**other** commands have published, and passes each connection to that command's
socket (`engine/sandbox/mirror.go`). `curl http://127.0.0.1:8766/` then finds another
command's server as on any machine, with the proxy or without.

- The command is given the workspace's ports directory **read-only**, with its own
  directory writable inside it as before. Its helper connects to the others' sockets;
  nothing is made or removed there.
- It listens on `127.0.0.1`, and on `::1` where the command's network has it, so that
  `localhost` finds the server whichever address a client tries first.
- A port the helper listens on for another command is not published as this command's
  own. Without that, every command would again be said to listen on every port, which
  is the defect `v0.6.0` fixed.
- A port this command's own program already holds is left to it.

## Nothing new is reachable

A command reaches what the workspace's own commands listen on, which the proxy already
carried to it. It does not reach a listener on the machine outside the workspace, nor
another workspace's server: the ports directory it is given is its own workspace's, and
another's is not there to see.

## The three conditions

**1. The two things that were not certain were tried first**, on the runner, before the
rest was written: a Unix socket under a read-only bind can be connected to, and nothing
can be made or removed beside it; and a client that asks for `localhost` reaches a
server on `127.0.0.1` without waiting, with `curl` and with Python's `urllib`, in under
a second. Both held (run 43488711607). The helper listens on `::1` as well all the
same, so that a client need not fall back at all.

**2. The two moments.**

- *A server that has just begun to listen.* The engine learns a process's ports from
  what its helper has published, so `process_wait` answers `listening` only once the
  port is published. A command **started after that answer** has the server on its
  loopback from its first instruction: the helper looks at what is published before it
  starts the command. So "listening" means reachable by the next command, which is the
  first of the two ways the coordinator offered. A command that was **already running** when the
  server began sees it within a quarter of a second, at its helper's next look.
- *A server that has just ended.* The engine removes the command's directory when the
  command ends. A command started after that is refused, as on any machine. A command
  already running holds a listener for up to a quarter of a second more: in that
  moment a connection is accepted and closed at once with nothing sent (an empty reply,
  or a reset), and after it the connection is refused.

**3. The bound, and the cost.** One command's network holds listeners for at most
**64** ports of other commands (`sandbox.MirrorCeiling`). Past that the
lowest-numbered are kept and the rest are reached through the proxy, as every port was
before; nothing fails. A workspace runs at most eight processes at once, so the
ceiling is a guard and not a limit anyone should meet. The look a helper makes before
it starts a command, measured on a Mac: about 0.1 ms with nothing published, about
0.15 ms with one port, about 3 ms with seventy. The test holds the first two under 20
ms.

## What changes for a caller

- Another command's server is at `127.0.0.1:<port>`. The proxy's way still works.
- **A command that binds a port another running command of the workspace holds is told
  the address is in use**, as on any machine. Before, each command's network was its
  own, and two commands could each bind the same port; the second was then unreachable
  by anyone, silently. A command that fails this way carries a line in its result
  saying which process holds the port, and that it can be killed or another port used.
- The `shell` description's sentence about the proxy, and the line a refused loopback
  connection carried, are gone.

## What changes for an embedder

`sandbox.Network.Mirror`, the directory that holds every command's ports directory;
the engine sets it. The helper takes `--mirror`. An embedder's own binary is the
helper, as before, so nothing is to do but take the tag. Arbor's `ws_shell` says how
to reach another command's server through the proxy (its pull request 135): that
sentence comes out with this.

## How it is proved

| Claim | The attempt | Test |
|---|---|---|
| A socket under a read-only bind is connected to, and nothing is made or removed beside it | under bubblewrap | `TestASocketUnderAReadOnlyBindIsConnectedTo` |
| `localhost` reaches a server on the four address without waiting | `curl` and `urllib`, timed | `TestLocalhostReachesAServerOnTheFourAddress` |
| Another command's server is on a command's loopback, from its first instruction, by address and by name | a server in one command, a fetch round the proxy in the next, with no retry | `TestACommandReachesAnotherCommandsServerOnItsLoopback`, `TestOneCommandReachesAnothersServer` |
| A listener of the machine's outside the workspace is not reached | the test's own listener on the machine's loopback | the first of those |
| Another workspace's server is not reached, and its ports are not there to see | a port published under another directory | the same |
| A command cannot make or remove anything where another published | `touch` and `rm` from inside | the same |
| A port another command holds is in use | a bind from the second command | the same |
| What a command mirrors is not published as its own | the second command's directory, after its helper has looked twice | the same |
| A server that ended is refused: at once by a new command, within a moment by a running one | the server is killed and its directory removed, as the engine does | the same |
| The mirror itself: what it takes, what it leaves, the moment after a server ends, the ceiling, the cost | without a confinement, so it runs on every machine | `TestTheMirrorPutsOtherCommandsServersOnLoopback`, `TestTheMirrorIsBoundedAndCheap` |
| A process's ports are still its own | two servers, each said to listen on its own port alone | `TestAProcessListensOnItsOwnPortsAndNoOthers` |
