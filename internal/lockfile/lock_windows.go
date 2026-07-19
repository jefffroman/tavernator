//go:build windows

package lockfile

import (
	"errors"
	"fmt"
	"syscall"
)

// ERROR_SHARING_VIOLATION is what CreateFile returns when another process
// already holds the file open without sharing.
const errorSharingViolation syscall.Errno = 32

type lockHandle struct{ h syscall.Handle }

// acquire opens the lock file with no sharing at all.
//
// Windows has no flock. The idiomatic equivalent is LockFileEx, which would
// mean depending on golang.org/x/sys; opening with dwShareMode = 0 achieves the
// same thing with only the standard library, which keeps this program
// dependency-free. A second opener gets ERROR_SHARING_VIOLATION, and the handle
// is released by the kernel when the process exits — including when it crashes,
// which is the property that matters.
func acquire(path string) (*Lock, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("lock path %s: %w", path, err)
	}

	h, err := syscall.CreateFile(
		p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, // no sharing: this is the lock
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		if errors.Is(err, errorSharingViolation) || errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return &Lock{path: path, handle: lockHandle{h: h}}, nil
}

func (l *Lock) release() error {
	if l.handle.h == 0 || l.handle.h == syscall.InvalidHandle {
		return nil
	}
	err := syscall.CloseHandle(l.handle.h)
	l.handle.h = syscall.InvalidHandle
	return err
}
