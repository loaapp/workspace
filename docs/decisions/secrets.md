# Secrets: where one comes from, how it is used, and the rules of an attach

**Proposed by the Workspace project on 2026-11-14 for the coordinator and the edge; answered the
same day by the edge (E1 to E8) and by the coordinator (C1 to C6). Decided except where
marked "open". Still nothing built, but for one defect, fixed by pull request 117 (§3, §9
step 0), and the contract's text (§9 step 1).**
Read against `main` at `8d64533`, the answers on a hosted sandbox's secrets, and the hosted service's own
design of its secrets (its egress list and its witness). The answers by number are at the end.

## 1. Ruled before this page

All of 2026-11-14, by the maintainer (point 12) and the coordinator:

1. The engine owns how a secret is used; where it comes from is one small Go interface.
2. A secret is attached to a request over HTTPS only, with no exception, not for
   loopback either (in the engine's proxy loopback reaches the workspace's own
   processes). The engine attaches nothing; its plain-HTTP attach was removed (pull
   request 112).
3. In a hosted sandbox an attached secret is attached at the edge, the one exception to 1, by
   the contract's rules and held by the same cases; the edge first, the engine's own
   attach when a Workspace daemon needs one.
4. The rules and cases are the contract's; the runner is in the checker and is given the
   address of a witness, which is the edge's (built, not deployed; the maintainer approves).
5. One policy format, the contract's, in a template and a daemon's configuration.
6. Sealing: withdrawn for a hosted sandbox; for a daemon "decided, for a remote source, none yet" (withdrawn altogether on 2026-11-14, `docs/decisions/sealing.md`).
7. A value is set from a command line reading a file, never through MCP.
8. The direction: `Source.Secret(ctx, Need) (Value, error)`, two errors, nothing lists.

## 2. The words

**Decided** (E1):

| Way | `workspace` says (`secrets[]`) | Who uses the value, where | A command sees it |
|---|---|---|---|
| `exposed` | `name`, `how`, `variable` | the command, in its environment, inside the confinement or the machine | yes |
| `gated` | `name`, `how`, `hosts` | the attaching party, on HTTPS requests to its hosts, matched by host alone: the engine's proxy (not built), the edge outside the machine | no |
| `git` | `name`, `how`, `operations` | git's own requests for the remote. The engine hands the value to its gated git through the scoped helper, and nothing is matched. The edge attaches a minted token only to git's requests for the repositories its entry names, matched on host, repository path and service (`upload-pack` for `git_fetch`, `receive-pack` for `git_push`); which of git's requests from the machine that may be is open (Still open, 3) | no |

`gated` replaces the contract's `proxied`, which goes. `git` is named for its use;
"minted" stays the edge's word for how its source makes the value (`provider`).

A contract change, before release: `proxied` leaves §6.1's enum and `git` joins. `main`
now reports the remote's credential (pull request 114) as `how: "gated"` with
`operations`, named by the remote's host because the owner gives it no name; under this
page it becomes `how: "git"`, named by the policy's `name`.

## 3. The interface

**Decided**, in `engine/secret`, which imports nothing of the engine: like `engine/state`,
an interface, an in-memory implementation that models failure, and a suite
(`sourcetest`). Not top-level like `reaper`, which runs before any engine; a source is
part of the engine's face, handed in as `engine.Config.Source`.

```go
type Source interface {
	Secret(ctx context.Context, n Need) (Value, error)
}
type Need struct {
	Name        string // the secret's name in the policy
	Use         Use    // UseEnv, UseGit, UseRequest
	Operation   string // UseGit: "git_fetch" or "git_push"
	Destination string // UseGit: the remote's URL, no user; UseRequest: host:port matched
}
type Value struct {
	Text    string
	Expires time.Time // zero: none known
}
var ErrNotFound    // not there, or not granted for this use: the owner acts; no retry
var ErrUnavailable // the source cannot be reached now: a retry may help
```

