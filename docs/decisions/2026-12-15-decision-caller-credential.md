# A git credential the caller supplies with the call

**Decision · built 2026-12-15 · written by `workspace` · supersedes none.**

The owner has ruled that a token minted for one workspace's repositories, of about an
hour's life, may be released to a workspace host for the operation that needs it, and
that nothing longer-lived is sent. The embedder this is for runs the daemon on another
machine and holds the authorization itself (a GitHub App); it mints an installation
token narrowed to the workspace's repositories and must be able to supply it for one
`git_fetch` or `git_push` without the token ever being in a tool's arguments, the call's
record, a log, a result, a refusal or a file on the daemon's disk. This page records what
was decided and why. The wire is `docs/workspace-1.md` §3.7, the configuration
`docs/serve.md`, and the tests are `daemon/caller_credential_test.go`,
`tool/call_test.go`, `engine/gitws/gated_test.go`, `standin/standin_test.go` and
`conformance/general_test.go`.

## 1. What was decided

- **On the wire**, a key of the call's `_meta`, `run.loa.workspace/credential`, whose value
  is `{remote, token, operations, expires_at}`: the remote's URL, a bare token (sent to
  git as `x-access-token`, as a bare token is from a file), a non-empty subset of
  `git_fetch` and `git_push`, and an RFC 3339 time. It is the second reserved `_meta` key
  of the contract, beside the call's id. It is no argument of any tool.
- **The door moves it.** `tool.NewCall` takes the key out of the call's `_meta`, whatever
  else is wrong with the call, into a field of the call that is not exported, and the
  transport releases it when the call ends. Nothing that logs, hashes, records or repeats
  `Meta` (the id's record, a receipt, the daemon's log line) can see it; the type prints
  and marshals without its token, so that a `%v` of it holds none either.
- **Only `git_fetch` and `git_push` take it.** The tool definition says so
  (`tool.Def.TakesCredential`), and the registry refuses the key on every other tool,
  `req.invalid.params` with `details.field` naming the key, before the tool's arguments
  are read and without repeating the value.
- **The daemon judges it before any git runs**, so a wrong one is refused at once and
  nothing is sent anywhere: the remote must be the workspace's own, the operation must be
  listed, an end that has passed by the daemon's clock is `unavailable.credential`
  (`retry: yes`), and an end further off than `git.caller_credential_max_life` (default
  2h) is refused, the reason saying the most. A call that carries none, to a remote that
  asks, is `needs.credential`, its `next` saying where a credential goes.
- **It is used only when git asks.** The daemon's `Remote.Credential`, the func seam of
  `docs/decisions/secrets.md` §3, answers the call's token, and git is given it by the
  scoped helper over the ask-once pipe of `docs/decisions/git-credential.md` §4. A remote
  that never asks is sent nothing; the value is dropped when the call ends; nothing is
  kept for the next call. The seam is told the operation (`gitws.WithOperation`, set by
  the gated paths themselves) so that the source checks it; where `Source.Secret(ctx,
  Need)` is built this func becomes its adapter, with a `Need` for this remote and that
  operation.
- **A source that cannot answer says why** with an error of its own, and the remote's
  refusal is then that error and not git's words (`gitws`: the credential source's coded
  error is what a failed gated operation returns when git asked).
- **Configuration**: `git.caller_credential: true`, one way to a credential (a fault
  with `credential` or `credential_file`), a fault with `sandbox: none` as a file source
  is, taken only where the listener is loopback, a Unix socket or a platform's front
  door (the listener's rules already hold it, and the daemon has no TLS of its own).
  `git_fetch` and `git_push` are listed as for a file source. On a daemon that takes none
  the key is refused, naming it.
- **The descriptions say it**: the tools' descriptions that said the daemon holds a
  credential the caller never sees say, in this mode, that the workspace holds none, that
  the caller supplies one with the call and where, and that a model without one tells
  its user: the host that runs the model supplies the credential, never the model, which
  cannot set a call's `_meta` and must never put a token in a tool's arguments, a file or
  a command. They are computed from the configuration and fixed for the engine's
  life, within the listing's budget. `workspace` reports no git secret, since the daemon
  holds none.

Added on review (2026-12-15): the credential is judged before a repeated call id is
recalled (`Remote.Check`, `Engine.CheckRemote`), so a repeat with a bad credential is
refused and one with none is answered from memory; git's output is scrubbed of the
credential in hexadecimal and the other base64 alphabets as well, for every source; a
token with any Unicode space or control character is refused, not trimmed; and the
checker offers the key to changing tools that need an argument as well.

## 2. Why this and not another way

- **Not a tool argument.** A tool's arguments are the model's: they are in the model's
  context, in the client's transcript and in the daemon's own validation errors. A
  credential beside the call is the embedder's, between it and the daemon. That is why
  the contract's "no tool takes one" stays true, and why §8 now says "in its arguments".
- **Not a call from the daemon.** §2 says the server sends no request to the client and
  asks for no input in the middle of a call. A daemon that fetched a token would need to
  know whom to ask and how to authenticate, and would hold a longer-lived credential of
  its own to do it. Here the caller brings what it minted.
- **Not sealed.** `docs/decisions/sealing.md` was withdrawn because sealing served a
  hand-over beside the endpoint from a remote source. This credential rides the call's
  own request, on a path the daemon takes only where it has no TLS of its own to depend
  on and a front door or the machine's own boundary protects the hop; it ends within
  the hour, narrowed to the workspace's repositories, held in memory for one call and
  written nowhere. Nothing that lasts is on the wire, so a seal has nothing to protect.
  Where a hop could carry it in the clear the daemon does not take it, which is
  better than sealing it.
- **Not stored.** A token kept between calls is a stored secret, and the rule that a
  stored secret is never sent to a workspace host stands. The exception is exactly one
  token for one call.
- **Judged before git, and again when git asks.** Before, so that a wrong credential is
  refused with a precise reason and nothing is sent to a remote; when git asks, because
  the operation is then the one that is asking, which is the check the seam is for.

## 3. Where the token can and cannot be found

The test that holds this (`TestACredentialIsNeverInLogResultRefusalOrReceipt`) makes
calls that succeed, are refused for each reason and repeat an id, then looks, for the
token and its base64, hexadecimal and URL-encoded forms (the checker's own,
`conformance.Forms`), at every answer, the list of tools, the daemon's log, and every
file under the workspace, the daemon's data and their parent. The token is, while a call
runs: in the memory of the daemon, in the pipe to git when git asks, and in the request
git sends to the remote. It is not in git's arguments, its environment, the repository's
configuration, a URL, a result, a refusal, a receipt, a log line or a file.

What is not proved: that git's own process memory and the kernel's pipe buffer are never
read by something else on the machine (the confinement proof of `docs/serve.md` covers
commands, not a user with the daemon's rights); and that a remote that echoes a
credential back in an error body is scrubbed in every form it might choose (git's output
is scrubbed for the token, its base64 and its URL-encoded form, as before).

## 4. What it left out

- `Source.Secret(ctx, Need)` is not built; this uses today's func seam.
- A credential for any operation but the two git ones, and any tool but those two.
- SSH remotes, as for every credential here.
- A shared cache of one caller's tokens across calls: none, on purpose.
