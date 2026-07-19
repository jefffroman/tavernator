package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func tempPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "config.json")
}

func TestDefaultConfigIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatalf("Default().Validate() = %v, want nil", err)
	}
}

// A fork rebuilds with its own signing key; the release feed must ride along on
// the same build so forking is one operation rather than a build plus a config
// file pushed to every client before it first runs.
func TestForkDefaultsAreLinkTimeOverridable(t *testing.T) {
	origRepo, origURL := defaultRepo, defaultAPIBaseURL
	t.Cleanup(func() { defaultRepo, defaultAPIBaseURL = origRepo, origURL })

	defaultRepo = "their-org/tavernator"
	defaultAPIBaseURL = "https://ghe.their-org.com/api/v3"

	c := Default()
	if c.Repo != "their-org/tavernator" {
		t.Errorf("Repo = %q, want the stamped fork value", c.Repo)
	}
	if c.APIBaseURL != "https://ghe.their-org.com/api/v3" {
		t.Errorf("APIBaseURL = %q, want the stamped fork value", c.APIBaseURL)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("a stamped fork config failed validation: %v", err)
	}
}

// A malformed stamp must fail loudly at first start rather than leaving the
// client quietly pointed at nothing.
func TestMalformedStampIsRejected(t *testing.T) {
	orig := defaultRepo
	t.Cleanup(func() { defaultRepo = orig })

	defaultRepo = "not-a-repo-path"
	if err := Default().Validate(); err == nil {
		t.Error("Validate() = nil for a malformed stamped repo, want an error")
	}
}

// A fresh install must be usable without a config file: the stamped defaults are
// what it starts out pointing at.
func TestFirstRunUsesStampedDefaults(t *testing.T) {
	origRepo := defaultRepo
	t.Cleanup(func() { defaultRepo = origRepo })
	defaultRepo = "their-org/tavernator"

	c, _, err := LoadOrCreate(tempPath(t))
	if err != nil {
		t.Fatalf("LoadOrCreate() = %v, want nil", err)
	}
	if c.Repo != "their-org/tavernator" {
		t.Errorf("Repo = %q, want the stamped fork value on first run", c.Repo)
	}
}

func TestLoadOrCreateWritesDefaultsWhenMissing(t *testing.T) {
	path := tempPath(t)

	c, wrote, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("LoadOrCreate() = %v, want nil", err)
	}
	if !wrote {
		t.Error("wrote = false on first run, want true")
	}
	if c.Repo != Default().Repo {
		t.Errorf("Repo = %q, want %q", c.Repo, Default().Repo)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("config file was not created: %v", err)
	}
}

// A normal start must not churn the file, or every launch looks like a config
// change to anything watching it.
func TestLoadOrCreateIsIdempotent(t *testing.T) {
	path := tempPath(t)

	if _, _, err := LoadOrCreate(path); err != nil {
		t.Fatalf("first LoadOrCreate() = %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	_, wrote, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("second LoadOrCreate() = %v", err)
	}
	if wrote {
		t.Error("wrote = true on an unchanged config, want false")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("config changed on reload:\nbefore: %s\nafter:  %s", before, after)
	}
}

// A new release adding a key must default it without touching what the user set.
func TestMissingKeysAreDefaultedWithoutClobberingUserEdits(t *testing.T) {
	path := tempPath(t)
	// A config from an older release: the user changed the interval, and
	// probe_timeout did not exist yet.
	partial := `{
  "schema": 1,
  "repo": "someone-else/tavernator",
  "check_interval": "6h"
}`
	if err := os.WriteFile(path, []byte(partial), 0o644); err != nil {
		t.Fatal(err)
	}

	c, wrote, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("LoadOrCreate() = %v, want nil", err)
	}
	if !wrote {
		t.Error("wrote = false after defaulting new keys, want true")
	}

	if c.Repo != "someone-else/tavernator" {
		t.Errorf("Repo = %q, user's value was clobbered", c.Repo)
	}
	if c.CheckInterval.Duration() != 6*time.Hour {
		t.Errorf("CheckInterval = %s, user's value was clobbered", c.CheckInterval)
	}
	if c.ProbeTimeout != Default().ProbeTimeout {
		t.Errorf("ProbeTimeout = %s, want the default %s", c.ProbeTimeout, Default().ProbeTimeout)
	}
}