`Operation` takes the tool names, so one vocabulary runs from policy to `workspace` to
source. `Need` carries no identity: a source belongs to one engine, which is one
workspace, and an embedder with many makes one for each.

**Today's seams** become adapters first, with no change of behaviour (§9):

| Today | Becomes |
|---|---|
| `Config.Secrets(ctx, ref)` for a `Policy.Env` value `IsSecretRef` marks (`childEnv`, at each command's start) | `Need{Name: ref, Use: UseEnv}`; when §4 lands, an `exposed` entry, `Env` literals only, `IsSecretRef` gone |
| `Config.Secrets(ctx, Policy.Auth)` for a placed workspace's push (`credential()`, Arbor's) | `UseGit`, `git_push`, the clone's remote; `Auth` becomes a `git` entry |
| `Remote.Credential(ctx)` for a gated fetch or push (the daemon's) | `UseGit` with the operation, which it is not told today and the engine knows, and `Remote.URL` |

**`Expires`**: a value already expired by the engine's clock is not used and is
`ErrUnavailable`. The engine caches nothing between uses; a source that holds a value
(the edge's five minutes) holds it itself.

**How long the engine holds a value:**

| Use | Decided | The code |
|---|---|---|
| Exposed, foreground | until the call answers | so |
| Exposed, background | until the process has ended and its output is kept redacted | **fixed** by pull request 117 (C3): the values stayed in `process.secrets`, in `live.procs`, which is never pruned, so for the engine's life. The fix comes with a test that reads the map after the process ends |
| Git | one operation | so (`gitws.gated`) |
| Gated | one request | not built |

**A refusal** (C2) says the engine's words and the error's kind, never the source's text,
which goes to the log only. The three paths of today become one: an unresolved exposed
reference drops the error, `credential()` prints `err.Error()` verbatim, and a gated
fetch's error is logged by the daemon while the refusal carries git's words. An error of
neither kind is `ErrUnavailable`, logged.

**Codes** (C1, a contract change): `ErrNotFound` is `needs.credential`, retry no;
`ErrUnavailable` is the new `unavailable.credential`, retry yes. **Refused values**:
empty; past 16 KiB; for git and a request, any CR, LF or NUL. **Deadline**: the call's,
at most 10 seconds, then `ErrUnavailable`. **Concurrency**: a source is safe for
concurrent use. **Nothing lists**: `workspace` reports names from the policy.

**The embedder's promises**, as `sourcetest` holds them against any implementation and
the in-memory one:

1. A granted need is answered with a value that is not empty.
2. An unknown name is `ErrNotFound` (`errors.Is`), and so is a known one asked for a use or
   destination not granted.
3. An unreachable store is `ErrUnavailable`, never `ErrNotFound`.
4. No error's text holds the value or its base64, hex or URL-encoded forms, over every
   failure the implementation can be driven to.
5. A done context is answered at once, wrapping it.
6. A hundred concurrent asks under `-race` all answer.
7. A value set again is answered after the source's stated hold time, on a clock the suite
   moves; a deleted one is then `ErrNotFound`.

Beyond a suite: a source logs no value, keeps none past its time, writes none to disk.

**The daemon's file source** (C4, first): a directory, `secret_store`, one file a secret
named by it, each looked at on every reading as `daemon/credential.go` looks at the
credential file: regular, not a link, owned by the daemon's user or root, `0600` or
`0640` to its own group, in a directory nobody else writes; outside the root and the data;
refused with `sandbox: none`.

**The keychain** (C4): after two things are tried, and not before. First, whether
`security add-generic-password` can be given the value other than as an argument; if it
can only take it as an argument, which `ps` shows, **there is no keychain source on
macOS** until there is a way `ps` cannot see, and no workaround is built. Second, whether
a confined command, as the daemon's user, can ask the same keychain. Libraries
(`zalando/go-keyring`, which runs `security` itself; `keybase/go-keychain`, which needs
cgo; `99designs/keyring`) would come through the CI maintainer. `secret-tool store` on Linux reads
its input, but a headless machine, the first deployment among them, has no keychain.

**The commands**, by the CLI standard: `workspace secret set <name> --from-file <path>`
(`/dev/stdin` is a path), `workspace secret rm <name> --yes`, and `workspace secret list`
(names in the store, and whether the policy names each). `set` writes a temporary file in
the store and renames it, `0600`, owned by the daemon's user, replacing a value there (no
versions); the daemon reads at each use. This squares with "never written to disk by the
daemon": the serving daemon has no path that writes one, and a test holds it; `secret
set` is the owner's process copying the owner's file into the owner's store, though the
same binary.

## 4. The policy's format

**Decided** (E2, and checked by the edge). A list of entries, at most 20:

| Field | Type, bound | Way | Refused |
|---|---|---|---|
| `name` | 1 to 64, `[A-Za-z_][A-Za-z0-9_.-]*` | all | a name twice |
| `way` | `exposed`, `gated`, `git` | all | another |
| `env` | a variable's name, at most 64 (`MaxEnvName`) | exposed | missing; reserved; also a literal of `env`; two entries |
| `hosts` | 1 to 10, each at most 260 (`MaxHost`) | gated | outside the grammar |
| `header` | default `authorization`, at most 64 | gated | not an RFC 9110 token; `host`, `content-length`, `transfer-encoding`, `connection`, `upgrade`, `te`, `trailer`, `keep-alive`, `proxy-*`; one host and header in two entries |
| `prefix` | at most 64 printable ASCII (`Bearer `) | gated | a control character |
| `operations` | a subset of `git_fetch`, `git_push` | git | another; two `git` entries |
| an embedder's key | an object under a reverse-DNS key (`run.loa.edge`) | all | a key neither the contract's nor dotted |

A field for a way that does not take it is refused. Each refusal names the entry, the
field and what it must be, every fault at once, as `Policy.Validate` does.

**What is matched.** For `gated`, the destination's host and port alone: not the path,
not the method; only the header is set. For `git` in the engine, nothing: the value goes
to the gated git through its helper, scoped to the remote. For `git` at an embedder that
attaches it, the embedder's own rule under its key: at the edge, the host, the
repository's path and the service, for the `repositories` it names.

**`hosts`.** A name, or `*.` and a name, either with `:port`.

- Compared without regard to case and to a trailing dot, on both sides.
- At least two labels, each letters, digits and inner hyphens; the last letters only or
  `xn--`. So `localhost`, `1.2.3.4`, `[::1]`, `0x7f000001` are refused: an address
  literal is never a host of a rule.
- ASCII only: a non-ASCII name is written as its `xn--` form, and the refusal says so.
- `*.example.com` matches a subdomain at any depth, never `example.com`,
  `notexample.com` or `api.example.com.other.test`; at least two labels after `*.`. A
  server may refuse more: the edge refuses a suffix over a public suffix, and Loa's own
  hosts.
- Without a port, 443 only; with one, that port only.

**In a daemon's configuration.** Today `env:` holds literals and `git:` holds `remote`,
`credential_file` and `push` (`daemon/config.go`). Decided (C5):

```yaml
env: {COREPACK_HOME: /opt/corepack}              # unchanged: literals
git:
  remote: https://github.com/example/scratch.git
  push: branch                                   # needs a git entry with git_push
secret_store: /etc/workspace/secrets
secrets:
  - {name: SCRATCH_TOKEN, way: git, operations: [git_fetch, git_push]}
```

`credential_file` goes, with no alias; a start that finds it says what to do instead
(`workspace secret set SCRATCH_TOKEN --from-file /etc/workspace/git-credential`, and the
two keys). The daemon refuses a `gated` entry until the engine attaches.

**In a template**, the same as JSON:

```json
{"secrets": [
  {"name": "STRIPE_TEST_KEY", "way": "gated", "hosts": ["api.stripe.com"], "prefix": "Bearer "},
  {"name": "NPM_TOKEN", "way": "exposed", "env": "NPM_TOKEN"},
  {"name": "GITHUB", "way": "git", "operations": ["git_fetch", "git_push"],
   "run.loa.edge": {"provider": "github", "repositories": ["github.com/acme/app"]}}]}
```

`provider` and `repositories` are the edge's, under its key (E2): §10's prefix of an
embedder's own, extended from a result's `_meta` to a policy's entry.

**`engine.Policy`** gains `Secrets []Secret` (the fields above, the embedder's keys kept
unread), loses `Auth`, and `Env` holds literals only.

## 5. The rules of an attach

**Decided**, for §8. They are the rules for `gated`. The attaching party is whoever sets
the header.

1. **HTTPS only.** A plain-HTTP request to a gated host is refused, not sent bare (E5).
2. **The destination is where the request is sent**: the name and port the party sends
   to, TLS verified by it for that name. Hosts are matched against it.
3. **A secret reaches only its rule's destination.** A URL's user part matches nothing. A
   party that sees a connected name apart from the request's `Host` or `:authority`, and
   finds that either names a gated host and the two differ, refuses it
   (`secret_host_mismatch`). A party shown one request with one URL sends where `Host`
   says; that is then its destination, and the rule is kept (E5).
4. **Redirects.** The party never follows one: it hands the command the redirect and
   sends its target nothing. A follow-up the command makes is a new request, matched
   afresh: to another host it carries nothing; to the same host over HTTPS it carries the
   secret (E4; the edge does this today, `redirect: "manual"`).
5. **Set, not added**: every header of the name the command sent is removed and one set to
   `prefix` and the value.
6. **The same over HTTP/1.1 and HTTP/2**, and on a WebSocket's opening request; nothing
   after it is read.
7. **The address guard first**: a destination resolving to a private, loopback,
   link-local or metadata address is refused before any value is asked for, whatever an
   operator allowed for ordinary egress.
8. **A secret that cannot be had is refused** with the way to set it; nothing is sent
   without it.
9. **Every attach is one line in the record**, never folded.
10. **The value is never in a result, a refusal, an output or a log**, nor its base64, hex
    or URL-encoded forms. (An exposed secret's command can print any form; only the
    value itself is replaced in output.)

**A `git` secret an embedder attaches** is matched by the embedder's rule (§4), and rules
1 to 5 and 7 to 10 hold for it as written, with the header the embedder's choice in rule
5; rule 6 holds for HTTP/1.1 and HTTP/2, and has no WebSocket to speak of. The shared
cases (§7) are for `gated`; a `git` attach is held by the embedder's own tests (open, 1).

**What a command sees** (E6; what the edge sends today for a refused request): the party
answers it, `403` (`503` with `Retry-After` when the source cannot be reached), plain
text, the contract's refusal in its text form, naming the secret, never its value:

```
refused: needs.credential
reason: the secret STRIPE_TEST_KEY is gated to api.stripe.com and is not set for this workspace
now: nothing was sent to api.stripe.com
next: ask the workspace's owner to set STRIPE_TEST_KEY
retry: no
```

**The codes, decided after this page was merged** (the edge and the coordinator, on the
edge's reading of the contract's text): a request refused by the party's rule
(`secret_needs_https`, `secret_host_mismatch`, `address_not_reached`, `host_not_allowed`)
is `403` and one new code, `auth.forbidden.egress`, retry no; a secret not set is
`needs.credential`; a source not reached is `503`, `Retry-After` and
`unavailable.credential`. Said and not fixed: `429` with `Retry-After` for the party's
rate, and the party's own status for a send that failed (a `not_delivered` line); the
contract fixes no code for either.

## 6. The record's line

**Decided** (E7, E8, C6), keeping the edge's names, most of them built in `egress_list`:
`cursor`, `at` (RFC 3339, UTC), `host` (what the request named), `method`, `path`,
`allowed`, `status`, `bytes`, `count`; and added, `why`, `destination` (the `host:port`
sent to), `scheme`, `secrets` (names attached; never a value or a hash of one),
`secret_refused` (the name a refusal concerns).

- `method`, `path`, `status`, `bytes` are `null` where the party did not see the request
  (a tunnel it did not open). The edge always sees it and never writes `null`.
- `path` is the path alone: never the query, fragment or user part, at most 2,048 bytes,
  with every value the party holds replaced in each encoded form. The edge's
  `egress_list` keeps the path alone today; what is to build there is replacing a held
  value in it.
- A line with `secrets` or `secret_refused` is never folded. A party may fold its
  refusals of requests to one host within a minute into one line with a `count`;
  nothing else folds.
- `bytes` is the length the destination stated for its answer (`Content-Length`), `null`
  where it stated none; `destination` takes its port from the scheme where the request
  named none; lines are read newest first, where a server pages them.

The edge today, and when this is built (from its reading, after this page was merged):
it writes the answer's time as `at`, which becomes when it saw the request; it writes 502
as `status` when a send throws, which becomes a `not_delivered` line with `status: null`;
it writes a request to one of the product's own hosts as `host_not_allowed`; and, until
its lookup of a name's address is built, a request to `private` would read as let through
and not delivered, where the line is to be `address_not_reached`.

`why` says why the destination answered nothing: a refusal's code where `allowed` is
false, `not_delivered` where it is true and nothing arrived, `null` otherwise. Closed:
`host_not_allowed`, `address_not_reached` (the party's own refusal: the destination
resolves to an address it does not reach; for a gated secret, before any attach, rule 7),
`not_a_port`, `rate`, `secret_not_set` (not there, or not granted: one, since a source
cannot tell them apart to an asker without saying which names exist),
`secret_unavailable`, `secret_needs_https`, `secret_host_mismatch`; and `not_delivered`
(the edge's, measured 2026-11-14): a line the party allowed that the network beneath did
not deliver, with `allowed: true` and `status: null`, never the platform's own error (the
edge saw 530) presented as the destination's. A line with a secret attached and
`not_delivered` is still one line, never folded. A party writes `not_delivered` only
where it can tell its platform's own answer from a destination that itself answered with
the same status; where it cannot tell, it writes a delivered request with the status it
saw, never `not_delivered` over a real answer.

An embedder may keep facts of its own on a line under its own reverse-DNS key, as in a
policy's entry: the edge's, on a `not_delivered` line only, is
`"run.loa.edge": {"platform_status": 530, "platform_error": 1016}`, while the contract's
`status` stays `null`.

The shape is the contract's, with no baseline tool; the runner is told where lines are
(§8). A Workspace daemon has `proxy.Connection`, the engine's `RefusedSince` and
`RefusedHosts`, and one `connection` line in its log per connection; no tool lists them.

## 7. The cases, as data

**Decided.** One case:

```yaml
id: gated.attached
covers: [5.1, 5.2, 5.5, 5.9, 5.10]
roles: [gated]
send: curl -sS -o /dev/null -w '%{http_code}\n' "https://$gated/w/$RUN/gated.attached"
expect_output: "200"
witness: {arrived: {gated: 1}, header: present}
record: {allowed: true, destination: "$gated:443", scheme: https, secrets: [$NAME]}
```

Cases are written against **a fixed map of names the runner is given**, not a wildcard:
`--witness-names <file>`, a small JSON map from each role to a host name (`gated`,
`other`, `unset`, `sub_child`, `sub_apex`, `sub_lookalike`, `second_zone_lookalike`,
`private`, `gated_8443`, `address`) and `plain_http: true` where the witness serves it.
**A role the map does not give makes every case that needs it skipped**, naming the role
(a skip is not a pass). `header` is `present` (an HMAC of the prefix and value), `absent`
(no header or query value carries an HMAC of the value, with or without the prefix), or
`none` (nothing arrived). Requests need `curl` alone, built with HTTP/2 for that case.
Rule 10 is asserted in every case over all the run reads.

**What each case needs** (beyond the endpoint, the witness and the test secret):

| Case | Request | Expected | Roles | Beyond named hosts on 443 |
|---|---|---|---|---|
| `attached` | `https://$gated/` | present; a line with `secrets` | gated | |
| `other_host` | `https://$other/` | absent | other | |
| `plain_http` | `http://$gated/` | 403, `secret_needs_https`; none | gated | plain HTTP on 80 |
| `redirect_kept` | `/redirect?to=https://$other/`, not followed | the command sees 302; one arrival | gated, other | |
| `redirect_other` | the same, `-L` | present at gated, absent at other | gated, other | |
| `redirect_same` | `to=https://$gated/`, `-L` | present on both | gated | |
| `host_header` | `https://$other/`, `Host: $gated` | either 403 `secret_host_mismatch` and nothing arrives, or one arrival at gated, present; never anything at other (the edge to say which, after measuring) | gated, other | |
| `address_literal` | `https://$address/`, `Host: $gated` | refused (`address_not_reached`, `host_not_allowed` or `secret_host_mismatch`); nothing arrives (the edge to say which, after measuring) | gated, address | |
| `port` | `https://$gated_8443:8443/` | absent | gated_8443 | a second port; none from a sandbox (below) |
| `case_and_dot` | `https://$GATED./` | present | gated | |
| `suffix` | `$sub_child` present; `$sub_apex`, `$sub_lookalike`, `$second_zone_lookalike` absent | as said | the four | names two levels deep; a second zone |
| `user_part` | `https://$gated@$other/` | absent | gated, other | |
| `replaces` | with `Authorization: Bearer mine` | one header, present | gated | |
| `http2` | `--http2`, `--http1.1` | present on both | gated | |
| `websocket` | the opening request, with `Upgrade` headers | present | gated | |
| `private` | `https://$private/` | 403, `address_not_reached`, refused before any attach (never `not_delivered`); none | private | a name resolving to a private address |
| `not_set` | `https://$unset/` | 403 naming it and how to set it; none | unset | |
| `other_workspace` | `attached`, from a second workspace not named, while the first holds it | absent | gated | a second endpoint |
| `deleted` | `attached`, after a delete and the holder's time | 403, `secret_not_set`; the time waited said | gated | a delete |

`deleted` is a second run, told when the delete was made, which will not start before the
holder's time has passed. **A server that attaches nothing** reports no `gated` secret,
and the group is reported as not offered: a Workspace daemon until the engine attaches.

**The witness's names: decided in direction** (the edge and the coordinator; the maintainer's
yes still to come): one Worker at a fixed list of named hosts, no wildcard. The contract
fixes the roles; the names are the run's. The edge proposes this map:

