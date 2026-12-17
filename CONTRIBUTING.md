# Contributing

Thank you for looking. Workspace is a small project with one maintainer, and a change is
easiest to take when it is small and comes with a test.

## Build and test

You need Go (the version in `go.mod`) and git. The engine's confinement tests need
bubblewrap 0.8 or later on Linux, or Seatbelt on macOS (where they run as they are).

```
go build ./...
go vet ./...
go test -race ./...
gofmt -l $(git ls-files '*.go')   # must print nothing
go mod tidy                       # must leave go.mod and go.sum unchanged
```

No test sleeps, needs the network or reads the wall clock. A test that needs a tool or a
sandbox the machine lacks skips through `internal/testenv`; where `WORKSPACE_TEST_NO_SKIP=1`
is set (as in CI) a skip is a failure. If a test fails, the fix is the code or, when the
test itself was wrong, the test with the reason said; never a skip or a weaker assertion.
`go test ./cli -update` rewrites the golden help files after a change to a command meant.

## What a change should keep

- Write the test first, see it fail, make it pass.
- Imports are policed by `internal/boundaries`: this module imports nothing of Arbor's, and
  neither the clock, randomness nor ids are made inside the engine (they are handed in).
- A standard protocol (MCP, TLS, WebSocket, OAuth) is never written by hand: use an
  established library. New dependencies need a reason; the engine is small on purpose.
- Documents are plain prose. Where a document and the code disagree, the code wins and
  the document is fixed.

## The contract

`workspace/1` (`docs/workspace-1.md`) is what a caller of any Workspace sees: the tools,
their arguments, their results and their refusals. A change to it, however small, is a
change for every server and client of it, so open an issue first and say what a caller sees
differently and why. Before the first stable release the contract is edited in place by the
maintainer, and the conformance checker (`conformance/`) is changed in the same pull request
so that it fails what the contract now forbids; after it, a contract changes only by a new
version. A pull request that changes what a caller sees without changing the contract and
the checker together will be asked to.

## Pull requests

Branch from `main` and open a pull request. The description should say what changed for a
caller, a configuration or a command. **Pull requests from outside the project's own
organisation run no CI until a maintainer approves the run**, since the workflows execute
code. Expect a maintainer to read the change before approving it; run the commands above
locally first.

For a security problem, do not open a pull request: see [SECURITY.md](SECURITY.md).

By contributing you agree that your contribution is licensed under the repository's
licence (MIT, see [LICENSE.md](LICENSE.md)).
