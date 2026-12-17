# The MCP library for Go

Written 2026-11-12 (W2). A standard protocol is never written by hand here, so the MCP
binding and the conformance checker stand on an established library. This page records
the choice, what was tried, and what the trial showed about the protocol that the
contract (`docs/workspace-1.md`, W3) has to follow.

## The choice

**`github.com/modelcontextprotocol/go-sdk`, at v1.8.0.** It is the official SDK,
maintained in the protocol's own organisation. It is pinned in `go.mod` with the first
code that imports it (W4).

Reasons, in order of weight:

1. **It tracks the protocol.** v1.7.0 brought full support for revision 2026-07-28, the
   current one, and v1.8.0 (2026-09-14, the latest) keeps it. It also speaks 2025-11-25,
   2025-06-18, 2025-03-26 and 2024-11-05, so an older client still connects. The
   repository carries the protocol's conformance client and server.
2. **Arbor already pins this version.** `arbor/go.mod` has v1.8.0, so Loa has one MCP
   library, not two, and the module and everything it needs are already in this
   machine's module cache. Nothing has to be fetched for W4.
3. **It has what the contract needs** (the table below), each checked in its source or
   by running it.
4. **It is small enough.** A server of four tools built with it is 8.4 MB stripped
   (12.5 MB not), with nine modules in the binary, none of them cgo.

The other established library, `github.com/mark3labs/mcp-go` (v1.5.0, community
maintained, the older and more widely imported of the two), was compared from its release
notes and README and not built. Its release notes name revision 2026-07-28 from v1.0.0;
its README still names 2025-11-25. It would do the work. It loses on reasons 1 and 2: it
follows the protocol where the official SDK is written beside it, and choosing it would
give Loa a second MCP library. Its session-specific tools are a feature the contract must
not use (the list of tools does not vary by caller).

## What was compared

| Need | The official SDK, v1.8.0 |
|---|---|
| The current protocol revision | 2026-07-28, and four older ones |
| Streamable HTTP | `NewStreamableHTTPHandler` hands back an `http.Handler`; no listener of its own, which is the engine's rule |
| stdio | `StdioTransport` |
| Declared output schemas | `Tool.OutputSchema`; the typed `AddTool` checks every result against it before it leaves, which is rule 5.2 of the MCP standard |
| Tool hints | `ToolAnnotations`: read-only, destructive, idempotent, open-world |
| Pagination of the tool list | `ServerOptions.PageSize`, with a cursor |
| Tools registered at run time | `Server.AddTool` and `RemoveTools`, with a raw handler or a typed one |
| Progress while a call waits | `ServerSession.NotifyProgress`, sent on the response stream of the call |
| A stable order | the list comes back sorted by name |

Its known rough edges that touch us (from its own `docs/rough_edges.md`): the read-only
and idempotent hints are plain booleans, so `false` is always sent, never left out; and
an invalid tool name is logged, not refused. The tool layer here checks names itself.

## What the trial showed

A probe server of four tools was built against the cached module and driven by Claude
Code 2.1.311 over stdio and over streamable HTTP, asking the model to quote what it
received. The probe is not kept; W4's stand-in replaces it.

**The current protocol has no session.** Revision 2026-07-28 removed the session header
and the opening handshake. Every request carries its protocol version; a server keeps
state across calls only by handing out a handle that later calls name. The SDK serves
this revision over HTTP only when its handler is set stateless. So §5 of the design is
right that "MCP has no session", and an earlier reading of it was wrong
to call that inaccurate: it describes the older revisions. The contract assumes no
session.

**The tool list may not vary by connection**, and should come in a stable order, by the
protocol's own text. That is rule 1.3 of the MCP standard, now with the protocol behind
it.

**A broken response loses the call.** The same revision removed resuming a stream. A
client whose connection drops sends the call again as a new request. This is the
protocol's own reason for the optional call id the engine remembers (A9 of the note).

**What a client hands its model** (A8 of the note). Claude Code, on both transports:

| The result carried | The model saw |
|---|---|
| Text and a structured part that differ | the structured part, as JSON; the text was dropped |
| A structured part and no text | the structured part, as JSON |
| A refusal (`isError`) with text and a structured part | the text only; the structured part was dropped |
| A call of eight seconds with progress each second | the result; the call was not cut |

One client was measured: Claude Code 2.1.311. Codex, Gemini CLI and OpenCode are not
installed on this machine, and the protocol's text still asks a server to repeat a
structured result as text for clients that read only text. So "structured on success,
text on a refusal" is the case the contract must be safe under, not a promise about
clients: a result must also be whole for a client that reads only the text.

**Long text: raw, or inside a structured result** (asked by the coordinator). A second probe
served one file of 610 lines, written to be awkward (regular expressions, escaped quotes,
backslashes, tabs, curly quotes), through a `read` tool in three forms, with an `edit`
tool that needs the old string exactly once and logs each attempt. A model (Claude Code's
`haiku`) was asked for eight edits described by intent, six runs for each of the first
two forms.

