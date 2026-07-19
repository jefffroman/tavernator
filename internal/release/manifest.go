package release

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ManifestSchema is the manifest format this client understands.
const ManifestSchema = 1

// ErrManifestSchema means the manifest was written by a newer release pipeline
// than this client understands. It is a "skip and report", not a failure: the
// client keeps running the version it has.
var ErrManifestSchema = errors.New("manifest schema is newer than this client understands")

// Artifact is one downloadable file.
type Artifact struct {
	Name string `json:"name"`
	// URL is absolute. That is what allows a data-only release to point its
	// code entries at the binaries of a previous release, still hosted, so the
	// two version streams move independently.
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest is the signed root of a release.
//
// The signature covers this document, and this document carries the digest of
// every artifact — so one signature transitively covers all the bytes. Signing
// each artifact separately instead would prove who built a binary but not what
// version it was released as, leaving room to serve an old, validly signed
// binary under a new label.
type Manifest struct {
	Schema int `json:"schema"`

	CodeVersion string `json:"code_version"`
	DataVersion string `json:"data_version"`

	// ReleasedAt is when this release becomes eligible. It may be in the future:
	// a release can be published early and held by clients until its date, so a
	// rollout can be timed to an announcement.
	ReleasedAt time.Time `json:"released_at"`

	// BuiltAt is when the artifacts were built, which is not the same as when
	// the release goes live and is the whole point of recording it separately.
	//
	// Staging a release creates a gap between the two, and a hotfix published
	// inside that gap produces a lower-versioned release built from newer code.
	// On its date the staged release would then install and silently revert the
	// fix — a regression no version comparison can detect, because by version it
	// genuinely is newer. Comparing build times catches it.
	BuiltAt time.Time `json:"built_at"`

	// DataSchema is the word list schema the data artifact conforms to, so a
	// client can tell whether it is able to parse it before downloading.
	DataSchema int `json:"data_schema"`

	// Code is keyed by "GOOS/GOARCH", matching version.Platform().
	Code map[string]Artifact `json:"code"`
	Data Artifact            `json:"data"`

	Notes string `json:"notes,omitempty"`
}

// ParseManifest decodes and validates manifest bytes.
//
// Callers must verify the signature over the raw bytes *before* calling this.
// Parsing unverified input is the thing this whole design is arranged to avoid.
func ParseManifest(raw []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	if m.Schema > ManifestSchema {
		return nil, fmt.Errorf("%w: got %d, understand %d", ErrManifestSchema, m.Schema, ManifestSchema)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks the manifest is internally coherent.
func (m *Manifest) Validate() error {
	if m.Schema < 1 {
		return fmt.Errorf("manifest: schema %d is not valid", m.Schema)
	}
	if _, err := ParseVersion(m.CodeVersion); err != nil {
		return fmt.Errorf("manifest: code_version: %w", err)
	}
	if _, err := ParseVersion(m.DataVersion); err != nil {
		return fmt.Errorf("manifest: data_version: %w", err)
	}
	if m.ReleasedAt.IsZero() {
		return errors.New("manifest: released_at is required")
	}
	// Required rather than optional: an optional safety check is an absent one,
	// and the release pipeline has this value trivially to hand.
	if m.BuiltAt.IsZero() {
		return errors.New("manifest: built_at is required")
	}
	if m.DataSchema < 1 {
		return fmt.Errorf("manifest: data_schema %d is not valid", m.DataSchema)
	}
	if len(m.Code) == 0 {
		return errors.New("manifest: no code artifacts")
	}
	for platform, a := range m.Code {
		if !strings.Contains(platform, "/") {
			return fmt.Errorf("manifest: code key %q is not GOOS/GOARCH", platform)
		}
		if err := a.Validate(); err != nil {
			return fmt.Errorf("manifest: code[%s]: %w", platform, err)
		}
	}
	if err := m.Data.Validate(); err != nil {
		return fmt.Errorf("manifest: data: %w", err)
	}
	return nil
}

// Validate checks an artifact entry is usable.
func (a Artifact) Validate() error {
	if strings.TrimSpace(a.Name) == "" {
		return errors.New("name is required")
	}
	u, err := url.Parse(a.URL)
	if err != nil {
		return fmt.Errorf("url %q is not a URL: %w", a.URL, err)
	}
	if !u.IsAbs() || u.Host == "" {
		return fmt.Errorf("url %q must be absolute", a.URL)
	}
	if err := validateSHA256(a.SHA256); err != nil {
		return err
	}
	if a.Size <= 0 {
		return fmt.Errorf("size %d must be positive", a.Size)
	}
	return nil
}

func validateSHA256(s string) error {
	if len(s) != 64 {
		return fmt.Errorf("sha256 %q must be 64 hex characters, got %d", s, len(s))
	}
	if _, err := hex.DecodeString(s); err != nil {
		return fmt.Errorf("sha256 %q is not hex: %w", s, err)
	}
	return nil
}

// CodeFor returns the artifact for a "GOOS/GOARCH" platform key.
func (m *Manifest) CodeFor(platform string) (Artifact, bool) {
	a, ok := m.Code[platform]
	return a, ok
}

// Versions parses the manifest's versions. Validate guarantees these parse, so
// an error here means Validate was skipped.
func (m *Manifest) Versions() (code, data Version, err error) {
	if code, err = ParseVersion(m.CodeVersion); err != nil {
		return Version{}, Version{}, err
	}
	if data, err = ParseVersion(m.DataVersion); err != nil {
		return Version{}, Version{}, err
	}
	return code, data, nil
}
