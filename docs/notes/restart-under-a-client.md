# A daemon restarted under a connected client

**Written 2026-11-13 by `workspace` for the coordinator, who asked for a note before any code.
What happens today, what was tried, what could not be established, and what I
propose.**

## What was seen

The owner's tester session was connected to the daemon on the test machine when the
daemon was upgraded from `v0.4.0` to `v0.6.0` and restarted. After it:

- the session still held `v0.4.0`'s list of tools and its descriptions; fetching the
  list again in the client gave the old one;
- `workspace` and `stat`, whose results had gained fields, were rejected **by the
  client**, which checks a result against the output schema it holds ("must NOT have
  additional properties"). The results never reached the model;
- tools whose result is text, or whose shape had not changed, went on working, with the
  old descriptions.

Nothing told the client that the server behind the address was another one.

## What the daemon does today

It keeps no session. The MCP binding is set stateless (`mcp/mcp.go`), on purpose
(`docs/decisions/mcp-library.md`): the SDK then neither reads nor sets
`Mcp-Session-Id`, and serves every request on its own. That follows the protocol's
direction: SEP-2567, merged and marked final for the 2026-07-28 release candidate,
removes sessions and the header, and says that with them gone a client may cache the
list of tools for a deployment.

So there is no old session for a new daemon to refuse, and no standing stream to send
a notification on. A restart is invisible. **This is the cause on the daemon's side.**
What that SEP says a client should do when the server behind one address is replaced
by another, I could not find in it; the page I read does not address the case.

## What was tried

A throwaway server with two versions of its list (the second adds a field to a result
and adds a tool), restarted from the first to the second in the middle of one Claude
Code session (2.1.311, print mode), on the Mac.

- **Stateless, as the daemon is.** The tester's finding, reproduced exactly. After the
  restart the client called the tool, rejected the result against the first version's
  schema, did not have the second version's new tool, and still quoted the first
  version's description. The server saw one request after the restart and answered it.
- **With sessions** (the SDK's other mode, so that the restarted server answers 404 to
  the old session, which the protocol's older revisions say makes a client start
  again). **Not established.** The restarted server did answer 404 to the client's
  standing request, twice. But in this mode Claude Code connected to my throwaway
  server and showed the model no tools at all, before the restart as well as after, so
  there was nothing to call and I could not see what the client does with a 404 on a
  call. I do not know why it listed none; it is the throwaway's fault or the mode's, and
  I stopped there and did not build round it.

So what is known: a stateless server restarted with another list leaves this client
stale and breaks the tools whose results changed. What is not known: whether a 404
makes this client start again.

## What should be true

A daemon that starts with another contract or another list than a caller holds does
not let that caller go on as if nothing changed. Rule 1.3 allows neither silence nor a
list changing under a caller; a restart is the server's doing, and must be said by a
means the protocol has.

## What I propose, in order

**1. Say it, now** (documents; in the same pull request as this note):

- `docs/install.md`: an upgrade ends every caller's session. After one, each client
  reconnects, with how for Claude Code.
- The contract's notes: a client may hold the list for the life of its connection; a
  server that is upgraded is another server, and its callers start again. And why a
  shape is never changed in place once a version has shipped (rule 5.4): a result that
  gains a field is refused by a client that checks strictly, as this one does.

**2. Find out what this client honours, before choosing a mechanism.** Two means exist
and neither is proved against Claude Code:

- *The notification that the list changed*, sent on the response to a call. A stateless
  server can send a notification in the context of a request. The daemon could declare
  that its list may change and, for a while after every start, send that notification
  with each call's answer: a caller that connected before the start then fetches the
  list again, and one that connected after pays one extra fetch. To try: whether Claude
  Code fetches the list again when the notification arrives that way.
- *Sessions*, so that an old one is refused with 404. It goes against the protocol's
  direction and against `docs/decisions/mcp-library.md`, and the one trial of it showed
  this client no tools. I would take it only if the first does not work.

I would try the first with a throwaway server, as above, and come back with what the
client did. A day at most. If it works it is small: a flag on the binding and a clock.

**3. Make a stale caller's failure readable in the meantime.** Not possible from the
server: the result that the client rejects never reaches the model, and the server
cannot know the client is stale. This is why 1 matters now.

## The trial of the notification (added 2026-11-13, later)

the coordinator asked for the trial in 2, bounded at a day. It ended sooner, at the library, and
that is its answer.

| Question | Answer |
|---|---|
| Can a stateless server send the list-changed notification with a call's answer? | **Not through the library.** The SDK sends that notification by itself when a server's tools change, on a standing stream: the session's own, under the older revisions, or a stream the client opens to listen (`subscriptions/listen`), under the revision without sessions. It has no way to send it on the response to a call. A stateless server has no standing stream of the first kind: it answers the client's request for one with 405 |
| Does Claude Code (2.1.311) open the listening stream? | No. Against the stateless throwaway its only request beside its calls was the older `GET`, answered 405, at the start and again after the restart |
| So does Claude Code fetch the list again after a restart of a stateless server? | No, by anything the server can send through the library. Seen, not inferred: the restarted server received one call and answered it, and the client still held the first list |
| Does it accept the new shapes then? | No. A result with a field its held schema does not allow is rejected by the client |
| What does the model see in that turn? | "Structured content does not match the tool's output schema: data must NOT have additional properties", in place of the result. Nothing says the server changed |
| Would it fetch the list again on a notification sent on a standing stream? | **Not established.** That needs sessions, and with sessions this client showed the model no tools at all against my throwaway (above) |
| Another client | None tried. I have none to hand that keeps a connection across a restart and costs nothing; our own checker connects anew each run |

To send the notification on a call's answer the daemon would have to write the
protocol's frames by hand beside the library, which this repository does not do. So
the answer is the documented one, with the two cheap aids:

- **Upgrades, and any restart that changes the list, end sessions: clients reconnect**
  (`docs/install.md` §10a).
- **The daemon says so at the start that changed it.** It keeps what its last start
  listed (each tool's name and a digest of its definition, in its data directory) and,
  when this start's differs, warns in the log, naming the tools added, removed and
  changed, that clients connected before must reconnect. That is where an owner is
  looking after an upgrade or a change of configuration, and it covers a list that
  changed by configuration alone, which the version does not show.
- **The server's version in its first answer** is the build's already (`v0.6.0` on the
  test machine), for a person who looks at a client's list of servers.

**Since then: the result schemas are published open** (rule 5.2a,
`docs/workspace-1.md` §3.1). The failure above was a client holding the older, closed
schema of a tool whose result had gained a field. The daemon now lists each result
schema with the closing removed, and holds its own results to the closed one as before.
So from the first upgrade *after* this one, a client connected across it takes the
results that gained fields. It does not help the upgrade that brings it: a client
connected to an older daemon holds closed schemas until it reconnects. And it does
nothing for descriptions, which a connected client keeps: after an upgrade a session
is still started again to read what the tools now say.

What to watch: when clients take up the revision without sessions they will open the
listening stream, and the library will then carry the notification with nothing more
from us but declaring that the list can change. The daemon would declare it then, and a
client connected across a restart would lose its stream and listen again. Whether a
client fetches the list when it listens again is the thing to try at that time.

## What an owner does today

Upgrade, then reconnect each client. On the test machine the tester's session was
reconnected by the owner; whether that alone gave it the new list is being reported by
that session.
