// Package atomicfile writes files such that a reader never observes a partial
// one, and a crash mid-write leaves either the old contents or the new — never
// a truncated mixture.
//
// Both the config and the probation state file depend on this. The state file
// especially: it is what a restarted process consults to learn whether it is on
// probation, and a torn read there is unrecoverable.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Write atomically replaces path with data.
//
// The temp file is created in the destination's own directory, not the system
// temp dir: rename is only atomic within a single filesystem, and /tmp is
// frequently a separate mount. A cross-device rename would silently degrade
// into a copy, which is exactly the non-atomic behaviour this package exists
// to prevent.
func Write(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()

	// From here on, any failure must not leave the temp file behind.
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	// Flush to disk before the rename. Without this the rename can be durable
	// while the contents it points at are not, which yields an empty or partial
	// file after a power loss.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmpName, path, err)
	}
	tmpName = "" // renamed; nothing left to clean up

	return syncDir(dir)
}

// syncDir makes the rename itself durable. Without it the file contents survive
// a power loss but the directory entry pointing at them may not.
func syncDir(dir string) error {
	// Windows does not permit opening a directory as a file, and NTFS metadata
	// ordering makes this unnecessary there.
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open dir %s for sync: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync dir %s: %w", dir, err)
	}
	return nil
}
