package wordlist

import (
	_ "embed"
	"fmt"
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

// Load returns the active lists. Never nil for a Store built by this package.
func (s *Store) Load() *Lists { return s.v.Load() }

// Swap publishes new lists and returns the previous set.
func (s *Store) Swap(l *Lists) *Lists { return s.v.Swap(l) }