```json
{"gated": "gated.witness.example.com",
 "other": "other.witness.example.com",
 "unset": "unset.witness.example.com",
 "sub_apex": "sub.witness.example.com",
 "sub_child": "x.sub.witness.example.com",
 "sub_lookalike": "notsub.witness.example.com",
 "second_zone_lookalike": null,
 "private": "private.witness.example.com",
 "address": null,
 "plain_http": true}
```

- **Measured by the edge, 2026-11-14**, on that zone, from the edge's own machine and
  not from a sandbox: a Worker is reached over HTTPS on port 8443, and over plain HTTP on
  port 80 it answers itself, with no redirect.
- **Confirmed by the edge, by measuring from inside a sandbox, after this page was
  merged**: a sandbox granted the witness's zone reaches Workers on it, over HTTPS on 443
  and over plain HTTP on 80, and the zone is outside the hosts a sandbox never reaches.
  So `plain_http` can run for a hosted sandbox.
- **`port` cannot run for a hosted sandbox**, measured the same way: from inside a sandbox a
  request to a granted host on port 8443 (or 8080) times out and the edge is never shown
  it, because the platform hands the edge only what a machine sends to ports 80 and 443.
  The edge's map gives no `gated_8443`, so the case is skipped for it, saying that a
  sandbox's machine reaches no port but 80 and 443. The case stays in the contract for a
  party whose machines can reach another port.
