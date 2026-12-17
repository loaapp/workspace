# Sealing a credential to the daemon's key

**Decision · withdrawn 2026-11-14 · written by `workspace` · superseded by none.**

The owner's words: "drop it, and record the decision as
withdrawn with that reason. If a remote source ever appears, sealing comes back with it."
The reason: sealed release only served a remote secret source behind an Uplink, and there
is none. A hosted sandbox's secrets come from the edge's release service, and a Workspace
daemon's from its own machine, so nothing sends a value to a daemon. Nothing on this page
is built, and nothing of it is to be built until a remote source exists. The text below
is kept as the record of what was decided on 2026-11-12; §8 says how the decision was
narrowed before it was withdrawn.

Written 2026-11-12 (W6). `docs/design.md` §6 says a credential handed to the daemon is
encrypted to a key only that daemon holds, so that nothing between the sender and the
daemon can read it, and that the construction is a standard one from an established
library. This page chooses the construction, says what was tried, and says how the key
is bound to the real workspace. The construction is chosen. The binding's one question,
in §5, was the maintainer's, and they answered it the same day: the sender pins the
fingerprint of the daemon's identity key.

## 1. The construction

**HPKE (RFC 9180), from Go's standard library, `crypto/hpke`.** No dependency is added.

| Part | Choice | Why |
|---|---|---|
| Mode | base, one shot: `hpke.Seal` and `hpke.Open` | one message to one key; no session |
| Key encapsulation | DHKEM(X25519, HKDF-SHA256) | small keys (32 bytes); in every platform a sender is likely to be on |
| Key derivation | HKDF-SHA256 | the suite's usual partner |
| Cipher | AES-256-GCM | a sender in a browser or a Worker has AES-GCM in its platform's own cryptography, and may not have ChaCha20-Poly1305 |

What was compared:

- **A NaCl sealed box** (`golang.org/x/crypto/nacl/box`, `SealAnonymous`). Simple and
  implemented everywhere. It has no way to bind a context into the ciphertext, which §3
  needs; it is a dependency where HPKE is none; and it has no suite to name when the
  cipher must change.
- **age** (`filippo.io/age`). A format for encrypting files, with more in it than one
  small message needs, and a dependency.
- **HPKE with a hybrid post-quantum key** (ML-KEM-768 with X25519, also in the standard
  library). Tried: the public key is 1,216 bytes against 32 and each sealed message
  1,088 bytes longer. What is sealed is most often a token that expires in an hour, for
  which a recording decrypted years later is worth nothing, and a sender outside Go is
  unlikely to have the suite today. Not chosen now. The key's record names its suite
  (§2), so a daemon can publish a second key of this kind later without a change to
  anything else.

**The edge confirmed the suite for its senders** (2026-11-12, from its platform's
documented support, to be proved against the fixtures): a Worker's own cryptography has
X25519, HKDF with SHA-256 and AES-GCM with 256-bit keys, so HPKE there is a thin library
over those and no cipher is shipped in script; ChaCha20-Poly1305 would have needed one.
The same suite serves its browser and its Go command line.

## 2. The key

- The daemon makes an X25519 key pair when it starts, from randomness handed in. The
  private half is in memory only. It is never written, never logged, and never in a
  checkpoint; a restored workspace makes a new pair (design §6, conditions 2 and 3).
- What is published is a record: the suite, the public key, and the key's id (the first
  16 hexadecimal characters of the SHA-256 of the public key).

  ```
  suite: hpke-x25519-hkdf-sha256-aes-256-gcm
  key:   <base64url public key, 32 bytes>
  id:    12c1e05debf90865
  ```

- Go cannot promise that memory is wiped. What is done: the private key and an opened
  credential are held in as few places as the work allows, are in no log, record, result
  or refusal, and the daemon is kept apart from the commands it runs (design §6; the
  hosted service measured it). Core dumps are turned off for the daemon.

## 3. What is sealed, and to what

A credential is sealed in answer to a need. The `needs.credential` refusal
(`docs/workspace-1.md` §8) carries, in its details: the key's record; the `need`, an id
the daemon makes for this one occurrence, with the time it lapses; and the resource and
the operation.

The sender seals with HPKE's `info` set to those facts, in a fixed form:

```
run.loa.workspace/seal/1
workspace=<the workspace's id>
key=<the key's id>
need=<the need's id>
resource=<what it is for>
operation=<what may be done with it>
```

The daemon opens with the `info` it expects for that need. So a sealed credential opens
only in the workspace it was sealed for, under the key it was sealed to, for that one
need, resource and operation. Sealed for one push, it cannot be replayed for another, or
handed to another workspace. A need is answered once; a sealed credential for a need
that has lapsed or been answered is refused.

