//go:build integration

package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/release"
)

func sha256Hex(t *testing.T, b []byte) string {
	t.Helper()
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// mustDate returns the UTC midnight a CalVer version is dated, which is what a
// release's released_at is set to so the embargo gate passes.
func mustDate(t *testing.T, calver string) time.Time {
	t.Helper()
	v, err := release.ParseVersion(calver)
	if err != nil {
		t.Fatalf("bad test version %q: %v", calver, err)
	}
	return v.Date()
}

// The fake release host reports this as its Date header, and it is what the
// client uses to decide release eligibility. Tests that need "today" to be a
// particular day set it explicitly.
var serverNow = time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)

func writeFile(t *testing.T, path string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, mode); err != nil {
		t.Fatal(err)
	}
}
