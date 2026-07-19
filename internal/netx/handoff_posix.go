//go:build !windows

package netx

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
)

// Handoff returns a duplicate of ln's socket, prepared to survive execve, along
// with the environment the successor needs to find it.
//
// The ordering around this call is the entire trick, and it is easy to get
// wrong. It must happen *before* the server is drained. http.Server.Shutdown
// closes the listener, which would ordinarily destroy the socket and drop
// everything queued behind it. Taking an independent duplicate first keeps the
// socket's reference count above zero, so it stays bound and — the part that
// matters — the kernel's accept backlog survives. Connections arriving during
// the drain-and-exec window queue up and are accepted by the new process.
// Nothing is refused and nothing is lost.
//
// The caller must close the returned file if the restart does not happen, or a
// retry will find the port still held.
func Handoff(ln net.Listener, addr string) (*os.File, []string, error) {
	tl, ok := ln.(*net.TCPListener)
	if !ok {
		return nil, nil, fmt.Errorf("%w: listener is %T, not TCP", ErrNoHandoff, ln)
	}

	// File returns a *duplicate* of the underlying descriptor. That
	// independence is what lets Shutdown close the original harmlessly.
	f, err := tl.File()
	if err != nil {
		return nil, nil, fmt.Errorf("duplicate listening socket: %w", err)
	}

	// Go sets FD_CLOEXEC on descriptors it creates, which would close this one
	// out from under the new process image. Clear it.
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_SETFD, 0); errno != 0 {
		f.Close()
		return nil, nil, fmt.Errorf("clear close-on-exec: %w", errno)
	}

	return f, []string{
		fmt.Sprintf("%s=%d", envFD, f.Fd()),
		// The address is passed so the successor can refuse a socket that no
		// longer matches its configuration — see inherit.
		fmt.Sprintf("%s=%s", envAddr, addr),
	}, nil
}

// inherit reconstructs a listener handed over by a predecessor.
func inherit(addr string) (net.Listener, bool) {
	fdStr, gotFD := os.LookupEnv(envFD)
	wantAddr := os.Getenv(envAddr)

	// Unset unconditionally and immediately. If these survived into a *second*
	// restart the successor would try to adopt a descriptor number that no
	// longer refers to anything, or worse refers to something else entirely.
	os.Unsetenv(envFD)
	os.Unsetenv(envAddr)

	if !gotFD {
		return nil, false
	}
	// The configured address may have changed between versions — a new default,
	// an edited config. Inheriting then would silently serve the old port. Both
	// sides compare the configured string rather than a resolved address, so
	// this is an exact match by construction when nothing changed.
	if wantAddr != addr {
		return nil, false
	}
	fd, err := strconv.Atoi(fdStr)
	if err != nil || fd < 0 {
		return nil, false
	}

	f := os.NewFile(uintptr(fd), "inherited-listener")
	if f == nil {
		return nil, false
	}
	// FileListener duplicates again, so the descriptor handed to us can be
	// released once the listener exists.
	ln, err := net.FileListener(f)
	f.Close()
	if err != nil {
		return nil, false
	}
	return ln, true
}
