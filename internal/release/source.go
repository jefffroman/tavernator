package release

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrNoRelease means the feed is reachable but has published nothing. It is an
// ordinary state for a fresh repository, not a failure.
var ErrNoRelease = errors.New("no release published")

// Query carries what the client already knows, so the server can answer cheaply.
type Query struct {
	// ETag, if set, is sent as If-None-Match. A matching ETag yields a 304 with
	// no body, which on GitHub does not count against the rate limit — the
	// difference between polling politely and exhausting 60 requests an hour.
	ETag string
}

// Ref is one published release, as seen in the feed listing.
//
// This is deliberately cheap: a tag, a parsed version, and where to find the
// manifest. It is enough to decide whether a release is worth downloading,
// which means a release embargoed until next month costs a string parse rather
// than a manifest fetch, a signature verification, and a fortnight of cache.
type Ref struct {
	Tag     string
	Version Version

	ManifestURL  string
	SignatureURL string
}

// Listing is the result of polling the release feed.
type Listing struct {
	// NotModified reports that the feed is unchanged since the ETag in the
	// Query. Releases is nil in that case; ServerTime is still set.
	NotModified bool

	ETag string

	// ServerTime is the release server's own clock, from the HTTP Date header.
	// It is the authority for release-embargo decisions: a client's clock can be
	// wrong, and the consequences run in both directions — installing an
	// embargoed release early, or refusing every release forever.
	ServerTime time.Time

	// Releases is the complete current set. Callers must treat it as
	// authoritative and replace whatever they held before, never merge: a
	// release vanishing from this list is how a bad release is withdrawn, and
	// merging would defeat that.
	Releases []Ref
}

// Signed is a manifest and its detached signature, exactly as served.
//
// Raw must stay byte-for-byte as received: the signature covers these bytes, so
// any re-encoding on the way through would invalidate it.
type Signed struct {
	Raw []byte
	Sig []byte
}

// Source supplies releases.
//
// The split between List and Manifest is what keeps embargoed releases cheap.
// List returns only what the feed says exists; Manifest is called for the one
// release actually being considered.
//
// This interface is also the seam the whole update mechanism is tested through:
// the integration suite runs the real GitHub implementation against a local
// server speaking the same protocol, so the production code path is what gets
// exercised rather than a stub standing in for it.
type Source interface {
	// List returns the current release feed, or NotModified if the ETag still
	// matches.
	List(ctx context.Context, q Query) (Listing, error)

	// Manifest fetches one release's signed manifest.
	Manifest(ctx context.Context, ref Ref) (Signed, error)

	// Fetch opens an artifact for reading. The caller closes it.
	Fetch(ctx context.Context, a Artifact) (io.ReadCloser, error)

	// String identifies the source for logs and /health.
	String() string
}
