# Tavernator

A fantasy tavern name generator that updates itself.

<https://github.com/jefffroman/tavernator>

It serves names like *The Rusty Tankard* over HTTP, and it replaces its own
binary in place when a new version is published — verifying the release,
proving the new version works, and rolling back by itself if it does not.

The generator is deliberately small. The update mechanism is the substance.

## Install a release

Download the binary for your platform from
[Releases](https://github.com/jefffroman/tavernator/releases), give it its own
directory, and run it. It updates itself from then on.

Full instructions — verifying the download, where to put it and why that choice
matters, keeping it running: **[docs/installing.md](docs/installing.md)**.

## Build from source

```sh
go build ./cmd/tavernator
./tavernator            # serves on 127.0.0.1:8080
curl localhost:8080     # the sign, and the running version
```

Self-update is off in a build made this way — an unstamped binary has no version
and no trust root, so it has nothing to compare against and nothing to verify
with. See [docs/releasing.md](docs/releasing.md) to build a real one.

## Endpoints

| Route | Purpose |
|---|---|
| `GET /` | The tavern sign: one name, and the running version, loudly |
| `GET /name` | One name, as JSON |
| `GET /health` | Version, word lists, update state, rollback history |
| `GET /healthz` | Liveness. Dependency-free on purpose |
| `POST /admin/check` | Force an update check. Loopback only |

## How it updates

Polls a GitHub release feed, selects by CalVer tag, verifies an ed25519
signature over the manifest, stages and digest-checks the artifact, test-runs it
before swapping, then replaces itself — carrying the listening socket across so
no connection is refused. If the new version cannot prove it serves, the old one
comes back automatically.

Full walkthrough: **[docs/updating.md](docs/updating.md)**

## Features

| | |
|---|---|
| **Signed releases** | ed25519 over the manifest; public key compiled in. Verified before the bytes are parsed. A verifier ships with each release so the first install can be checked too. [→](docs/security.md) |
| **Downgrade refusal** | An old release's signature is genuine; replaying it must still fail. [→](docs/security.md#downgrade-and-replay) |
| **Staged releases** | Publish early, dated forward; clients hold until the date. [→](docs/updating.md#staged-releases) |
| **Server-clock embargo** | Eligibility keys off the release server's `Date`, never the client's clock. [→](docs/updating.md#why-the-servers-clock) |
| **Build-regression guard** | Refuses a release built before the running one, which would silently revert a hotfix. [→](docs/updating.md#build-regressions) |
| **Zero-downtime restart** | POSIX passes the listening socket through `execve`; pid is preserved. [→](docs/updating.md#the-restart) |
| **Split code/data path** | Word lists version independently and hot-reload with no restart. [→](docs/word-lists.md) |
| **Health-gated rollback** | A new version must prove it serves, or the previous one is restored. [→](docs/updating.md#probation) |
| **Watchdog** | Covers a version that dies before it can report anything. [→](docs/updating.md#the-watchdog) |
| **Blacklist** | A version that failed enough times is never retried. Stops install/revert loops. [→](docs/updating.md#the-blacklist) |
| **Crash recovery** | Atomic swaps, fsynced state, and startup repair of an interrupted update. [→](docs/updating.md#crash-recovery) |
| **Forkable** | Repo, API host, and trust root are all set at build or in config. [→](docs/releasing.md#forking) |

## Assumptions

Built without being able to ask the questions it raised, so each was written
down and guessed at instead. The load-bearing ones: clients are deployed and
unreachable, so every failure mode prefers *running and complaining* to *failing
cleanly*; installs are per-user and user-writable; releases come from public
GitHub Releases; and clients may be offline for weeks, so updates jump straight
to the newest eligible release rather than stepping through intermediate ones.

Each of those, what it bought, and what would change if it is wrong:
**[docs/assumptions.md](docs/assumptions.md)**

## Documentation

- **[docs/assumptions.md](docs/assumptions.md)** — what was assumed, and what would change if it is wrong
- **[docs/installing.md](docs/installing.md)** — downloading, verifying, and running a release
- **[docs/updating.md](docs/updating.md)** — how the update mechanism works, end to end
- **[docs/word-lists.md](docs/word-lists.md)** — changing the name tables and shipping them
- **[docs/releasing.md](docs/releasing.md)** — cutting a release, signing, key rotation, forking
- **[docs/configuration.md](docs/configuration.md)** — every config key
- **[docs/security.md](docs/security.md)** — threat model and what it does not cover
- **[docs/limitations.md](docs/limitations.md)** — known gaps and deliberate omissions

## Known limitations

Windows restarts leave a sub-second window where the port is unbound; private
repositories and non-GitHub hosting are unsupported; a compromised CI signing
secret compromises the fleet. Each is explained, with the remedy not taken, in
**[docs/limitations.md](docs/limitations.md)**.

## Tests

```sh
go test ./...                                    # unit
go test -tags integration ./test/... -timeout 10m  # end-to-end, real binaries
```

The integration suite builds real binaries, signs real manifests, serves them
over HTTP to the production client, and asserts on what actually happens —
including rollback, watchdog recovery, and refused releases. It is where the
claims above are checked.

## Layout

```
release.sh                cut a release with the next CalVer for today
cmd/tavernator            the program
cmd/tavernator-keygen     generate a signing key
cmd/tavernator-sign       sign a manifest (needs the private key)
cmd/tavernator-manifest   build a release manifest
cmd/tavernator-verify     check a download before running it (ships with releases)
internal/updater          decide what to install, and do it
internal/release          CalVer, manifests, the GitHub feed
internal/verify           the trust root
internal/probation        rollback state that survives a restart
internal/watchdog         supervise an update from the previous binary
internal/install          staging and the atomic swap
internal/netx, proc       socket handoff and process replacement
test/integration          end-to-end tests
```

Zero dependencies outside the standard library.
