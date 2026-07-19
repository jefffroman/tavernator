//go:build windows

package proc

// New returns the restarter for this platform.
//
// Windows has no execve, so there is nothing to hand a descriptor to: the only
// option is to start a successor and exit. See netx.Handoff for why the
// WSADuplicateSocket route was deliberately not taken.
func New() Restarter { return Spawn() }