// The scenario this guards: a client updates to a version that adds a key, the
// new version is rolled back, and the older binary rewrites the file. It must
// not silently delete settings it does not understand.
func TestUnknownKeysFromANewerVersionSurviveARewrite(t *testing.T) {
	path := tempPath(t)
	fromFuture := `{
  "schema": 1,
  "repo": "jefffroman/tavernator",
  "rollout_bucket": 42,
  "experimental": {"canary": true}
}`
	if err := os.WriteFile(path, []byte(fromFuture), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, _, err := LoadOrCreate(path); err != nil {
		t.Fatalf("LoadOrCreate() = %v, want nil", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("rewritten config is not valid JSON: %v", err)
	}

	if _, ok := got["rollout_bucket"]; !ok {
		t.Error("rollout_bucket was dropped by an older binary rewriting the config")
	}
	if _, ok := got["experimental"]; !ok {
		t.Error("experimental was dropped by an older binary rewriting the config")
	}
	if _, ok := got["probe_timeout"]; !ok {
		t.Error("probe_timeout was not added alongside the preserved unknown keys")
	}
}

func TestDurationRoundTripsAsAHumanString(t *testing.T) {
	c := Default()
	c.CheckInterval = Duration(90 * time.Minute)

	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"1h30m0s"`) {
		t.Errorf("marshalled config does not contain a human duration: %s", b)
	}

	var back Config
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.CheckInterval.Duration() != 90*time.Minute {
		t.Errorf("CheckInterval = %s, want 1h30m0s", back.CheckInterval)
	}
}

func TestDurationRejectsNonString(t *testing.T) {
	var d Duration
	if err := json.Unmarshal([]byte("3600"), &d); err == nil {
		t.Error("unmarshalling a bare number succeeded, want an error naming the expected form")
	}
}

func TestValidateRejectsBadSettings(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{"interval too short", func(c *Config) { c.CheckInterval = Duration(10 * time.Second) }, "at least 1m"},
		{"jitter negative", func(c *Config) { c.CheckJitter = Duration(-time.Second) }, "must not be negative"},
		{"jitter exceeds interval", func(c *Config) { c.CheckJitter = Duration(2 * time.Hour) }, "less than check_interval"},
		{"probe timeout zero", func(c *Config) { c.ProbeTimeout = 0 }, "probe_timeout must be positive"},
		{"drain timeout zero", func(c *Config) { c.DrainTimeout = 0 }, "drain_timeout must be positive"},
		{"attempts zero", func(c *Config) { c.MaxUpdateAttempts = 0 }, "at least 1"},
		{"listen addr not host:port", func(c *Config) { c.ListenAddr = "8080" }, "host:port"},
		{"repo missing owner", func(c *Config) { c.Repo = "tavernator" }, "owner/name"},
		{"repo empty name", func(c *Config) { c.Repo = "jeff/" }, "owner/name"},
		{"api url no host", func(c *Config) { c.APIBaseURL = "https://" }, "no host"},
		{"api url bad scheme", func(c *Config) { c.APIBaseURL = "ftp://example.com" }, "must use http or https"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Default()
			tt.mutate(&c)
			err := c.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Validate() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

// A mistyped fork URL must not silently downgrade the update channel to
// plaintext, but a local test server has to remain usable.
func TestPlaintextIsLoopbackOnly(t *testing.T) {
	allowed := []string{"http://127.0.0.1:8080", "http://localhost:9999", "http://[::1]:8080"}
	for _, u := range allowed {
		c := Default()
		c.APIBaseURL = u
		if err := c.Validate(); err != nil {
			t.Errorf("Validate() rejected loopback %q: %v", u, err)
		}
	}

	c := Default()
	c.APIBaseURL = "http://releases.example.com"
	err := c.Validate()
	if err == nil {
		t.Fatal("Validate() accepted plaintext to a remote host, want an error")
	}
	if !strings.Contains(err.Error(), "use https") {
		t.Errorf("Validate() = %v, want the error to recommend https", err)
	}
}

func TestLoadRejectsMalformedJSON(t *testing.T) {
	path := tempPath(t)
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreate(path); err == nil {
		t.Error("LoadOrCreate() = nil error for malformed JSON, want an error")
	}
}

func TestDefaultPathIsUserScoped(t *testing.T) {
	p, err := DefaultPath()
	if err != nil {
		t.Fatalf("DefaultPath() = %v, want nil", err)
	}
	if !strings.HasSuffix(filepath.ToSlash(p), "tavernator/config.json") {
		t.Errorf("DefaultPath() = %q, want it to end in tavernator/config.json", p)
	}
	if !filepath.IsAbs(p) {
		t.Errorf("DefaultPath() = %q, want an absolute path", p)
	}
}
