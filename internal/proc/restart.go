// Package proc replaces the running process with a new binary.
//
// Two implementations, chosen by build tag. POSIX uses execve, which preserves
// the pid and carries the listening socket across on an inherited descriptor.
// Windows has no execve, so it spawns a successor and exits, leaving a brief
// window where the port is unbound.
//
// The interface exists so nothing above this package has to know which it got.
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
	// Inherit holds descriptors that must survive the swap — the listening
	// socket. They must already have close-on-exec cleared; netx.Handoff does
	// that. Ignored by implementations that cannot pass descriptors.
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

// Spawn returns a restarter that starts a successor and exits.
//
// This is the Windows implementation, and the fallback anywhere the socket
// handoff is unavailable — an unexpected listener type, or a descriptor the
// kernel refuses to duplicate. Falling back costs a sub-second gap; refusing to
// restart would leave the old code running against a new binary on disk, which
// is worse.
func Spawn() Restarter { return spawnRestarter{} }

type spawnRestarter struct{}

func (spawnRestarter) Restart(_ context.Context, s Spec) error {
	cmd := exec.Command(s.Path, s.Args...)
	cmd.Env = append(os.Environ(), s.Env...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", s.Path, err)
	}
	// Release rather than Wait: the successor must outlive this process.
	if err := cmd.Process.Release(); err != nil {
		return fmt.Errorf("detach %s: %w", s.Path, err)
	}

	os.Exit(0)
	panic("unreachable")
}

func (spawnRestarter) ZeroDowntime() bool { return false }
