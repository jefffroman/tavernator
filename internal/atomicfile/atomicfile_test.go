package atomicfile

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWriteCreatesFileWithContentsAndMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	if err := Write(path, []byte(`{"phase":"idle"}`), 0o600); err != nil {
		t.Fatalf("Write() = %v, want nil", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"phase":"idle"}` {
		t.Errorf("contents = %q", got)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("mode = %o, want 600", perm)
		}
	}
}

func TestWriteReplacesExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	if err := os.WriteFile(path, []byte("old and considerably longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new"), 0o644); err != nil {
		t.Fatalf("Write() = %v, want nil", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A non-atomic overwrite would leave trailing bytes of the longer old value.
	if string(got) != "new" {
		t.Errorf("contents = %q, want %q", got, "new")
	}
}

// A failed write must not litter the directory: the install dir is swept at
// startup, and stray temp files there are indistinguishable from a crashed
// download without extra bookkeeping.
func TestWriteLeavesNoTempFileBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	if err := Write(path, []byte("hello"), 0o644); err != nil {
		t.Fatalf("Write() = %v, want nil", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("temp file %q was left behind", e.Name())
		}
	}
	if len(entries) != 1 {
		t.Errorf("directory holds %d entries, want exactly the target file", len(entries))
	}
}

func TestWriteFailsWhenDirectoryMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "no-such-dir", "file.json")
	if err := Write(path, []byte("x"), 0o644); err == nil {
		t.Error("Write() = nil for a missing directory, want an error")
	}
}
