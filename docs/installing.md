# Installing and running

For running a published release. To build from source or cut releases, see
[releasing.md](releasing.md).

## Give it its own directory

**This is the one choice that matters.** Tavernator keeps several files beside
its own binary:

```
tavernator          the program
tavernator.prev     the previous version, for rollback
wordlists.json      the installed word lists
state.json          update and rollback state
update.lock         single-flight lock
staging/            in-progress downloads
```

It also has to be able to *replace itself* there, which means the directory must
be writable by the user running it.

So do not drop it in `/usr/local/bin` or `Program Files`. Those belong to root or
Administrators, and a program that cannot write to its own directory cannot
update itself. It will still run — and `/health` will still report what it
*would* install — but the update will never be applied. See
[limitations.md](limitations.md#install-location).

Somewhere per-user is right:

| Platform | Suggested |
|---|---|
| macOS | `~/Applications/tavernator/` or `~/tavernator/` |
| Linux | `~/.local/share/tavernator/` |
| Windows | `%LOCALAPPDATA%\Tavernator\` |

## Download

Releases: <https://github.com/jefffroman/tavernator/releases>

Pick the artifact for your platform:

| | |
|---|---|
| macOS, Apple silicon | `tavernator_darwin_arm64` |
| macOS, Intel | `tavernator_darwin_amd64` |
| Linux x86-64 | `tavernator_linux_amd64` |
| Linux ARM64 | `tavernator_linux_arm64` |
| Windows x86-64 | `tavernator_windows_amd64.exe` |

Download it under its published name — the checksums below are keyed to that,
so renaming first breaks the check:

```sh
mkdir -p ~/tavernator && cd ~/tavernator
BASE=https://github.com/jefffroman/tavernator/releases/latest/download

curl -fsSLO "$BASE/tavernator_darwin_arm64"
```

**On macOS, download with `curl` rather than a browser.** A browser marks the
file `com.apple.quarantine`, and Gatekeeper then refuses to run a binary that is
only ad-hoc signed. If you already downloaded it that way:

```sh
xattr -d com.apple.quarantine tavernator_darwin_arm64
```

## Verify what you downloaded

Each release ships a verifier for every platform. Take the one matching your
binary:

```sh
curl -fsSLO "$BASE/tavernator-verify_darwin_arm64"
chmod +x tavernator-verify_darwin_arm64

curl -fsSLO "$BASE/manifest.json"
curl -fsSLO "$BASE/manifest.json.sig"

./tavernator-verify_darwin_arm64 -artifact tavernator_darwin_arm64
```

```
trusted key: 6f1602a313f1838e6d5326cd95e3a92e3d5ae376da7c8d2c350e7417011478df
signature:   OK   code 2026.07.19.4, data 2026.07.19.1, 5 platforms
artifact:    OK   tavernator_darwin_arm64 is the darwin/arm64 build of 2026.07.19.4
```

It exits non-zero if either check fails. The trust root is compiled into it, so
there is no key to paste, and it searches the manifest for your file's digest
rather than making you work out your own platform key first.

### Compare the key

**A verifier downloaded from the release page cannot, by itself, prove the
release page is honest.** Anyone able to replace the binary could replace the
verifier too.

That is what the printed key is for. Compare it against the one published in
[the repository README](https://github.com/jefffroman/tavernator) and in this
repository's git history — different paths, and ones an attacker would have to
compromise separately:

```
6f1602a313f1838e6d5326cd95e3a92e3d5ae376da7c8d2c350e7417011478df
```

If those agree, the manifest was signed by the key this project publishes, and
your download is the file that manifest declares.

### Or just the checksums

```sh
curl -fsSLO "$BASE/SHA256SUMS"
shasum -a 256 --ignore-missing -c SHA256SUMS
```

Quicker, and enough to catch a corrupt download — but it proves only that the
file is intact. `SHA256SUMS` is served from the same place as the binary and is
not signed, so it says nothing about origin.

### Why only the first install

Every update after this one is verified by the program itself, against the same
key, before anything is swapped — see [security.md](security.md). The first
install is the only one nothing has checked for you, which is why it is worth a
minute by hand.

## Put it in place

```sh
cd ~/tavernator
mv tavernator_darwin_arm64 tavernator
chmod +x tavernator
```

## Run it

```sh
./tavernator
```

It writes a config on first run, binds `127.0.0.1:8080`, and starts polling for
updates.

```
      ╔══════════════════════════════════╗
      ║        THE RUSTY TANKARD         ║
      ╚══════════════════════════════════╝

  ══════════════════════════════════════════════
   TAVERNATOR 2026.07.19.4
  ══════════════════════════════════════════════
```

| | |
|---|---|
| <http://127.0.0.1:8080/> | the sign, and the running version |
| <http://127.0.0.1:8080/name> | one name, as JSON |
| <http://127.0.0.1:8080/health> | version, update state, rollback history |

Change the port and anything else in the config — see
[configuration.md](configuration.md) for the file's location and every key.

## What happens next

Nothing you need to do. It checks for a new release every hour, and if it finds
one it verifies, installs, and restarts into it by itself. On macOS and Linux the
process keeps its pid and its listening socket, so the port is never unbound.

To watch:

```sh
curl -s localhost:8080/health | python3 -m json.tool
```

`code_version` is what is running. Under `update`, `last_check_result` and
`decision` say what happened at the last poll and why. `listener_inherited` is
`true` when the process arrived by update rather than by launch.

To check immediately instead of waiting for the poll:

```sh
curl -X POST localhost:8080/admin/check
```

That endpoint is loopback-only, because it makes the process download and install
code.

If an update ever fails to come up, the previous version is restored
automatically and the failed one is recorded under `probation` on `/health`. See
[updating.md](updating.md#probation).

## Keeping it running

Nothing here supervises the process, so if the machine reboots, something must
start it again. That also matters for recovery: if a version ever dies before it
can report anything, the watchdog restores the previous one — but a client whose
process is simply gone needs something to launch it.

- **macOS** — a `launchd` LaunchAgent in `~/Library/LaunchAgents/`
- **Linux** — a `systemd --user` unit
- **Windows** — a Startup shortcut or a scheduled task

Point it at the binary in your install directory. It will keep updating itself
underneath whatever starts it, and on macOS and Linux the pid survives an update,
so a supervisor tracking that pid is not disturbed.

## Turning updates off

```json
{ "updates_enabled": false }
```

The program runs normally and never contacts GitHub.

## Uninstalling

Delete the install directory and the config:

| Platform | Config |
|---|---|
| macOS | `~/Library/Application Support/tavernator/` |
| Linux | `~/.config/tavernator/` |
| Windows | `%AppData%\tavernator\` |

Nothing else is written anywhere — no services, no registry entries, no files
outside those two directories.
