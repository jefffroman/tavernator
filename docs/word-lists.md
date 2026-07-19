# Word lists

Names are one word from the adjective table plus one from the noun table:
*The Rusty Tankard*, *The Moonlit Kraken*.

Word lists are **versioned independently of the binary** and apply **without a
restart**. Changing the vocabulary is not a code release, does not risk the
client failing to come back up, and costs no downtime.

## The file

`internal/wordlist/default_wordlists.json` is compiled into the binary as a
last-resort fallback. The same shape is published as a release artifact.

```json
{
  "schema": 1,
  "version": "2026.07.19.1",
  "adjectives": ["Rusty", "Purple", "Gilded"],
  "nouns": ["Tankard", "Dragon", "Griffin"]
}
```

| Field | Meaning |
|---|---|
| `schema` | Format version. See [below](#changing-the-schema). |
| `version` | CalVer, moving independently of the code version. |
| `adjectives`, `nouns` | The tables. Both must be non-empty. |

Validation is deliberately strict — these files arrive over the network, and a
malformed one that parses but generates empty names is worse than one rejected
outright. Blank entries, invalid UTF-8, an empty table, or a missing version are
all refused.

## Adding words

1. Edit `internal/wordlist/default_wordlists.json`.
2. Bump `version` to today's CalVer date, e.g. `2026.08.14.1`.
3. `go test ./internal/wordlist/` — the embedded lists have their own test,
   because if they are broken a client whose data file is also corrupt has
   nothing left to fall back to.
4. Commit, then cut a release: see [releasing.md](releasing.md#a-word-list-only-release).

Names are drawn uniformly, so both tables contribute equally to the variety.
Forty of each gives 1,600 signs.

## How a change reaches clients

A word-list-only release keeps `code_version` unchanged and points its code
artifacts at the binaries already published — absolute URLs in the manifest are
what make that possible. The release tag still advances, so clients notice it.

On seeing one, a client downloads the file, verifies its digest against the
signed manifest, **parses and validates it**, commits it, and swaps it into the
live store with an atomic pointer write. The next request uses the new
vocabulary. The process is not restarted and its pid does not change.

Parsing before committing matters: a file can hash correctly and still be
unusable, and installing word lists that generate empty names would be a silent
product failure rather than a loud one.

## Where lists are loaded from

In order, first usable wins:

1. `wordlists.json` in the install directory — the installed release
2. `wordlists.prev.json` — the previous one, retained
3. the copy compiled into the binary

A corrupt data file therefore degrades to the last known-good vocabulary rather
than all the way back to what shipped, and a client with *every* file on disk
corrupt still starts and still generates names. It complains on `/health`
instead of refusing to run — which is the right bias for machines nobody can
reach.

## Rollback coupling

Word lists installed **as part of** a code update are rolled back with it, so the
installation never ends up with new data under old code. Word lists that arrived
**on their own** are not, because they were never that update's to take back.

The `data_rolled_forward` flag recorded before the swap is the only thing that
can tell those apart afterwards, once the process that knew has been replaced.

## Changing the schema

`schema` exists so a binary can tell whether it is able to read a file at all.
Each binary declares a supported range (currently 1–1) and reports it in
`--selfcheck`, which the updater checks against incoming data before committing
anything.

Adding an *optional* field does not need a bump — unknown fields are tolerated by
design, so one data release can serve a fleet running mixed code versions. Bump
only when a change would make the file unreadable to existing binaries.

When you do bump it:

1. Raise `SchemaMax` in `internal/wordlist/lists.go` and teach the parser.
2. Release that binary **first**, and let it roll out.
3. Only then publish data using the new schema.

Data ahead of the binaries is skipped on its own and applied only alongside a
code update that can read it. Getting the order wrong does not break anything —
it just means the data sits unapplied until the code catches up.
