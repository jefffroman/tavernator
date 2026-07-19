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

Keep `release.key` somewhere safe and out of the repository — `.gitignore`
already excludes `*.key`. Losing it means no future release can be verified by
any client already in the field.

`tavernator-keygen` refuses to overwrite an existing key file without `-force`,
for the same reason.

## Cutting a release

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