The plaintext is a small JSON object: the kind (a token, for now), the value, and when
it expires. A refresh token is never accepted (design §6).

**The trial** (a program against the standard library, not kept):

| Tried | Result |
|---|---|
| Seal a 99-byte credential, open it with the same `info` | opens; the sealed form is 147 bytes (48 more) |
| Open with any other `info` (another workspace, need or operation) | refused |
| Open after one byte is changed | refused |
| Open with another daemon's key | refused |
| Seal the same thing twice | different bytes each time |

**Base mode does not say who sealed.** Anyone who has the public key can seal something
to the daemon. That is as intended: the sender is authenticated by the control surface
the sealed credential arrives on (design §6; `docs/workspace-1.md` §8), not by the
sealing. What a false sender could do is hand the daemon a credential of its own for a
need, which then fails at the provider or works with the false sender's own rights. It
cannot learn anything.

## 4. Binding the key to the real workspace

A sender must be sure the key it seals to is the daemon's, or it seals to an
impostor's. Design §6, condition 1, as the coordinator generalised it: the key is published over
a channel that already authenticates the workspace. There are three channels, and they
are not equally strong.

| How the workspace is reached | The channel | What it leaves open |
|---|---|---|
| A hosted sandbox | the launcher's control connection, with a one-time boot token kept under paths that confinement covers | The platform. The edge launches the machine and holds the boot token, so the edge could register a key of its own. This is design §7's honest claim in other words: at the moment of use the plaintext exists on Loa's infrastructure. A command in the sandbox cannot read the token or the daemon (the edge's §17) |
| A Workspace daemon reached directly | the daemon's own authenticated endpoint, over TLS | Whatever ends TLS in front of the daemon. If that is the daemon itself, nothing. If a proxy the owner runs ends it, that proxy |
| A Workspace daemon behind the Uplink | an identity key whose fingerprint the sender pinned, which signs each start's sealing key (§5) | The theft of the identity key's file from the owner's machine, by someone who also controls the path; nothing of what was sent before |

## 5. Behind the Uplink: decided, pinning

**Decided by the maintainer on 2026-11-12: "pinning a fingerprint is
fine".** Option A below. They did not speak to trust on first use (B) as a convenient
setting beside it, so B is offered here and undecided: it is not built and not
promised. The question as it was put follows.

**The problem.** The daemon dials the Uplink with a bearer token, and the edge ends TLS
and carries everything inside the tunnel in the clear (Arbor's
`docs/uplink-protocol.md` §2). A key published through the tunnel is a key the edge can
replace with its own. A sender would then seal to the edge, which opens the credential,
seals it again to the daemon's real key and passes it on, and nobody sees a difference.
So design §6's sentence, "nothing between can [read it], the Uplink's edge included",
does not hold if the tunnel is how the key is learned. A signature by an identity the
edge's issuer vouches for does not help: the same party runs both.

**Three ways to answer it**, and what each costs the owner of a workspace:

| | How the sender knows the key is the daemon's | What it costs in setup | What it leaves open |
|---|---|---|---|
| **A. Pinning** (recommended) | The daemon has a long-lived identity key that never seals anything. It signs the sealing key made at each start. The sender holds the identity key's fingerprint, learned out of band, and checks the signature before it seals | One more thing to paste, once for each workspace and sender: `workspace` prints the fingerprint, and the owner gives it to whatever will send credentials (Arbor's settings for that workspace, a vault) | The identity key is a file on the owner's machine, as an SSH host key is. Someone who steals it and also controls the path can pose as the daemon for credentials sent after the theft; they cannot read what was sent before, since each start's sealing key is gone. On the owner's own machine that is the right trade |
| **B. Trust on first use** | As A, but the sender takes the fingerprint from the first connection and holds every later one to it | Nothing to paste | The first connection. An edge that substitutes from the start is never noticed; one that begins later is |
| **C. The edge is trusted, and the design says so** | The tunnel | Nothing | The edge can read every credential sent through it. The sentence in §6 is changed to say the Uplink's edge is trusted with credentials in transit, as the platform is for a hosted sandbox |

**Recommended: A.** It is what makes the design's claim true for a machine a person
owns, which is the case the claim was written for. Its cost is one paste for each
workspace, at the moment the owner is already telling a sender where the workspace is.
The identity key and its signature are also the standard library's (Ed25519): a
64-byte signature over a fixed statement of the workspace's id, the sealing key and the
time it was made, tried and working. With A in place the directly reached daemon gains
too: its sender need not trust whatever ends TLS in front of it.

