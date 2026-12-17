# How work is done here

These are the practices this repository follows. Most were learned on Arbor, the runtime
that embeds the engine, and are stated here so this project does not have to learn them
again. `CONTRIBUTING.md` is the short form for a contributor.

## Standards

The tools this project serves follow an MCP standard of the Loa project (a model is the
caller; say what is possible, make a refusal an answer, never flood; the rules are cited
in the contract as "rule n.n"), and the `workspace` binary follows a CLI standard (one Go
binary, cobra, `noun verb`, the record verbs `list get set add rm`, `--json`, the exit
codes, `--yes`). The two standards are not yet published; the documents here cite them by name and
say what they need. No secret is ever committed, and the licence is MIT (`LICENSE.md`).

## Design

- **A decision is the maintainer's** when it changes what the product does or what a
  caller of the contract sees. Bring a recommendation that can be answered with a yes, and
  push back, with the alternative, when a decision looks wrong.
- **Documents are plain prose.** No slogans for headings. Say what is decided, what is
  proposed and what is open, and keep them apart. Where a document and the code disagree,
  the code wins and the document is fixed.
- **Never "gateway"** for a construct of ours.

## Code

- **Go**, idiomatic: small interfaces defined by the consumer, errors wrapped with `%w`,
  `context.Context` first and carrying only identity and trace, `slog` only, no
  package-level mutable state.
- **One error type**: a code (hierarchical, dot-separated, matched by prefix), a plain
  reason, details, whether a retry may help, the cause. Transport status is decided only at
  the edge. The engine has its own; it does not import Arbor's.
- **Clock, ids and randomness are handed in.** No `time.Now()`, no generated id and no
  `math/rand` outside `main` and the test helpers.
- **A standard protocol is never written by hand.** MCP, TLS, HPKE, WebSocket, OAuth: an
  established library, fetched and pinned. A hand-written one is allowed only to inject
  faults in a test.
- **Few dependencies.** The engine is copied into every hosted sandbox image, so its size is a
  feature.
- **This repository imports nothing of Arbor's**, and nothing of any embedder's. They
  import it.
- **No backwards compatibility before release.** A changed shape is changed everywhere in
  one change: no alias, no "read the old form if present", no migration of data nobody
  has. The contract is the exception: it changes by version.

## Tests

- **Test first.** Write the behaviour as a test, see it fail, make it pass.
- **Never skip, weaken or force a test** to get past a failure. If a contract changed, say
  so and ask.
- **Tests never sleep** and never measure the wall clock. A test that passes locally and
  fails on a loaded runner is a test that waits on time; the fix is the test (a clock that
  is advanced, a fact that is waited on), never a longer wait.
- **Every abstraction has an in-memory implementation that models failure**, and one
  contract suite run against it and the real one. A difference between them is a defect in
  the abstraction.
- **The conformance checker is a product**, not a test helper: it runs against any
  endpoint, from the command line.
- Add tests freely where coverage is thin.

## Landing a change

- Nothing is pushed to `main`. Work on a branch, open a pull request, and let it merge when
  its checks pass.
- Before pushing, run what is cheap and local: build, vet, and the tests of the packages
  you changed with `-race`.
- A pull request's description says what changed for a caller: a contract, a tool, a
  command, a served shape.
- Whoever's merge turns `main` red fixes it first.
- Never force a push to a branch someone else works on.
- `main` is protected: a documents-only change goes by a pull request too. The required
  check is `check` (`.github/workflows/ci.yml`).

## Things never done

- Never commit or print a secret or a token.
- Never run a broad process kill (`pkill`, `killall`); stop what you started, by its id.
