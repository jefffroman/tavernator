# Releasing

## Versioning

CalVer, `YYYY.MM.DD.N`, where `N` is that day's release starting at 1. Parsing
is strict: `2026.02.30.1` is rejected, because a version that does not denote a
real date is a mistake worth catching where it is read rather than propagating
into ordering decisions.

The git tag is the version with a `v` prefix: `v2026.07.19.1`.

## One-time setup

Generate the signing key:

```sh
go run ./cmd/tavernator-keygen -out release.key
```

It prints the public key. Then:

| Where | What | Value |
|---|---|---|
| Repository **secret** | `TAVERNATOR_SIGNING_KEY` | contents of `release.key` |
| Repository **variable** | `TAVERNATOR_PUBLIC_KEYS` | the printed public key |
| Environment | `release-signing` | protects the signing job; add reviewers |

`tavernator-keygen` writes the file `0600` and refuses to overwrite an existing
one without `-force`. Overwriting a key a fleet already trusts is unrecoverable:
no future release could be verified by any client in the field.

## Where the private key lives, and where it is used

It is **never a config value**, and no path to it is. The client's `config.json`
has no key fields at all, and the public key it verifies with is compiled in
rather than read from anywhere — a trust root reachable from the config is not a
trust root. See [security.md](security.md#the-trust-root).

The private key is release-side tooling only. It exists in two places:

| Context | Form | Read by |
|---|---|---|
| CI | `secrets.TAVERNATOR_SIGNING_KEY` | `$TAVERNATOR_SIGNING_KEY` |
| Your machine | `release.key`, mode `0600` | `tavernator-sign -key release.key` |

`tavernator-sign` takes `-key <path>` if given and falls back to the environment
variable otherwise.

### Signing happens in exactly one job

```
build, build-darwin   public key only, stamped into the binaries
manifest              no key
sign                  the private key, as an environment variable   ← only here
publish, verify       public key only
```

Builds never see the private key. The public key is a repository *variable*
rather than a secret, because it is not one — and having it visible in logs makes
releases auditable.

**In CI the key is never written to disk.** That is deliberate rather than
stylistic: the `sign` job uploads its working directory as an artifact, so a key
file written there would be swept into a downloadable artifact. Passing it
through the environment removes the possibility instead of relying on nobody
making that mistake.

### Keeping the local copy

`release.key` is only needed to sign from a workstation — testing the pipeline,
or an out-of-band release when CI is unavailable. For ordinary releases you do
not need a local copy at all.

If you keep one:

- Store it outside the repository. `.gitignore` excludes `*.key`, but that is a
  backstop, not a plan.
- Keep it `0600`. A signing key readable by other local users is no longer a
  trust root.
- Back it up somewhere you would trust with a password manager entry. **Losing it
  is not recoverable by regenerating** — a new key is a *different* trust root,
  and clients in the field trust only the old one.

If the key is lost or compromised, the recovery is the rotation procedure below,
which requires shipping a release signed with the *old* key first. Once that is
impossible, clients already deployed can never be updated again. That asymmetry
is the reason the key deserves more care than most secrets.

## Cutting a release

```sh
./release.sh
```

It works out today's date, finds the highest sequence already used for it, tags
the next one, and follows the run. `--dry-run` shows what it would do.

Before tagging it insists that you are on `main`, that the tree is clean, that
`main` matches the remote, and that **CI is green on the commit being released**.
That last check is the one worth keeping: every client installs a release
unprompted, and withdrawing one only stops it spreading — it does not recall it
from anyone who already has it. `--skip-ci-check` overrides, deliberately
awkwardly.

The date is taken in UTC, because release eligibility is judged against the
release server's clock. A local date could produce a tag that clients hold until
tomorrow.

By hand, if you prefer:

```sh
git tag v2026.07.19.1
git push origin v2026.07.19.1
```

The workflow builds every platform, assembles and validates the manifest, signs
it in an isolated job, publishes, and then **re-downloads the published release
and verifies it exactly as a client would**. That last step is cheap and catches
the failure that matters most: a release no client can install, which from the
outside looks identical to a fleet that has quietly stopped updating.

### Staging a release

To publish now but go live later, run the workflow manually with `released_at`
set to a future date. Clients see it, hold it, and install it on that date
without any further action.

Two things to know before doing this:

- **Do not hotfix during the embargo without re-cutting the staged release.** A
  hotfix published in that window is lower-versioned but newer-built, so the
  staged release would revert it on its date. The client refuses that outright
  (see [updating.md](updating.md#build-regressions)) — which means your staged
  release simply will not install until you re-cut it with the fix merged.
- Eligibility is judged against the *release server's* clock, not each client's.

### A word-list-only release

Bump `DATA_VERSION` in `.github/workflows/release.yml`, tag as normal, and leave
the code version alone. Clients apply it without restarting. See
[word-lists.md](word-lists.md).

### Withdrawing a release

Delete it from GitHub Releases. Clients replace their cached listing wholesale
rather than merging, so a withdrawn release stops being installed on the next
poll. Clients that already installed it keep it — withdrawal prevents further
spread, it does not recall.

## Key rotation

Clients trust a **set** of keys, which is what makes rotation survivable rather
than fleet-bricking.

1. Generate the new key.
2. Set `TAVERNATOR_PUBLIC_KEYS` to `<old>,<new>` and release a version carrying
   both.
3. Wait for that version to reach the fleet. Check `/health` on clients you can
   reach; assume stragglers.
4. Switch `TAVERNATOR_SIGNING_KEY` to the new key. Releases now sign with it and
   old clients still verify.
5. Once nothing in the field predates step 2, drop the old key from the variable.

Retiring a key before its replacement has been adopted strands every client that
has not updated — permanently, since they can no longer verify anything.

## Forking

A fork must re-sign with its own key: it cannot sign with the upstream's private
half. Because that already requires a rebuild, the release feed rides on the same
mechanism, so forking is one build rather than a build plus a config push:

```sh
go build -ldflags "\
  -X github.com/jefffroman/tavernator/internal/verify.embeddedKeysHex=<your public key> \
  -X github.com/jefffroman/tavernator/internal/config.defaultRepo=your-org/tavernator \
  -X github.com/jefffroman/tavernator/internal/config.defaultAPIBaseURL=https://api.github.com" \
  ./cmd/tavernator
```

Those are only the defaults a fresh install starts with; `repo` and
`api_base_url` in the config still override them at runtime. GitHub Enterprise
works by pointing `defaultAPIBaseURL` at `https://ghe.example.com/api/v3`.

A malformed stamped value is caught by config validation at first start, not
silently ignored.

The Go module path is unrelated to any of this — it is a package identifier, not
a location, and a fork need not change it. See
[limitations.md](limitations.md#hosting).

## What gets published

```
manifest.json                     the signed root
manifest.json.sig                 ed25519, base64
tavernator-verify_<os>_<arch>     verifier, public key compiled in
tavernator_linux_amd64
tavernator_linux_arm64
tavernator_darwin_amd64           ad-hoc code-signed
tavernator_darwin_arm64           ad-hoc code-signed
tavernator_windows_amd64.exe
wordlists.json
SHA256SUMS                        convenience only; not a trust root
```

**Only `manifest.json` is signed.** It carries the digest of every artifact, so
one signature transitively covers all the bytes — and, unlike per-artifact
signatures, it binds those bytes to a version number. Signing artifacts
individually would prove who built a binary but not what version it was published
as, leaving room to serve an old, validly signed binary under a new label.

macOS binaries are built on a macOS runner and ad-hoc signed there. An unsigned
`darwin/arm64` binary is killed by the kernel on exec; for an auto-updater that
means a client which installs one stops working. The pre-flight self-check would
reject it, but only after every client had downloaded it — better never to
publish one.
