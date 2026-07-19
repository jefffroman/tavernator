//go:build !windows

package proc

import (
	"context"
	"fmt"
	"os"
	"syscall"
)

// New returns the restarter for this platform.
func New() Restarter { return execRestarter{} }

// execRestarter replaces the process image in place.
//
// syscall.Exec is execve: same process, same pid, new program. Descriptors
// survive unless marked close-on-exec, which is how the listening socket comes
// across — see netx.Handoff.
//
// Preserving the pid matters beyond tidiness. Whatever supervises this program
// in the field — systemd, launchd, a pid file, a user's process list — keeps
// tracking the same process across the update rather than watching one vanish
// and an unrelated one appear.
type execRestarter struct{}

func (execRestarter) Restart(_ context.Context, s Spec) error {
	// Descriptors in s.Inherit have already had close-on-exec cleared by
	// netx.Handoff, so they simply persist across the call. Nothing more is
	// needed here: execve keeps the descriptor table.
	err := syscall.Exec(s.Path, append([]string{s.Path}, s.Args...), append(os.Environ(), s.Env...))
	// Exec only returns on failure.
	return fmt.Errorf("exec %s: %w", s.Path, err)
}

func (execRestarter) ZeroDowntime() bool { return true }
