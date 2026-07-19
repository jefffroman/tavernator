// Package probation tracks whether a freshly installed version has proved
// itself, and remembers the ones that never did.
//
// This is the state that has to survive the restart boundary. A process that
// installs an update and replaces itself cannot hold anything in memory across
// that line, so everything the successor needs to know — that it is on trial,
// what it replaced, how many times it has already failed — lives in a file that
// is written and fsynced before the swap.
//
// The failure this exists to prevent is the expensive one: a release that does
// not start, on machines nobody can reach.
package probation

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/jefffroman/tavernator/internal/atomicfile"
)

// Schema is the state file format version.
const Schema = 1

// Phase is where an installation is in its life.
const (
	// Idle: nothing is being proved. The steady state.
	Idle = "idle"
	// Pending: an update has been installed and the restart has not happened
	// yet. A process that finds this and is not the new version crashed
	// somewhere in the swap.
	Pending = "pending"
	// Probation: the new version is running and has not yet proved it can serve.
	Probation = "probation"
)

// Failure records a version that failed to come up.
type Failure struct {
	Attempts  int    `json:"attempts"`
	LastError string `json:"last_error,omitempty"`
	At        string `json:"at,omitempty"`
}

// Rollback records the most recent revert, so /health can explain why a client
// is running an older version than the feed offers.
type Rollback struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
	At     string `json:"at"`
}

// State is the on-disk record.
type State struct {
	Schema int    `json:"schema"`
	Phase  string `json:"phase"`

	FromVersion string `json:"from_version,omitempty"`
	ToVersion   string `json:"to_version,omitempty"`

	// Attempts counts how many times ToVersion has started. It is incremented
	// and fsynced as the very first thing a probationary process does, so a
	// version that panics immediately still leaves durable evidence that it
	// tried.
	Attempts int `json:"attempts"`

	// DataRolledForward records that word lists were installed alongside the
	// code, so a revert takes them back too and the installation stays
	// internally consistent.
	DataRolledForward bool `json:"data_rolled_forward,omitempty"`

	StartedAt string `json:"started_at,omitempty"`

	// FailedVersions is the blacklist. Without it a broken release is
	// reinstalled on every poll, forever.
	FailedVersions map[string]Failure `json:"failed_versions,omitempty"`

	LastRollback *Rollback `json:"last_rollback,omitempty"`
}

// OnProbation reports whether the running version is the one being proved.
//
// The version comparison matters: a state file saying "probation" while a
// *different* version is running means a revert already happened, and this
// process is the restored one rather than the one on trial.
func (s State) OnProbation(runningVersion string) bool {
	return (s.Phase == Pending || s.Phase == Probation) && s.ToVersion == runningVersion
}

// IsRevertResult reports that this process is the result of a revert: state
// still names an update, but a different version is running.
func (s State) IsRevertResult(runningVersion string) bool {
	return (s.Phase == Pending || s.Phase == Probation) && s.ToVersion != runningVersion
}

// Store is the state file.
type Store struct {
	path string

	mu    sync.Mutex
	state State
	now   func() time.Time
}

// Open loads the state file, treating a missing one as idle.
//
// A corrupt state file is also treated as idle rather than as a fatal error. It
// costs one missed rollback; refusing to start would cost the whole client, and
// there would be no way to fix it remotely.
func Open(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now}

	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.state = State{Schema: Schema, Phase: Idle}
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("read probation state %s: %w", path, err)
	}

	if err := json.Unmarshal(raw, &s.state); err != nil {
		s.state = State{Schema: Schema, Phase: Idle}
		return s, nil
	}
	if s.state.Phase == "" {
		s.state.Phase = Idle
	}
	return s, nil
}

// State returns a copy of the current state.
func (s *Store) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Blacklist reports how many times each version has failed to start.
func (s *Store) Blacklist() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make(map[string]int, len(s.state.FailedVersions))
	for v, f := range s.state.FailedVersions {
		out[v] = f.Attempts
	}
	return out
}

// Begin records that an update is about to be installed and restarted into.
//
// Called before the swap, so that whatever happens next — a clean restart, a
// crash between the two renames, a version that panics on startup — there is a
// durable record naming what was attempted and what it replaced.
func (s *Store) Begin(from, to string, dataRolledForward bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state.Phase = Pending
	s.state.FromVersion = from
	s.state.ToVersion = to
	s.state.Attempts = 0
	s.state.DataRolledForward = dataRolledForward
	s.state.StartedAt = s.now().UTC().Format(time.RFC3339)
	return s.saveLocked()
}

// RecordAttempt marks another start of the version on probation and returns the
// running total.
//
// This must be the first durable act of a probationary process, before anything
// that could panic. A version that dies in init() leaves no other trace, and
// this counter is what lets a later start notice it has been failing and roll
// back — self-healing without needing a live process to do it.
func (s *Store) RecordAttempt() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state.Phase = Probation
	s.state.Attempts++
	return s.state.Attempts, s.saveLocked()
}

// Promote records that the version on probation proved itself.
func (s *Store) Promote() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state.Phase = Idle
	s.state.ToVersion = ""
	s.state.FromVersion = ""
	s.state.Attempts = 0
	s.state.DataRolledForward = false
	s.state.StartedAt = ""
	return s.saveLocked()
}

// Fail blacklists a version and clears the probation.
//
// Clearing matters as much as blacklisting: the restored version must not
// itself be put on trial. A revert that leaves probation set would place the
// known-good binary on probation, and a failure to prove *that* would revert
// again, forever.
func (s *Store) Fail(version, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state.FailedVersions == nil {
		s.state.FailedVersions = map[string]Failure{}
	}
	// Every failure must advance the count, even when the version never got far
	// enough to record a start of its own.
	//
	// That is the watchdog's case exactly: a successor that dies before running
	// any of this code leaves Attempts at zero, so taking the maximum alone
	// would record one failure, then one again, and again — never reaching the
	// threshold, and reinstalling the same broken release forever. Incrementing
	// makes each failure count whether or not the version lived long enough to
	// count it itself.
	f := s.state.FailedVersions[version]
	f.Attempts = max(f.Attempts+1, s.state.Attempts)
	f.LastError = reason
	f.At = s.now().UTC().Format(time.RFC3339)
	s.state.FailedVersions[version] = f

	s.state.LastRollback = &Rollback{
		From:   version,
		To:     s.state.FromVersion,
		Reason: reason,
		At:     f.At,
	}

	s.state.Phase = Idle
	s.state.ToVersion = ""
	s.state.FromVersion = ""
	s.state.Attempts = 0
	s.state.DataRolledForward = false
	s.state.StartedAt = ""
	return s.saveLocked()
}

// ClearProbation drops probation without blacklisting anything. Used when a
// process discovers it is the result of a revert that already happened.
func (s *Store) ClearProbation() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state.Phase = Idle
	s.state.ToVersion = ""
	s.state.FromVersion = ""
	s.state.Attempts = 0
	s.state.DataRolledForward = false
	s.state.StartedAt = ""
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	s.state.Schema = Schema
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode probation state: %w", err)
	}
	// atomicfile fsyncs the contents and the directory entry, so a power loss
	// leaves either the old state or the new one — never a torn file, which
	// here would be unrecoverable.
	if err := atomicfile.Write(s.path, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("write probation state: %w", err)
	}
	return nil
}
