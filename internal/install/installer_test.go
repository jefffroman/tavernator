package install

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A staged binary is executed by the pre-flight before anything is swapped, and
// Windows only executes files whose extension is in PATHEXT. A staged name must
// therefore keep an executable extension, or the self-check fails for every
// update and self-update is broken on Windows entirely.
func TestStagingPatternKeepsAnExecutableExtension(t *testing.T) {
	tests := []struct {
		name string
		file string
		mode uint32
		// wantExt is what the pattern must end with on Windows.
		wantWindowsExt string
	}{
		{"unsuffixed binary", "tavernator", 0o755, ".exe"},
		{"already suffixed", "tavernator_windows_amd64.exe", 0o755, ".exe"},
		{"platform-named binary", "tavernator_linux_amd64", 0o755, ".exe"},
		{"data file stays as it is", "wordlists.json", 0o644, ".json"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stagingPattern(tt.file, mode(tt.mode))

			// The random component must sit before the extension, not after it.
			if !strings.Contains(got, "-*") {
				t.Fatalf("pattern %q has no random component", got)
			}
			if strings.HasSuffix(got, "*") && tt.wantWindowsExt != "" && runtime.GOOS == "windows" {
				t.Fatalf("pattern %q ends in the random component; the extension would be lost", got)
			}

			if runtime.GOOS == "windows" {
				if ext := filepath.Ext(got); !strings.EqualFold(ext, tt.wantWindowsExt) {
					t.Errorf("pattern %q has extension %q, want %q", got, ext, tt.wantWindowsExt)
				}
			}
		})
	}
}

// Staging must not be able to escape its directory via a hostile artifact name.
func TestStagingPatternIsABareFilename(t *testing.T) {
	for _, name := range []string{"../../etc/passwd", "sub/dir/tavernator", `..\..\windows\system32\evil`} {
		got := stagingPattern(name, mode(0o755))
		if strings.ContainsAny(got, `/\`) {
			t.Errorf("stagingPattern(%q) = %q, which contains a path separator", name, got)
		}
	}
}

// A staged data file keeps its own extension, so nothing downstream that keys
// off ".json" is surprised.
func TestStagingPatternPreservesDataExtension(t *testing.T) {
	got := stagingPattern("wordlists.json", mode(0o644))
	if filepath.Ext(got) != ".json" {
		t.Errorf("stagingPattern = %q, want a .json extension", got)
	}
}

// mode is a readability shim for the table above.
func mode(m uint32) fs.FileMode { return fs.FileMode(m) }

// RollbackCode must never rename onto the running binary.
//
// On Windows, replacing an existing file means deleting it, and the file being
// replaced here is the executable of the very process doing the replacing —
// which cannot be deleted. The constraint is invisible on POSIX, so this asserts
// the *shape* of the operation instead: the outgoing binary is moved aside
// rather than overwritten.
func TestRollbackCodeMovesTheFailedBinaryAsideFirst(t *testing.T) {
	dir := t.TempDir()
	paths := PathsFor(dir, ExeName())
	inst := New(paths, nil)

	write(t, paths.Current, "failed version")
	write(t, paths.Backup, "known good")

	if err := inst.RollbackCode(); err != nil {
		t.Fatalf("RollbackCode() = %v, want nil", err)
	}

	if got := read(t, paths.Current); got != "known good" {
		t.Errorf("installed binary is %q, want the previous one restored", got)
	}
	if _, err := os.Stat(paths.Backup); !errors.Is(err, os.ErrNotExist) {
		t.Error("the backup is still in place; it should have been moved, not copied")
	}

	// The failed binary is retained in staging rather than deleted, because on
	// Windows it is still executing at this point. Sweep clears it later.
	entries, err := os.ReadDir(paths.Staging)
	if err != nil {
		t.Fatalf("staging dir: %v", err)
	}
	var found string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "rolled-back-") {
			found = read(t, filepath.Join(paths.Staging, e.Name()))
		}
	}
	if found != "failed version" {
		t.Errorf("failed binary not set aside in staging (found %q)", found)
	}

	if err := inst.Sweep(); err != nil {
		t.Fatalf("Sweep() = %v", err)
	}
	if entries, _ := os.ReadDir(paths.Staging); len(entries) != 0 {
		t.Error("Sweep did not clear the discarded binary")
	}
}

// Repeated rollbacks in one run must not collide on a fixed name.
func TestRollbackCodeIsRepeatable(t *testing.T) {
	dir := t.TempDir()
	paths := PathsFor(dir, ExeName())
	inst := New(paths, nil)

	for round := range 3 {
		write(t, paths.Current, "failed")
		write(t, paths.Backup, "good")
		if err := inst.RollbackCode(); err != nil {
			t.Fatalf("round %d: RollbackCode() = %v", round, err)
		}
		if got := read(t, paths.Current); got != "good" {
			t.Fatalf("round %d: installed binary is %q", round, got)
		}
	}
}

// Nothing to roll back to is not an error: several recovery paths may each
// independently decide a rollback is warranted.
func TestRollbackCodeWithoutABackupIsANoop(t *testing.T) {
	dir := t.TempDir()
	paths := PathsFor(dir, ExeName())
	write(t, paths.Current, "only version")

	if err := New(paths, nil).RollbackCode(); err != nil {
		t.Fatalf("RollbackCode() = %v, want nil", err)
	}
	if got := read(t, paths.Current); got != "only version" {
		t.Errorf("installed binary is %q, want it untouched", got)
	}
}

func write(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
