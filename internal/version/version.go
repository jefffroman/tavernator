// Package version reports the build identity of the running binary.
//
// Code, Commit, and BuildTime are stamped at link time by the release pipeline:
//
//	go build -ldflags "-X github.com/jefffroman/tavernator/internal/version.Code=2026.07.19.1"
//
// An unstamped build reports Dev, which deliberately does not parse as CalVer.
// A development binary must never self-update: it has no known position in the
// version ordering, so the downgrade gate could not protect it.
package version

import (
	"runtime"
	"strings"
)

// Dev is the Code value of a binary that was not stamped at link time.
const Dev = "dev"

// Stamped at link time. Declared as vars, not consts, precisely so -X can reach them.
var (
	// Code is the CalVer version of this binary, e.g. "2026.07.19.1".
	Code = Dev
	// Commit is the git SHA this binary was built from.
	Commit = "unknown"
	// BuildTime is the RFC3339 UTC timestamp of the build.
	BuildTime = "unknown"
	// DataVersion is the CalVer version of the word lists shipped with this
	// binary. It is overwritten at runtime once a data artifact is loaded from
	// disk, so treat version.Get() as the source of truth rather than this var.
	DataVersion = Dev
)

// IsDev reports whether this binary was built without version stamping.
// Callers use this to refuse self-updates on development builds.
func IsDev() bool { return Code == Dev }

// Platform is the manifest key identifying builds for this OS/arch pair,
// e.g. "darwin/arm64". It must match the keys produced by the release workflow.
func Platform() string { return runtime.GOOS + "/" + runtime.GOARCH }

// Info is the build identity as reported over HTTP.
type Info struct {
	Code        string `json:"code_version"`
	DataVersion string `json:"data_version"`
	Commit      string `json:"commit"`
	BuildTime   string `json:"build_time"`
	GoVersion   string `json:"go_version"`
	Platform    string `json:"platform"`
	Dev         bool   `json:"dev"`
}

// Get returns the current build identity.
func Get() Info {
	return Info{
		Code:        Code,
		DataVersion: DataVersion,
		Commit:      Commit,
		BuildTime:   BuildTime,
		GoVersion:   runtime.Version(),
		Platform:    Platform(),
		Dev:         IsDev(),
	}
}

// ShortCommit returns the commit trimmed to the conventional 7 characters.
func (i Info) ShortCommit() string {
	if len(i.Commit) > 7 {
		return i.Commit[:7]
	}
	return i.Commit
}

// String renders the one-line identity used in logs.
func (i Info) String() string {
	var b strings.Builder
	b.WriteString("Tavernator ")
	b.WriteString(i.Code)
	b.WriteString(" (")
	b.WriteString(i.ShortCommit())
	b.WriteString(", ")
	b.WriteString(i.Platform)
	b.WriteString(")")
	if i.Dev {
		b.WriteString(" [dev build — self-update disabled]")
	}
	return b.String()
}
