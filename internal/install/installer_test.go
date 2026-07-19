package install

import (
	"io/fs"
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
