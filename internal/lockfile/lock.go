// Package lockfile provides a single-flight lock over an installation.
//
// Two processes updating the same install directory would race on the rename
// dance and could leave no working binary at all. The lock is kernel-held on
// both platforms, so it is released automatically when a process exits or is
// killed — no stale-lock reaping, no PID liveness guessing, no lock that
// outlives a crash and wedges the installation permanently.
package lockfile

import "errors"

// ErrLocked means another process is already updating this installation. It is
// an ordinary outcome, not a failure: the other process is doing the work.
var ErrLocked = errors.New("update lock is held by another process")

// Lock is an acquired update lock.
type Lock struct {
	path string
	// handle is the platform-specific descriptor keeping the lock alive.
	handle lockHandle
}

// Path returns the lock file's path.
func (l *Lock) Path() string { return l.path }

// Acquire takes the update lock without blocking, returning ErrLocked if
// another process holds it.
//
// Non-blocking is deliberate. A poll that finds the lock held should simply
// come back next interval; blocking would pile up goroutines waiting on an
// update that may itself be about to restart the process.
func Acquire(path string) (*Lock, error) { return acquire(path) }

// Release drops the lock.
func (l *Lock) Release() error { return l.release() }
