package release

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrNoRelease means the feed is reachable but has published nothing yet. It is
// an ordinary state for a fresh repository, not a failure.
var ErrNoRelease = errors.New("no release published")

// Query carries what the client already knows, so the server can answer cheaply.
type Query struct {
	// ETag, if set, is sent as If-None-Match. A matching ETag yields a 304 with
	// no body, which on GitHub does not count against the rate limit — the
	// difference between polling politely and exhausting 60 requests an hour.
	ETag string
}

// Snapshot is the result of one poll.
type Snapshot struct {
	// NotModified reports that the feed is unchanged since the ETag in the
	// Query. Raw and Signature are nil in that case; ServerTime is still set.
	NotModified bool

	ETag string

	// ServerTime is the release server's own clock, from the HTTP Date header.
	// It is the authority for release-embargo decisions: a client's clock can be
	// wrong, and the consequences run in both directions — installing an
	// embargoed release early, or refusing every release forever.
	ServerTime time.Time

	// Raw is the exact manifest bytes as served. It must stay exactly as
	// received: the signature covers these bytes, so any re-encoding on the way
	// through would invalidate it.
	Raw []byte

	// Signature is the decoded detached signature over Raw.
	Signature []byte

	// Tag is the release tag, for logging.
	Tag string
}

// Source supplies releases.
//
// This interface is the seam the entire update mechanism is tested through: the
// integration suite runs the real GitHub implementation against a local server
// that speaks the same protocol, so the production code path is what gets
// exercised rather than a stub standing in for it.
type Source interface {
	// Latest returns the current release, or NotModified if the ETag still
	// matches.
	Latest(ctx context.Context, q Query) (Snapshot, error)

	// Fetch opens an artifact for reading. The caller closes it.
	Fetch(ctx context.Context, a Artifact) (io.ReadCloser, error)

	// String identifies the source for logs and /health.
	String() string
}
