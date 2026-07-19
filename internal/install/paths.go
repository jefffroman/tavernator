// Package install performs the filesystem half of an update: staging a
// download, verifying it, and swapping it into place atomically.
package install

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Paths are the files an installation is made of. All of them live in one
// directory, which is not merely tidy: os.Rename is atomic only within a single
// filesystem, and the entire swap depends on that.
type Paths struct {
	// Dir is the installation directory — the directory the running binary is
	// in, not a computed default. Self-update means replacing *this* binary,
	// so anything else would leave the running program untouched while
	// cheerfully reporting success.
	Dir string

	// Current is the running executable. Backup is the previous version, kept
	// at a fixed, deterministic path so recovery never has to search for it.
	Current string
	Backup  string

	// Staging holds partial downloads. It is inside Dir so the final rename
	// stays on one filesystem; os.TempDir is frequently a different mount, which
	// would silently degrade the atomic rename into a copy.
	Staging string

	Data       string
	DataBackup string

	State string
	Lock  string
}

// DefaultPaths locates the installation from the running executable.
func DefaultPaths() (Paths, error) {
	exe, err := os.Executable()
	if err != nil {
		return Paths{}, fmt.Errorf("locate running executable: %w", err)
	}
	// Resolve symlinks so an install reached through one is updated in place
	// rather than replacing the link with a binary.
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return PathsFor(filepath.Dir(exe), filepath.Base(exe)), nil
}

// PathsFor builds the layout for an install directory and executable name.
func PathsFor(dir, exeName string) Paths {
	// Keep the extension on the backup: on Windows a file must end in .exe to
	// be executable, and the recovery path has to be able to run it.
	ext := filepath.Ext(exeName)
	stem := strings.TrimSuffix(exeName, ext)

	return Paths{
		Dir:        dir,
		Current:    filepath.Join(dir, exeName),
		Backup:     filepath.Join(dir, stem+".prev"+ext),
		Staging:    filepath.Join(dir, "staging"),
		Data:       filepath.Join(dir, "wordlists.json"),
		DataBackup: filepath.Join(dir, "wordlists.prev.json"),
		State:      filepath.Join(dir, "state.json"),
		Lock:       filepath.Join(dir, "update.lock"),
	}
}

// ExeName is the platform's name for the main binary.
func ExeName() string {
	if runtime.GOOS == "windows" {
		return "tavernator.exe"
	}
	return "tavernator"
}

// Writable reports whether the install directory can be updated in place.
//
// A binary installed to /usr/local/bin or Program Files generally cannot
// replace itself: the directory belongs to root or Administrators. Rather than
// discovering that at the moment of an update — after downloading and verifying
// a release — this is checked at startup so the reason self-update is
// unavailable can be reported plainly on /health.
func (p Paths) Writable() error {
	f, err := os.CreateTemp(p.Dir, ".writecheck-*")
	if err != nil {
		return fmt.Errorf("install dir %s is not writable: %w", p.Dir, err)
	}
	name := f.Name()
	f.Close()
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("install dir %s: %w", p.Dir, err)
	}
	return nil
}
