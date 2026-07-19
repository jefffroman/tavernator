//go:build windows

package netx

import (
	"net"
	"os"
)

// Handoff is unavailable on Windows.
//
// Windows has no execve, so there is no process image to hand a descriptor to.
// The restart is therefore spawn-and-exit, which leaves a brief window where
// the port is unbound and connections are refused. /health reports
// zero_downtime_restart false so the difference is observable rather than
// hidden.
//
// This is closable without a supervisor: Windows sockets can be duplicated
// across processes with WSADuplicateSocket, which is the moral equivalent of
// the POSIX descriptor handoff. It is deliberately not implemented here.
// Development is on macOS, so that code path could only ever be exercised in
// CI, and shipping unverifiable platform-specific machinery in the one
// component whose failure mode is "every client stops working" is a poor trade
// for removing a sub-second gap. Documented as a known limitation with a known
// remedy.
func Handoff(ln net.Listener, addr string) (*os.File, []string, error) {
	return nil, nil, ErrNoHandoff
}

// inherit always declines: nothing is ever handed over on Windows.
func inherit(addr string) (net.Listener, bool) { return nil, false }
