# Configuration

The config lives **outside** the install directory, so replacing or reinstalling
the program never destroys settings:

| Platform | Path |
|---|---|
| Linux | `~/.config/tavernator/config.json` |
| macOS | `~/Library/Application Support/tavernator/config.json` |
| Windows | `%AppData%\tavernator\config.json` |

Override with `--config <path>`. It is written with defaults on first run.

## Keys

```json
{
  "schema": 1,
  "updates_enabled": true,
  "repo": "jefffroman/tavernator",
  "api_base_url": "https://api.github.com",
  "check_interval": "1h0m0s",
  "check_jitter": "10m0s",
  "listen_addr": "127.0.0.1:8080",
  "probe_timeout": "30s",
  "drain_timeout": "15s",
  "max_update_attempts": 2
}
```

| Key | Default | Notes |
|---|---|---|
| `updates_enabled` | `true` | Turns the update loop off entirely. |
| `repo` | `jefffroman/tavernator` | `owner/name`. Build-time settable — see [releasing.md](releasing.md#forking). |
| `api_base_url` | `https://api.github.com` | GitHub Enterprise: `https://ghe.example.com/api/v3`. Plaintext `http` is permitted only to loopback. |
| `check_interval` | `1h` | Minimum 1m. |
| `check_jitter` | `10m` | Must be less than the interval. Spreads a fleet's polls. |
| `listen_addr` | `127.0.0.1:8080` | Overridable with `--addr`. |
| `probe_timeout` | `30s` | How long a new version has to prove itself. Also derives the watchdog's deadline. |
| `drain_timeout` | `15s` | How long a restart waits for in-flight requests. |
| `max_update_attempts` | `2` | Failures before a version is blacklisted. |

Durations are human strings — `6h`, `90s`, `1h30m` — because this file is meant
to be edited by hand and nobody should have to type a nanosecond count.

## Behaviour worth knowing

**Missing keys take their defaults.** A client that will not start is a client
nobody can fix remotely, so an absent key is never fatal.

**Unknown keys are preserved across a rewrite.** The scenario is concrete: a
client updates to a version that adds a setting, that version is rolled back, and
the older binary rewrites the file. Without preservation it would silently delete
settings it did not understand.

**The file is rewritten only when its canonical form actually differs**, so an
ordinary start does not churn its mtime.

**A malformed file is fatal**, unlike a missing key — it is more likely to be a
mistake worth surfacing than something to paper over.

## Jitter

Two different kinds, deliberately not the same knob:

- `check_jitter` is absolute spread on the poll interval, so clients deployed
  together do not converge on one instant and hit the release host in the same
  second.
- Short delays — the first check after start, and retry backoff — use a
  proportional spread instead. Applying a ±10m spread to a 5s initial delay or a
  30s retry produces nonsense; conflating the two was a real bug caught by tests.

## Rate limits

Unauthenticated GitHub API access is 60 requests per hour per IP. The default
hourly interval with conditional requests stays far inside that: an unchanged
feed answers `304`, which does not count against the limit, and a settled client
does not re-download the manifest it already has.

If a client is rate-limited, `/health` says so and suggests raising
`check_interval`.
