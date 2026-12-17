# Workspace

A place for an agent to work on code without living there. The agent stays wherever it
runs and reaches the workspace through a fixed set of tools over MCP (`workspace/1`); a
daemon in the workspace does the work, keeps the secrets and records what happened. One
engine, several users: Arbor (a library in its node), the Workspace daemon (this
repository's, on a machine a person owns) and any other embedder. It holds no agent, no
model and no orchestration.

This file is for a coding agent (or a person) working in this repository. `CONTRIBUTING.md`
is the short form; `README.md` says what the project is and its security model.

## Read first

| File | Why |
|---|---|
| `docs/design.md` | The design: what is decided, and what is open (§11) |
| `docs/workspace-1.md` | The contract, `workspace/1`, and the conformance checker's table |
| `docs/embedders.md` | What the users need from the engine: its face and its seam |
| `docs/practices.md` | How work is done here |
| `docs/README.md` | The index of every document |

## Layout

```
cmd/workspace/     main only: the `workspace` binary (`workspace serve`, `workspace token new`,
                   `workspace conformance`)
cli/               the cobra command tree, by the CLI standard
engine/            the engine: one engine is one workspace (engine.New over a root, a state and a
                   policy). It keeps no record of workspaces and places no repository
engine/files/      the path rules and the file operations
engine/gitws/      git as a subprocess; Place, PlaceAt and Remove put a repository in place and take
                   it away, and CloneFrom makes a plain clone on a branch of the workspace's own (a branch the remote has is refused unless told to open it),
                   for an embedder to call around an engine
engine/sandbox/    the confinement of commands (Seatbelt, bubblewrap) and the sandbox helper
engine/proxy/      the egress proxy
engine/fault/      the engine's error type
engine/state/      what one engine must find again: the state of one workspace, as an interface with a
                   memory and a files implementation under one suite (statetest)
engine/enginetest/ what a test builds the engine from: a clock the test moves, ids in order, a real git
                   over a bare remote, a disk that fails where it is told, and a Fixture that places a
                   repository and constructs an engine over it. An embedder's tests use it too
reaper/            the init a binary becomes as a machine's first process: it runs the binary again
                   as its one child and reaps what it did not start. No engine in it
egress/            the address guard: a general guard the proxy uses, and Arbor imports
tool/              the tool layer: definitions as data, added tools, and the checks every call
                   passes (input and result fit their schemas, a refusal has its parts),
                   and how a text-form result is written
contract/          workspace/1 as data: the tools' definitions, the codes, versions, the text forms.
                   No handler and no engine
toolset/           the contract's tools over one engine: descriptions computed from its
                   configuration, handlers over its typed operations, and the table that says an
                   engine's error as a refusal. Built tool by tool (docs/tool-layer-plan.md)
mcp/               the MCP binding of the tool layer, over the official SDK: transport only
daemon/            the Workspace daemon: the configuration, the token's hash, one engine and its
                   tools served over MCP on loopback, the record of calls, the control routes (save,
                   setup at first use, status; docs/serve.md)
standin/           a stand-in server: the contract's read, write and workspace, and a command runner
                   of its own (standin_shell), for the checker and for embedders. Not the engine
conformance/       the checker: runs against any endpoint; a product, not a test helper
internal/boundaries/  the rules a compiler does not hold: imports, sleeping, skipping, where the clock and
                   randomness are made
internal/testenv/  where a test skips (testenv.Skip): continuous integration sets WORKSPACE_TEST_NO_SKIP,
                   and a skip there is a failure
deploy/            the daemon's systemd unit, an example configuration, the proofs between users,
                   the report of a session from the daemon's record, and the small project the
                   first trial sessions work on (docs/install.md)
docs/              the design, the contract, the decisions (docs/decisions/<topic>.md)
```

## Rules that are easy to break

- **Import nothing of Arbor's, or of any embedder's.** They import this.
- **The tools are written for a model** (`docs/design.md` §4, and the MCP standard it cites):
  a description says what is possible in this workspace; a tool that cannot work is not
  listed; a refusal carries a code, the reason, what is true now and the call that works
  next; output is bounded, paged and declared. The checker fails what breaks this.
- **Bytes never ride a tool call.**
- **The agent does not hold a secret** unless the workspace's owner chose to expose it. A
  secret is never logged, never in a result, never in a refusal, never written to disk by
  the daemon.
- **A standard protocol is never written by hand**: an established library, pinned. Ask
  a new dependency is a decision, and goes in its own pull request.
- **The contract changes in step with its checker**, and by version once it has shipped
  (`docs/workspace-1.md`, `CONTRIBUTING.md`). Everything else has no backwards
  compatibility before release.
- **Clock, ids and randomness are handed in.** Tests never sleep.
- **Never skip or weaken a test.** A test that needs something the machine may lack skips
  through `testenv.Skip`, and on the runner that is a failure.
- **Plain prose** in every document. Never "gateway" for a construct of ours.
- **The licence is MIT** (`LICENSE.md`, copyright Richard Clayton).

## Landing a change

`docs/practices.md`, "Landing a change". In short: nothing is pushed to `main`; a branch, a
pull request, merged when its checks pass. `main` is protected: this holds for a
documents-only change too.

## Commands

```
go build ./...                    build everything
go vet ./...
go test -race ./...               the tests; none sleeps, none needs the network. The engine's need git
                                  and bash; its sandbox tests need bubblewrap (Linux) or Seatbelt (macOS)
                                  and skip, saying why, where there is neither
gofmt -l $(git ls-files '*.go')   must print nothing
go mod tidy                       must leave go.mod and go.sum unchanged
go test ./cli -update             rewrite the golden help files after a meant change
go run ./cmd/workspace conformance --endpoint <url>    run the checker against a server
```

Continuous integration runs the first five and a linux/amd64 build without cgo, as the
one required check, `check` (`.github/workflows/ci.yml`).