B is A with the paste left out, and may be offered as the convenient setting beside A.
C is honest and costs nothing, and it gives up the property for the case where an owner
most expects it.

This was the maintainer's to choose, because it is a choice between one more step in setup
and what the edge could read.

**What A means, now that it is chosen:**

- The daemon has a long-lived **identity key** (Ed25519), made on the machine that will
  hold it and kept as the CLI standard keeps a private key (a file only its owner can
  read; the Keychain on macOS where it can be). It never seals or opens anything.
- At each start the daemon makes its sealing key (§2) and signs a fixed statement of the
  workspace's id, the sealing key and the time it was made. The record it publishes
  carries the signature.
- A sender holds the identity key's **fingerprint**, given to it out of band: the
  `workspace` command prints it, and the owner gives it to whatever will send
  credentials (Arbor's settings for that workspace, a vault). Before it seals, the
  sender checks the signature against the key the fingerprint names, and refuses a
  record that does not verify.
- This is used behind the Uplink and for a daemon reached directly, so neither the edge
  nor whatever ends TLS in front of the daemon is trusted with the key.
- Condition 2 of the design still holds: the sealing key lives in memory and dies with
  the workspace. The identity key is on disk and only signs.

For a hosted sandbox nothing changes: the edge is the launcher and is trusted, and no identity
key is needed there.

## 6. What follows in the build

- A small package here, `seal/`, over `crypto/hpke`: make a key from randomness handed
  in; give its record; open a sealed credential for a need. And the sender's half for
  senders in Go (Arbor, the `workspace` command): check a record, seal for a need.
- A file of fixtures (a key, a need, a sealed credential and what it opens to) for a
  sender that is not in Go, such as the edge's release service, beside RFC 9180's own
  test vectors. It includes a case that must fail to open: the right key with another
  workspace or need in the `info`, so that both sides test that the binding is checked
  and not only that a good message opens (asked for by the edge).
- The daemon's control surface takes a sealed credential for a need (`docs/workspace-1.md`
  §8). It is not a tool.
- The identity key of §5: made on the machine that will hold it, never overwritten;
  `workspace` prints its fingerprint; the record of §2 gains the signature; the sender's
  half checks it against a pinned fingerprint and has no way to skip the check.

## 7. Not settled

| What | Waits on |
|---|---|
| Trust on first use as a convenient setting beside pinning (§5, B): offered, undecided, not built | the maintainer, if they want it |
| How long a need lasts before it lapses (five minutes is proposed) | the daemon's build |

## 8. 2026-11-14: withdrawn for a hosted sandbox, then withdrawn

The head of this page records the last step: the maintainer withdrew the whole decision. What
follows is the earlier step of the same day, when it was withdrawn for a hosted sandbox and kept
for a remote source. It is kept as the record.

The owner answered fourteen questions on a hosted sandbox's secrets on 2026-11-13 and
2026-11-14 (the service's own design, which is the
authority for a hosted sandbox). What follows was ruled for this repository the same day. The text above is kept as it was decided.

**For a hosted sandbox, sealing is withdrawn** (points 4 and 12). The edge's hosted sandboxes Worker
is trusted. There is no sealing to a sandbox daemon's key, no authorisation signed by the
tenant, and no shared wire format between a keeper and the daemon. A hosted sandbox's secrets
come from the edge's release service; a gated one is attached at the edge, outside the
machine, and an exposed one is given to the daemon when the machine starts and at each
wake. So the hosted sandbox service's row of §4's table, the fixtures for a sender that is not in Go
(§6), and the edge's confirmation of the suite (§1) have no user.

**For a Workspace daemon the decision stood then**, for the case it was made for: a value
sent by someone else to a daemon on a machine the sender does not run. The construction
(§1 to §3) and the pinning of the identity key (§5) are as decided. Under point 12 a
Workspace daemon's secrets come from a keychain or a file on its own machine, so nothing
sends it a value, and sealing has no user today. It is **decided, for a remote source,
none yet**. The owner later withdrew it (the head of this page).

**The one named candidate for a remote source** is the maintainer's vault on their own machine,
reached through the Uplink (`docs/design.md` §7). It is a possibility and not a plan.

**Nothing of it is built**: no `seal/` package, no key, no record, no control surface
for a sealed hand-over, and a `needs.credential` refusal carries none of §3's details
(`docs/workspace-1.md` §8). The build of §6 waits until there is a remote source, and is
not started before; with a remote source, sealing returns.

One sender this page named is not ruled on: an Arbor node handing a short-lived token to
a daemon on another host (`docs/design.md` §6). It is not built, and whether it stays
beside the vault as a remote source is for the coordinator.