| The read's result | Edits right | Edit calls refused | Output tokens, mean | The file as the model got it |
|---|---|---|---|---|
| Structured, the numbered lines as one string | 48 of 48 | 2 of 50 | about 5,900 | 29,867 characters: every newline, quote, backslash and tab escaped (2,945 escapes) |
| Text only: a one-line header of facts, then the numbered lines raw | 48 of 48 | 0 of 48 | about 4,300 | 26,920 characters |
| The facts structured, the lines raw as text beside them | none: the model was handed the facts and never saw the file | | | |

What it shows, and how far: both forms ended with every edit right, so the escaped form
does not break editing for this model. Raw text was never refused, cost about a quarter
fewer output tokens and is a tenth smaller to carry on every later turn. Six runs of one
model on one file is thin, and the difference in refusals (2 against 0) is within chance.
The third row is not thin: with this client, long text beside a structured part does not
reach the model at all, so "facts structured, text raw" cannot be done in one result.

**A silent response is not kept alive** (asked by the coordinator). A call of eight seconds over
streamable HTTP, from a caller that asked for no progress, sent nothing at all until its
result: no headers, no bytes, for the whole eight seconds. The SDK has no timer on a
call's response stream; its `KeepAlive` option is a ping between sessions, which the
current revision no longer has. A proxy that cuts a silent response at 30 seconds would
cut such a call.

It can be done outside the SDK. A wrapper of about sixty lines around the SDK's handler
was tried: when a call's response has been silent for three seconds it opens the
response as an event stream and writes a comment line (`: waiting`), and again every
three seconds, under a lock shared with the SDK's own writes. The raw response then
showed bytes at 3 and 6 seconds and the result at 8; a call the SDK answers at once (an
unknown tool) was unchanged; and Claude Code read results through it as before. A
comment line is something a client must ignore by the event-stream format, and the SDK
writes one itself in another place. The wrapper does commit the response to a stream
before the SDK has chosen, which is safe only while the SDK answers calls as streams
(its default, and what the engine would set).

**Decided with the coordinator (2026-11-12): the HTTP binding keeps a response alive this way.**
It is within the rule that a protocol is never written by hand: a comment line is the
event-stream format's own, and nothing of MCP is composed. Two conditions:

- A test pins the assumption. It fails if the pinned SDK ever answers a tool call as
  anything but an event stream, so a new version cannot quietly produce a response the
  wrapper has already committed to the wrong form. The wrapper never turns an answer
  that is not a stream into events; it fails closed.
- It is the embedder's setting, on by default for the HTTP binding, and it is a
  workaround, to be retired when the SDK offers its own. Asking the SDK's maintainers
  for one is a public post under the maintainer's name, and so theirs to decide; nothing has
  been filed.

## What follows for the contract

Recommended, for W3 to state and the coordinator to confirm:

1. **A result is its structured part.** The text beside it is that same JSON, serialised
   once, as the protocol asks. A client that reads the structured part drops the text; a
   client that reads only text gets the same data. No model is handed both by a client
   that follows the protocol, and the cost of the copy is bytes on the wire, bounded by
   the result's own bound. A prose rendering beside a result (standard 5.1) is not worth
   writing: the one client measured never shows it to the model.

   **The exception, proposed: the tools whose result is long text** (`read`, `shell`'s
   output, `diff`, `grep` in its content mode). In the tool layer their result is
   structured and declared like every other, which is what Arbor in process and an
   embedder's wrap receive, and what an interface renders. Over MCP the binding sends it
   as text only: one header line of the facts in a fixed form the contract states (the
   path, the version, the range, whether it was cut and how to get the rest), then the
   text raw. No structured part is sent for these, because a client that prefers it
   would hide the text. The checker parses the header and holds it to the declared
   facts. The measurement supports this on cost and does not oppose it on accuracy; it
   needs rule 5.1 of the MCP standard to allow a declared text form for a named few
   tools. If the rule is not changed, the first paragraph stands for every tool, and it
   works.
2. **A refusal's text is the whole refusal**: the code, the reason, what is true now, the
   next call, and whether a retry may help, in a fixed plain form a model reads. The
   structured part carries the same fields for a client layer, such as Arbor's module
   acting on a "needs" refusal. The checker holds both parts to the four fields and to
   agreeing with each other.
3. **A waiting call sends progress** on its own response stream and is bounded at 25
   seconds (A10).
4. **The engine's HTTP handler is stateless**, and serves the older revisions too.

Not used, and noted so nobody reaches for them without a decision: the protocol's way for
a server to ask for input in the middle of a call (a result of type `input_required`,
answered by a retry) and its tasks extension for long work. The first could one day carry
an approval to a person at the client; the engine refuses instead (A5), which works with
every client.

## Sources

- The SDK's source and documents at v1.8.0, in this machine's module cache.
- [The SDK's releases](https://github.com/modelcontextprotocol/go-sdk/releases)
- [The protocol's changes in 2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/changelog)
- [The protocol on tools, 2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/server/tools)
- [mcp-go's releases](https://github.com/mark3labs/mcp-go/releases) and its README
