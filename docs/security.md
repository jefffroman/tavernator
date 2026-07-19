# Security

An auto-updater is remote code execution by design. Whoever controls the release
feed controls what every deployed client runs. That framing drives everything
below.

## The trust root

Releases are signed with ed25519. The public key is **compiled into the binary**
at link time and is deliberately *not* settable by file, flag, or environment
variable: a trust root an attacker can reach from the config is not a trust root.

An unstamped build carries no key, so it can verify nothing and therefore cannot
update. That is the correct default for a development binary.

Clients trust a **set** of keys so rotation is a routine operation rather than a
fleet-bricking event. See [releasing.md](releasing.md#key-rotation).

## Two tools, two audiences

`tavernator-sign` takes the private key and only signs. `tavernator-verify` takes
no secret, carries the public key compiled in, and only verifies — it is the one
published with releases and handed to users.

They were once a single binary with a `-verify` flag. Splitting them was worth
doing: one takes the secret that controls every deployed client and the other is
meant for strangers, and a tool that did both left a reader having to work out
which mode wanted which key.

## Verify before parse

The signature is checked over the raw manifest bytes **before those bytes are
parsed**. Every policy gate reads fields from the manifest and is only as
trustworthy as that check; parsing first would mean running a JSON decoder over
attacker-controlled input in order to decide whether to trust that input.

There is a test that would fail if the order were ever reversed. It pairs
malformed bytes with a valid signature and with an invalid one: if parsing came
first, both would report a parse error.

## Why TLS is not enough

TLS protects the transport. It says nothing about whether the artifact at the
other end is one we published — a compromised release host serves attacker bytes
over a perfectly valid certificate. The signature is what makes the artifact
itself trustworthy, independent of how it arrived.

## Why sign the manifest, not the artifacts

Only `manifest.json` is signed. It carries the SHA-256 of every artifact, so one
signature transitively covers all the bytes.

Signing each artifact separately would prove "we built this binary" but not "we
released it as 2026.07.19.1" — leaving room to serve an old, validly signed
binary under a new version label. Signing the manifest binds the bytes to the
version.

## Downgrade and replay

An old release's signature is genuine forever, so signatures alone cannot stop it
being replayed to reintroduce a fixed vulnerability. The client refuses any
version older than the one it is running.

A related case that version comparison *cannot* catch: a release that is newer by
version but built from older code, which arises when a hotfix lands during
another release's embargo. Manifests carry `built_at` and a release built before
the running one is refused. See
[updating.md](updating.md#build-regressions).

## Clock trust

Release eligibility keys off the release server's `Date` header, never the
client's clock, so a client with a wrong clock cannot install an embargoed
release early — and cannot refuse everything forever either. A missing `Date`
fails closed.

The client's clock is still used for durations: poll intervals, timeouts,
backoff. Those have no security significance.

## What is downloaded and run

- Artifact reads are bounded by the size the **signed** manifest declares. A
  server sending more is truncated and one sending less comes up short; either
  way the digest fails.
- Digests are computed while the download streams to disk, so what was verified
  and what was written cannot differ.
- A staged binary is run with `--selfcheck` before any swap, so a hostile or
  broken artifact that somehow passed the digest check still has to behave like
  our program before it replaces anything.

## The admin endpoint

`POST /admin/check` causes the process to download and install code, so it is
restricted to loopback callers and is unreachable from the network even when the
server is bound to a routable address. Binding to loopback is the deployment
default, not a guarantee.

## Known exposure

**The CI signing secret.** `TAVERNATOR_SIGNING_KEY` lives in GitHub Actions, and
an Actions secret is not an HSM. Anyone who can compromise the repository's CI —
or an administrator — can sign a release the whole fleet will install. This is
the largest single risk in the scheme and it is inherent to signing in CI.

Mitigations in place: the signing job is isolated, has read-only repository
access, does nothing but sign, and runs in a protected environment that can
require review. Key rotation is a supported operation. What is *not* in place is
an offline or hardware-held key, which is the real fix.

**Repository compromise.** Someone who can push to the repository can change what
gets built. Signing does not help — the pipeline would sign the attacker's code.
Branch protection and review are the controls, and they live outside this
program.

**No transparency log.** There is no external record of what was released, so a
targeted release served to one client would leave no trace outside that client's
own `/health`. Sigstore or a transparency log would address this.

**Local attackers.** A user who can write to the install directory can replace
the binary directly. The per-user install model accepts this: an attacker with
that access already has the user's privileges.

## Deliberately out of scope

- Sandboxing the updated code
- Verifying the *contents* of an update beyond authenticity — a signed release
  that is malicious is a supply-chain problem, not one this client can detect
- Protecting against a compromised release host serving *old* signed releases to
  specific clients, beyond the downgrade gate
