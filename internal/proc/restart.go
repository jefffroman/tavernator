// Package proc replaces the running process with a new binary.
//
// This is deliberately behind an interface. Phase 5 ships the simplest thing
// that works everywhere — spawn a detached child and exit — so the end-to-end
// update path can be proven before the platform-specific work begins. Phase 6
// replaces the POSIX implementation with an execve that inherits the listening
// socket, and nothing above this package changes.
package proc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

// Spec describes the process to become.
type Spec struct {
	// Path is the binary to run.
	Path string
	// Args are the arguments after argv[0].
	Args []string
	// Env is appended to the current environment.
	Env []string
	// Inherit holds file descriptors to pass to the new process — the listening
	// socket, so it survives the swap. Honoured only where the platform can do
	// it; ignored by the spawn-and-exit implementation.
	Inherit []*os.File
}

// Restarter replaces this process with a new binary.
type Restarter interface {
	// Restart does not return on success. Any error means the swap did not
	// happen and the caller still owns its listener and must roll back.
	Restart(ctx context.Context, s Spec) error

	// ZeroDowntime reports whether the listening socket survives the swap. It is
	// surfaced on /health so the platform difference is observable rather than
	// hidden.
	ZeroDowntime() bool
}

// New returns the restarter for this platform.
func New() Restarter { return spawnRestarter{} }

// spawnRestarter starts a detached copy and exits.
//
// The port is unbound between the parent releasing it and the child binding it.
// That gap is the reason Phase 6 exists on POSIX, and the reason Windows keeps a
// documented limitation.
type spawnRestarter struct{}

func (spawnRestarter) Restart(_ context.Context, s Spec) error {
	cmd := exec.Command(s.Path, s.Args...)
	cmd.Env = append(os.Environ(), s.Env...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", s.Path, err)
	}
	// Release rather than Wait: the child must outlive this process, and holding
	// it as a child would mean exiting here leaves it reparented mid-startup
	// with a parent that is about to vanish anyway.
	if err := cmd.Process.Release(); err != nil {
		return fmt.Errorf("detach %s: %w", s.Path, err)
	}

	os.Exit(0)
	panic("unreachable")
}

func (spawnRestarter) ZeroDowntime() bool { return false }
