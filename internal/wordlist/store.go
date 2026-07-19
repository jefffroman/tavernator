package wordlist

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
)

// defaultJSON is compiled into the binary as a last-resort fallback. If the
// word lists on disk are missing or corrupt, the process still starts and still
// generates names — it complains on /health rather than refusing to run.
// Failing toward "running and loud" beats failing toward "dead" for software we
// cannot reach once deployed.
//
//go:embed default_wordlists.json
var defaultJSON []byte

// Store holds the active word lists behind an atomic pointer.
//
// This is the seam that makes data hot-reload possible: Swap publishes a new
// set to every in-flight request without a lock, without a restart, and without
// the generator knowing a reload happened. Readers hold a *Lists for the
// duration of a call, so a swap mid-request is safe — the old value stays alive
// until its last reader is done.
type Store struct {
	v atomic.Pointer[Lists]
}

// NewStore returns a Store holding the given lists, which must already be valid.
func NewStore(l *Lists) *Store {
	var s Store
	s.v.Store(l)
	return &s
}

// NewStoreFromDefaults returns a Store holding the embedded fallback lists.
func NewStoreFromDefaults() (*Store, error) {
	l, err := Defaults()
	if err != nil {
		return nil, err
	}
	return NewStore(l), nil
}

// Defaults parses the embedded fallback lists. An error here means the binary
// itself is malformed, which the package's own tests exist to prevent.
func Defaults() (*Lists, error) {
	l, err := Parse(defaultJSON)
	if err != nil {
		return nil, fmt.Errorf("embedded default word lists are invalid: %w", err)
	}
	return l, nil
}

// LoadFirst builds a Store from the first of paths that parses, falling back to
// the embedded defaults.
//
// Falling back rather than failing is the point. A client whose data file is
// corrupt should keep generating names and complain, not refuse to start: these
// are machines nobody can reach to fix. The retained previous file is tried
// before the defaults so a bad data release degrades to the last known-good
// vocabulary rather than all the way back to what shipped with the binary.
//
// usedPath is the file that was accepted, or "" when the embedded defaults were.
// rejected describes candidates that existed but could not be used, so the
// caller can say what went wrong instead of silently serving something else.
func LoadFirst(paths ...string) (s *Store, usedPath string, rejected []error, err error) {
	for _, path := range paths {
		lists, parseErr := ParseFile(path)
		switch {
		case parseErr == nil:
			return NewStore(lists), path, rejected, nil
		case errors.Is(parseErr, os.ErrNotExist):
			// Ordinary on a fresh install; not worth reporting.
		default:
			rejected = append(rejected, parseErr)
		}
	}

	store, err := NewStoreFromDefaults()
	if err != nil {
		return nil, "", rejected, err
	}
	return store, "", rejected, nil
}

// Load returns the active lists. Never nil for a Store built by this package.
func (s *Store) Load() *Lists { return s.v.Load() }

// Swap publishes new lists and returns the previous set.
func (s *Store) Swap(l *Lists) *Lists { return s.v.Swap(l) }
