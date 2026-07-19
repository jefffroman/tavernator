package version

import (
	"runtime"
	"strings"
	"testing"
)

func TestIsDevTracksCode(t *testing.T) {
	orig := Code
	t.Cleanup(func() { Code = orig })

	Code = Dev
	if !IsDev() {
		t.Error("IsDev() = false for an unstamped build, want true")
	}

	Code = "2026.07.19.1"
	if IsDev() {
		t.Error("IsDev() = true for a stamped build, want false")
	}
}

func TestPlatformMatchesManifestKeyFormat(t *testing.T) {
	got := Platform()
	want := runtime.GOOS + "/" + runtime.GOARCH
	if got != want {
		t.Errorf("Platform() = %q, want %q", got, want)
	}
	// The release workflow keys manifest entries by this exact shape.
	if strings.Count(got, "/") != 1 {
		t.Errorf("Platform() = %q, want exactly one separator", got)
	}
}

func TestShortCommit(t *testing.T) {
	tests := []struct {
		name   string
		commit string
		want   string
	}{
		{"long sha truncated", "0dae46c1234567890abcdef", "0dae46c"},
		{"exactly seven kept", "0dae46c", "0dae46c"},
		{"short value kept", "unknown", "unknown"},
		{"empty stays empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (Info{Commit: tt.commit}).ShortCommit(); got != tt.want {
				t.Errorf("ShortCommit() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStringFlagsDevBuilds(t *testing.T) {
	dev := Info{Code: Dev, Commit: "abc1234", Platform: "darwin/arm64", Dev: true}
	if !strings.Contains(dev.String(), "self-update disabled") {
		t.Errorf("String() = %q, want a dev-build warning", dev.String())
	}

	rel := Info{Code: "2026.07.19.1", Commit: "abc1234", Platform: "darwin/arm64"}
	got := rel.String()
	if strings.Contains(got, "self-update disabled") {
		t.Errorf("String() = %q, want no dev-build warning", got)
	}
	if !strings.Contains(got, "2026.07.19.1") {
		t.Errorf("String() = %q, want it to contain the version", got)
	}
}
