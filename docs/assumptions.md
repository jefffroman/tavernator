# Assumptions

Everything here was decided without being able to ask. Each states what was
assumed, what it bought, and — the part that matters most — **what would change
if the assumption is wrong**, so a reader can judge how load-bearing it is.

## Given

Two things were fixed from the outset and shaped everything else.

**Clients are deployed and unreachable.** There is no shell access, no
orchestrator, nobody to run a command on the machine. This is the single most
influential constraint in the project, and it is why the design consistently
prefers *keep running and complain* over *fail cleanly*:

- A corrupt word list falls back to the previous file, then to a copy compiled
  into the binary, rather than refusing to start.
- A malformed config key takes its default rather than aborting.
- A rollback that cannot find a previous binary keeps serving the unhealthy
  version and says so loudly, rather than exiting.
- Everything diagnostic is on `/health`, because that is the only diagnosis
  available for a machine nobody can reach.

**An update must replace the running process**, not notify and wait. Hence the
in-place restart, the socket handoff, and the whole probation apparatus — a
program that swaps itself out has to be able to prove the swap worked.

## Chosen

### Per-user, user-writable install directory

A binary in `/usr/local/bin` or `Program Files` generally cannot overwrite
itself: the directory belongs to root or Administrators. Rather than ship a
privileged helper on day one, the program assumes a directory the running user
owns.

**If wrong:** a privileged helper service is needed — a substantial component
with its own security surface and its own update problem. The current behaviour
degrades honestly rather than breaking: a read-only install directory makes the
updater report-only, so `/health` still says what it *would* install. See
[limitations.md](limitations.md#install-location).

### Distribution via public GitHub Releases

The brief asks for server components only if the scheme needs them. Using
GitHub Releases means it does not: releases, artifact hosting, and the signing
pipeline all live there.

**If wrong:** `release.Source` is the seam. A static source fetching
`manifest.json` from any HTTP host is perhaps sixty lines. Private repositories
need auth, which is more delicate than it looks — see
[limitations.md](limitations.md#hosting).

### Clients are online, but intermittently

A client may be off for weeks and miss several releases. Updates are therefore
**not sequential**: it jumps straight from whatever it is running to the newest
eligible release, and never expects to apply intermediate versions.

**If wrong** — if a release ever required passing *through* a specific version,
say for a data migration — this design would skip it. Nothing currently needs
that, and the word list schema is versioned separately precisely so data format
changes do not create such a requirement. If one ever did, the manifest would
need a "minimum version you must be on" field and the gate chain a step to
enforce it.

### A single instance owns an install directory

Two processes sharing one installation are guarded against with a kernel-held
lock, but not otherwise supported: no coordination, no leader election, no
shared state beyond the files on disk.

**If wrong** — if several instances ran from one directory deliberately — the
lock keeps them from corrupting each other during a swap, but they would fight
over which version is installed, and the probation state describes one
installation rather than one process. Running separate installs is the answer.

### CalVer dates are UTC, judged against the release server's clock

A release is eligible when its date has arrived, compared at day granularity,
using the `Date` header from the release server rather than the client's own
clock. A missing header fails closed.

**If wrong** — if a client is somewhere the server's clock is not a reasonable
authority — nothing breaks, but embargo timing follows the server's day
boundary rather than a local one. That is the intended trade: a client's clock
can be wrong in ways nobody notices, and the consequences run in both directions
(installing an embargoed release early, or refusing every release forever).

### Releases are cut by people who can be told things

The release process assumes a maintainer who reads documentation: not hotfixing
during another release's embargo without re-cutting it, bumping `DATA_VERSION`
when word lists change, rotating keys in the documented order.

**If wrong**, one of those has a machine check and the others do not. The
build-regression gate catches a staged release built before a hotfix and refuses
it loudly. Forgetting to bump `DATA_VERSION` simply means clients see no data
change. Retiring a signing key before its replacement has been adopted is
unrecoverable and has no check — only a documented procedure.

## Open questions

Written down rather than resolved, per the brief, each with the guess that was
acted on.

**Is a per-user install acceptable, or is a system-wide install with a
privileged helper expected?**
*Guessed: per-user is fine.* A privileged helper is a significant component and
the brief gave no sign one was wanted.

**Is GitHub an acceptable distribution channel, or is a bespoke update server
expected?**
*Guessed: GitHub is fine.* The brief asks for server components only if the
scheme requires them, which reads as permission to avoid requiring them.

**Is zero-downtime restart actually required, or is a sub-second gap
acceptable?**
*Guessed: a gap would be acceptable.* It was implemented on POSIX anyway,
because `execve` plus an inherited descriptor is cheap there — and deliberately
not on Windows, where the equivalent could only ever be tested in CI. See
[limitations.md](limitations.md#windows-restart-gap).

**How large is the fleet?**
*Guessed: small enough that unauthenticated GitHub API polling is acceptable.*
The default hourly interval with conditional requests keeps a client far inside
60 requests per hour, and jitter stops a fleet converging on one instant. A very
large fleet would want authentication or a CDN-fronted static feed.

**Is staged rollout needed — canaries, percentages, targeting a subset?**
*Guessed: no.* Staged *releases* control when a release goes live, not who gets
it. A rollout bucket derived from a stable client identifier would be a small
addition; choosing that identifier is the part needing a real answer. See
[limitations.md](limitations.md#rollout-control).