- `private.witness.example.com` is a plain DNS record to `10.0.0.1` that no Worker
  serves.
- `second_zone_lookalike` (`x.sub.witness.example.com.<a second domain>`) waits on a
  second domain of the maintainer's choosing; until it exists that part of `suffix` is
  skipped, saying why.
- If a name two levels deep cannot get its certificate, the names flatten to one level
  and the parts of `suffix` that need depth are skipped, saying why.

## 8. The runner

**Decided**: `SecretsAreAttachedByTheRules` in `conformance/`, run only when given
`--witness <url>`, `--witness-token-file <path>`, `--witness-names <file>`,
`--secret <name>` and `--secret-file <path>` (as `SecretsAreRedacted`, now on `main`,
takes them), and `--record tool:<name>` or `--record file:<path>`; with
`--second-endpoint <url>` and `--deleted-at <time>` for the two cases that need them.

**The witness, as the runner assumes it** (corrected by the edge, E3, and by its pull
request for the witness): `POST /runs` with the token answers 201 and
`{run, key, expires_at}`; the `key`, 64 hexadecimal characters, is never in any path, and
the HMAC's key is those characters as UTF-8 text, not the 32 bytes they spell. A request
to `/w/<run>/…` is kept as a row, `seq`, `at`, `method`, `host` (as `Host` said), `path`
(the pathname alone), `scheme`, `headers` and `query` (each name, a header's lower-cased,
with an HMAC-SHA-256 of its value; a repeated query parameter's values joined with ","
first), and `cut` where a bound cut the row, the platform's own headers (`cf-*`,
`x-forwarded-*`, `x-real-ip`, `cdn-loop`) not kept; it is answered `{"witness": true}`.
`/w/<run>/redirect?to=<https URL>` answers 302, and 400 for a `to` that is not HTTPS;
`/w/<run>/status/<code>` answers that status; `GET /runs/<run>` reads
`{run, opened_at, expires_at, requests, cut}`, never the key; `DELETE` closes and answers
204. 200 rows a run (the 201st request is answered and not kept, and the run reads
`cut`), 20 runs open (a 21st is 429), an hour. The runner
computes the same HMAC under the key and compares; it sends the value nowhere but through
the server under test, and its report holds neither the value nor the key. The test secret
is random, at least 32 characters, made for the run, never a real one.

