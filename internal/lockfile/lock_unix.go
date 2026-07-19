//go:build !windows

package lockfile

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

type lockHandle struct{ f *os.File }

func acquire(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open lock file %s: %w", path, err)
	}

	// LOCK_NB makes this fail rather than block. The lock lives on the open file
	// description, so the kernel drops it when this process exits by any means.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return &Lock{path: path, handle: lockHandle{f: f}}, nil
}

func (l *Lock) release() error {
	if l.handle.f == nil {
		return nil
	}
	// Unlock explicitly rather than relying on the close: this lock must be
	// released before a restart, and being explicit here makes that orderable.
	//
	// This matters more than it looks. A flock survives execve — the new process
	// image inherits the open file description, and with it the lock, on a
	// descriptor it does not know exists. It would then deadlock trying to
	// acquire a lock it already holds. That failure only appears on the *second*
	// update, which makes it exactly the kind of bug that ships.
	err := syscall.Flock(int(l.handle.f.Fd()), syscall.LOCK_UN)
	closeErr := l.handle.f.Close()
	l.handle.f = nil
	if err != nil {
		return err
	}
	return closeErr
}
