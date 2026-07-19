# How Tavernator updates itself

The premise that shapes everything here: **these are machines nobody can reach.**
A client that stops working stays stopped. So every decision below is biased
toward "keep running and complain" over "fail cleanly", and toward refusing an
update over installing a doubtful one.

## One cycle

```
poll the release feed          conditional GET; a 304 costs nothing
  ↓
select by tag                  CalVer date; a release not yet due is skipped here,
                               before anything is downloaded
  ↓
fetch the manifest             only for the one release under consideration
  ↓
verify the signature           over the raw bytes, before they are parsed
  ↓
apply the policy gates         embargo, blacklist, build regression, downgrade,
                               platform, data schema
  ↓
stage + digest-check           streamed to disk, hashed as it lands
  ↓
pre-flight the new binary      run it with --selfcheck while the old one is still installed
  ↓
swap                           rename current aside, rename new in
  ↓
record probation               fsynced before anything irreversible
  ↓
spawn the watchdog             from the binary just moved aside
  ↓
restart                        socket handed across; pid preserved on POSIX
  ↓
prove it                       the new version probes itself over HTTP
  ↓
promote, or roll back
```

## Selecting a release

The client lists releases rather than asking for the latest one. GitHub's
"latest" is the most recently *created* release, not the highest version — so a
release staged for a future date is hidden the moment any hotfix is published
after it, and would never install. Silently.

Selection happens on the **tag**, which is the CalVer version and therefore
carries its date. A release that is not yet due costs a string parse: no
manifest fetch, no signature check, nothing cached. When its date arrives, the
feed has not changed, so the poll is a 304 — and the client re-selects from the
cached tag list rather than returning early. Without that, an embargoed release
would wait for an unrelated publish that might never come.

Tag filtering is **only** an optimisation. Tags are unsigned and
attacker-controlled, so a mislabelled release costs at most a wasted download and
is still refused by the signed embargo gate. Tags decide what is worth
fetching; signatures decide what runs.

A release that disappears from the feed stops being installed: the cached
listing is replaced wholesale, never merged. Deleting a release is how a bad one
is withdrawn, and that has to actually work.

## The gates

Applied in order, in `internal/updater/evaluate.go`. The function is pure — no
clock, no network, no filesystem — so every gate is exhaustively testable.

1. **Signature**, over the raw bytes, *before parsing them*. Every later gate
   reads fields from the manifest and is only as trustworthy as this check.
   Parsing first would mean running a JSON decoder over attacker-controlled
   input in order to decide whether to trust that input.
2. **Parse and validate.** Only now are the bytes known to be ours.
3. **Embargo** — see below.
4. **Blacklist.** A version that has failed enough times is never retried.
5. **Build regression** — see below.
6. **Downgrade.** Refused even though the old release's signature is genuine.
7. **Platform.** A release with no build for this OS/arch is skipped, not failed.
8. **Data schema.** Word lists for a newer binary are skipped alone but taken
   alongside a code update, since the new binary reads them at startup.

### Staged releases

A release may be published early and dated forward, so a rollout can be timed to
an announcement. Clients hold it until its date, compared at day granularity —
the resolution CalVer expresses.

### Why the server's clock

Eligibility keys off the release server's HTTP `Date` header, never the client's
own clock. A machine with a dead CMOS battery, restored from an image, or with a
deliberately skewed clock would otherwise install an embargoed release early or
refuse every release forever. The server's clock is the one both sides agree on.

If the server sends no `Date`, the client **fails closed** and does not update.
Falling back to the local clock would reintroduce exactly the problem this
avoids.

### Build regressions

Staging creates a gap between building a release and shipping it. A hotfix
published inside that gap is *lower-versioned but newer-built* — so on its date,
the staged release would install and silently revert the fix. No version
comparison can catch that, because by version it genuinely is newer.

Manifests carry `built_at`, and a release built before the running version is
refused with an explanation that it must be re-cut. This is ultimately a
release-engineering error; the point is that it fails loudly instead of silently.

## Installing

The download is streamed to a staging directory *inside the install directory*
and hashed as it lands. Staging elsewhere would be a bug: `rename` is atomic only
within one filesystem, and the system temp directory is frequently a separate
mount, which would silently downgrade the swap to a copy.

The swap is **rename-away-first**: move the current binary aside, then move the
new one in. Windows forces this — `os.Rename` must delete its destination, and a
running `.exe` cannot be deleted, though it *can* be renamed. It behaves
identically on POSIX, so the installer needs no platform-specific code.

### Pre-flight

