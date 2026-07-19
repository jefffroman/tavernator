# Known limitations

Each of these is a deliberate stopping point, not an oversight. Where a remedy
exists and was not taken, the reason is given.

## Windows restart gap

POSIX passes the listening socket through `execve`, so the port is never unbound
and no connection is refused. **Windows has no `execve`**, so it spawns a
successor and exits, leaving a sub-second window where connections are refused.
`/health` reports `zero_downtime_restart: false` there, so the difference is
observable rather than hidden.

**The remedy not taken:** `WSADuplicateSocket` can hand a socket to another
process, which is the moral equivalent of the POSIX descriptor handoff and would
close the gap without needing a supervisor process.

**Why not:** development was on macOS, so that code path could only ever be
exercised in CI. Shipping unverifiable platform-specific machinery in the one
component whose failure mode is "every client stops working" is a poor trade for
removing a sub-second gap. The seam it would slot into (`netx.Handoff`) already
exists.

## Hosting

**Private repositories are unsupported.** The client sends no credentials, so a
private repo returns 404. Adding a token is straightforward; doing it *safely* is
the work, because GitHub redirects asset downloads to a separate storage host and
a token must not follow that redirect. That deserves its own tests rather than
being added casually.

**Non-GitHub hosting works only by imitation.** `api_base_url` and `repo` are
configurable, so GitHub Enterprise works today. Anything else has to serve
GitHub's JSON shape at GitHub's paths — which is possible but undesigned.

The `release.Source` interface is the seam: a static source fetching
`manifest.json` from any plain HTTP host would be perhaps sixty lines and would
make S3, nginx, a CDN, or a NAS first-class. It was scoped out, not ruled out.

## Signing

The signing key lives in a GitHub Actions secret, which is not an HSM. See
[security.md](security.md#known-exposure) for the mitigations in place and the
real fix that is not.

## First-install verification

Every update after the first is verified by the program itself. The **first**
install is the one nothing has checked, so each release ships
`tavernator-verify` for every platform, with the trust root compiled in — no Go
toolchain, no source checkout, no key to paste. See
[installing.md](installing.md#verify-what-you-downloaded).

What remains is the bootstrap problem, and it cannot be solved by shipping more
things from the same place: **a verifier downloaded from the release page cannot
prove the release page is honest.** Anyone able to replace the binary could
replace the verifier alongside it.

The verifier therefore prints the key it trusts, so it can be compared against
the one published in the README and in git history — separate paths an attacker
would have to compromise separately. That converts the question from "is this
download intact" to "does this key match the one the project publishes
elsewhere", which is a question a person can actually answer.

**The remedy not taken:** a transparency log, or distribution through a channel
with independent trust — a package manager, or a key published somewhere with
its own signing chain. Both are real answers; both are well beyond this
exercise.

## Install location

Per-user installs only. A binary installed to `/usr/local/bin` or
`Program Files` generally cannot replace itself, because the directory belongs to
root or Administrators.

This is checked at **startup**, not at update time: a read-only install directory
makes the updater report-only rather than disabling it, so `/health` still says
what it *would* install. That is far more useful for diagnosis than silence.

**The remedy not taken:** a privileged helper service, which is a substantial
component with its own security surface.

## Rollout control

Every client that sees an eligible release installs it. There is no staged or
percentage-based rollout, no canary, and no way to target a subset of the fleet.
Staged releases control *when* a release goes live, not *who* gets it.

A rollout bucket derived from a stable client identifier would be a small
addition; deciding what that identifier should be is the part that needs thought.

## Update reach

**Withdrawal prevents spread, it does not recall.** Deleting a release stops
further clients installing it, but clients that already have it keep it. Recall
means publishing a higher version.

**A client that never starts never recovers.** All three recovery layers need the
program to run at least once more, whether by a supervisor, a login item, or a
person. Nothing here can start a program on a machine where nothing is running.

## Platform coverage

Built for `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, and
`windows/amd64`. A client on any other platform polls, finds no artifact for
itself, and reports that on `/health` — correctly treated as "not targeted yet"
rather than an error.

Windows on ARM is not built. Nothing prevents it; it simply was not needed.

## Testing

**Windows is validated only in CI.** The full suite — unit and integration —
passes on `windows-latest`, so the swap, the rollback, the lock, and the
spawn-and-exit restart are all genuinely exercised there. But development was on
macOS, so nothing was ever run on Windows outside CI, and no manual verification
backs it up.

That distinction earned itself. The first CI run failed every Windows
integration test and uncovered two bugs that would have made self-update
completely inoperative on that platform: staged files were named without an
executable extension, so the pre-flight could never run one; and the rollback
renamed the replacement *onto* the running binary, which Windows refuses because
replacing a file means deleting it. Both were in the area flagged here as most
likely to surprise, and neither was visible from a POSIX workstation.

The remaining risk is the anti-virus retry loop around renames. It is exercised
in CI but CI runners are not a representative anti-virus environment, so an
intermittent `ERROR_ACCESS_DENIED` in the field is still plausible.

**No concurrent load test across a restart.** The integration suite asserts that
`execve` happened in place by checking the pid is preserved, which is
deterministic and would catch a silent fallback to spawn-and-exit. A concurrent
load generator asserting zero dropped requests was considered and skipped as the
most flake-prone thing that could be added; a manual check across a real restart
recorded 400 sequential requests and zero refusals.

**One rollback scenario is set up rather than provoked.** Reaching "a version
starts, records an attempt, then dies" for real means shipping a binary that does
exactly that. The test seeds the state file instead. The watchdog's scenario —
a version that dies before recording anything — *is* provoked genuinely, with an
artifact that passes the pre-flight and then exits.