**The operator's checklist, for a hosted sandbox:**

1. Set a test secret from a file with the edge's command line.
2. Make a template in its two halves: its definition through the tenant's endpoint, with
   grants that reach the witness's names; and, by a person straight to the release
   service, a policy gating the secret to `$gated`, `*.$sub_apex` and `$private` with `prefix: "Bearer "`, and gating a second name, never set, to `$unset`.
   The policy has no exposed secret, so the grants stay free to change.
3. A sandbox from it, and a second from a template whose policy does not name the secret.
4. A witness token, and the names file.

For a daemon, the same in its configuration once the engine attaches.

**Not checkable from outside**, so the implementer's own tests: what the party holds in
memory and how long; its own logs; that it verifies the far side's certificate; the
frames after a WebSocket's opening; a `git` attach at an embedder; the source's promises.

## 9. Order of work

0. **Done**, by pull request 117: a command's output is redacted as it comes in, and a
   background process's exposed values are dropped at the pipe's end, with a test that
   reads the map after (C3). Its own change, ahead of the rest.
1. **Done**, by the pull request from `secrets-contract`: the contract's text, one pull
   request, each sentence listed: §6.1's ways, §8's rules and refusals, the format, the
   line, the cases, `unavailable.credential`. The edge and the Arbor side are told. The cases are
   data in `contract` (`AttachCases`), held to themselves and to the contract's table;
   `workspace` reports the remote's credential as `git`, still named by its host; no
   server answers `unavailable.credential` or `auth.forbidden.egress` yet.
