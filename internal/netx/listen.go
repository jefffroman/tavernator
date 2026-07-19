// Package netx carries a listening socket across a restart, so the port is
// never unbound and no connection is refused while the program replaces itself.
//
// The mechanism is platform-specific and confined here: POSIX passes the socket
// through execve on an inherited file descriptor, and Windows — which has no
// execve — does not, accepting a brief window instead. Nothing above this
// package knows which it got.
package netx

import (
	"errors"
	"net"
)

// Environment variables carrying the handed-off socket to the new process.
//
// An environment variable rather than a fixed descriptor number: the
// conventional trick is to dup2 the socket onto fd 3 so the child knows where
// to look, but dup2 is not available uniformly across the architectures Go
// targets. Passing the actual number sidesteps that with one fcntl.
const (
	envFD   = "TAVERNATOR_INHERIT_FD"
	envAddr = "TAVERNATOR_INHERIT_ADDR"
)

// ErrNoHandoff means this platform or listener cannot pass its socket to a
// successor. It is not a failure: the caller falls back to closing the port and
// letting the new process bind it.
var ErrNoHandoff = errors.New("socket handoff is not available")

// Listen returns a listener for addr, reporting whether it was inherited from a
// predecessor rather than freshly bound.
//
// Inheriting is always optional. Every path that cannot make sense of what it
// was handed falls through to a fresh bind, because a brief gap is recoverable
// and a server that refuses to start is not.
func Listen(addr string) (net.Listener, bool, error) {
	if ln, ok := inherit(addr); ok {
		return ln, true, nil
	}
	ln, err := net.Listen("tcp", addr)
	return ln, false, err
}