Before any swap, the *old* process runs the staged binary with `--selfcheck` and
requires a clean exit reporting the expected version. This catches a wrong
architecture, a missing shared library, a corrupted-but-correctly-hashed
artifact, and an unsigned `darwin/arm64` binary that the kernel refuses to exec —
all while the working version is still the installed one. It turns a bricked
client into a merely rejected update, and it is the cheapest large win in the
design.

The self-check also reports the word list schema range the new binary supports,
which is checked against the incoming data before either is committed.

## The restart

On POSIX the process replaces itself with `execve`: same process, same pid, new
program. The listening socket is duplicated **before** the drain — `Shutdown`
closes the listener, and with it the socket and everything queued behind it,
unless something else holds a reference. Holding a duplicate keeps the port bound
and the kernel accept backlog alive, so connections arriving mid-restart wait
and are served by the new process rather than refused.

Preserving the pid also means whatever supervises the program keeps tracking the
same process across the update.

Windows has no `execve`, so it spawns a successor and exits, leaving a
sub-second window where the port is unbound. `/health` reports
`zero_downtime_restart: false` there. See
[limitations.md](limitations.md#windows-restart-gap).

## Probation

A newly installed version has to prove it works.

Before the swap, the client writes and fsyncs a state file naming what is being
attempted and what it replaces. That file is the only thing that survives the
restart: a process replacing itself cannot carry anything in memory across that
line.

The new version, as its **first durable act** — before loading word lists, before
binding a socket, before anything that could panic — increments an attempt
counter and fsyncs it. A version that dies during startup leaves no other trace,
and this counter is what lets a later start notice the pattern and roll back.

It then probes itself over the network: `/health` for the version, `/name` for a
real generated name. A binary can start, bind, and still be unable to serve, or
serve with word lists that failed to load. Only real requests tell those apart.

- **Healthy** → probation cleared. Done.
- **Unhealthy** → previous binary restored, version blacklisted, process restarts
  into the old one.
- **Too many attempts** → the next start rolls back without waiting.

A rollback is **never itself put on probation**. Clearing the phase matters as
much as blacklisting: otherwise the restored binary goes on trial, fails to prove
itself, and reverts again, forever.

## The watchdog

Three layers cover three distinct failures:

| Failure | Caught by |
|---|---|
| Binary cannot run at all | pre-flight `--selfcheck` |
| Starts, records an attempt, then dies | durable attempt counter |
| Dies *before* recording anything | **watchdog** |

The third case has no live process to notice and no counter to trip, so
something outside must watch. Just before the swap, the client spawns a detached
watchdog **from the binary it just moved aside** — known-good code, because it is
the code making the decision, which also guarantees it understands the watchdog
flags.

The watchdog watches the **state file, never the network.** A probing watchdog
concludes a version is unhealthy whenever it cannot reach it — which also happens
on a firewall prompt, a machine bound to an unexpected interface, or a laptop
that slept. Reverting a *healthy* version is worse than recovering slowly: it is
silent, and it recurs on every update. The only thing that clears probation is
the new version deciding for itself that it is well.

Its deadline derives from the probe timeout rather than being a separate
constant, so the two cannot drift apart. A healthy version promotes within one
probe timeout and an unhealthy one reverts itself at that same deadline — so by
the time the watchdog wakes, either outcome is recorded and it stands down. It
only ever acts in the case it exists for.

It stands down whenever it is unsure: state unreadable, update lock held, a
different version now in play, or the version resolved while it was acquiring the
lock. Every ambiguous path defers to the slower attempt counter rather than
reverting on a guess.

## The blacklist

A version that has failed `max_update_attempts` times is never installed again.
Without it, the client reinstalls the same broken release on every poll and
oscillates between two versions indefinitely.

Each failure advances the count **whether or not the version lived long enough to
count it itself** — the watchdog's case exactly, where the successor never ran
any of this code.

## Crash recovery

- Every state write is temp-file, fsync, rename, fsync-directory. A power loss
  leaves the old state or the new one, never a torn file.
- A crash between the swap's two renames leaves no current binary. Startup
  detects that and restores the backup.
- Partial downloads left by a crash are swept at startup.
- A single-flight lock — `flock` on POSIX, an exclusive `CreateFile` handle on
  Windows, both kernel-held so they cannot outlive a crash — stops two processes
  racing on the same installation.
- The lock is released **before** the restart. A `flock` survives `execve`, so a
  process that restarted while holding it would hand its successor a lock it did
  not know it held, and the *next* update would deadlock.

## Diagnosis

`/health` reports the running code and data versions, the last check and its
result, the latest version seen, the decision in plain words, probation state,
the blacklist, and the last rollback with its reason.

A client stuck on an old version can be diagnosed without shell access, which is
the only kind of diagnosis available for machines nobody can reach.