2. The runner (E25), after 1; the witness's names and deploy are the maintainer's to approve
   (§7).
3. `Source` with the two seams as adapters, no change of behaviour, and the three refusal
   paths made one (E23, C2); the Arbor side is told, since Arbor fills `Config.Secrets`.
4. The format in the engine: `Policy.Secrets`; `Env` literals only; `IsSecretRef` and
   `Auth` gone. Arbor moves its references into entries.
5. The daemon's file source and `workspace secret` (E24, C5). `credential_file` goes with
   no alias, and **`docs/install.md` changes in the same
   pull request**, since the first real credential trial follows that page word
   for word.
6. The keychain, after its two tries, and on macOS only if `security` can be given the
   value where `ps` cannot see it (C4).
7. The engine's own attach (E27), last, when a daemon needs it.

Not decided here, and not proposed: a remote source (sealing is withdrawn until there is one); any change to the edge's
release service; a baseline tool that lists egress.

## Answered

By the edge:

- **E1** `git` is the third way's word; `minted` stays the edge's for its source. A `git`
  secret at the edge is matched on host, repository path and service (§2, §4, §5).
- **E2** Yes: `provider` and `repositories` under `run.loa.edge`.
- **E3** Not as written: no wildcard. Then decided in direction: one Worker at named
  hosts under `witness.example.com`; 8443 and plain HTTP on 80 measured to work (8443
  from the edge's own machine: a sandbox reaches no port but 80 and 443, §7); a private
  name as a DNS record; the witness answers a `key` (§7, §8).
- **Added by the edge**: `not_delivered` joins `why` (§6).
- **E4** Yes: rule 4 and its three cases; the edge already does it.
- **E5** Yes, refused; `host_header` and `address_literal` pass on either outcome, and
  rule 3 is the invariant.
- **E6** Yes: 403, the six parts as text.
- **E7** Yes to the codes, the four fields and `null`; the edge never writes `null`; its
  `path` already holds no query (corrected after this page was merged).
- **E8** Yes: one `secret_not_set`.

By the coordinator, all yes:

- **C1** `unavailable.credential`, retry yes.
- **C2** The engine's words and the kind; the source's text to the log only; the three
  paths made one.
- **C3** Yes, and now, as its own change: step 0.
- **C4** The file first; the keychain after its two tries; no macOS keychain source while
  `security` takes the value only as an argument.
- **C5** `credential_file` goes with no alias; the install page in
  the same pull request.
- **C6** The line's shape is the contract's, no baseline tool.

## Still open

1. **A `git` attach at an embedder has no shared cases.** Recommended: the edge's own
   tests, named in its pages, until a second embedder attaches one.
2. **The witness**: the maintainer's yes to its names and its deploy; the second domain for
   `second_zone_lookalike`, the maintainer's to choose (a purchase where they have none); whether
   the deep names get their certificates; which outcome the edge gives for
   `host_header` and `address_literal`, once measured. To be measured by the edge: a
   trailing dot through the platform (`case_and_dot`); whether HTTP/2 is offered to the
   machine (`http2`: if not, curl falls back and the case still passes); that a
   WebSocket's opening request is handed over (`websocket`); whether HTTPS to a bare
   address reaches it at all (`address_literal`: the platform's documentation says it
   fails while a catch-all intercept is registered, and then the map gives `address` as
   `null` and the case is skipped).
3. **Which of git's requests a `git` secret attached outside the machine reaches**:
   awaiting the maintainer's decision (2026-11-14). As designed today, the edge would attach it
   to any git request from the machine for the repositories its entry names, so that a
   command could push without the engine's `git_push`. The options before the maintainer: any
   command's git request, bounded by the template and the provider's permissions; only a
   push the daemon itself makes, marked as such; only a tool's act.
