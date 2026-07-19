// Package config holds the client-side settings: how often to check for
// updates, and where to check.
//
// The config lives outside the install directory so that replacing or
// reinstalling the program never destroys user settings. It is versioned, and
// loading is forgiving by design — a missing key takes its default rather than
// failing the load, because a client that will not start is a client we cannot
// fix remotely.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/jefffroman/tavernator/internal/atomicfile"
)

// Schema is the current config schema version. Bump it only for a change that
// older binaries cannot safely ignore.
const Schema = 1

// Where a client looks for releases, before any config file is read.
//
// These are link-time overridable for the same reason the trust root is, and
// they belong together: a fork cannot sign releases with the upstream's private
// key, so it must rebuild with its own key regardless. Making the release feed
// require a *different* mechanism — patching this file, or shipping a config to
// every client before it first runs — would mean forking is two unrelated
// operations instead of one build:
//
//	go build -ldflags "\
//	  -X github.com/jefffroman/tavernator/internal/verify.embeddedKeysHex=<their key> \
//	  -X github.com/jefffroman/tavernator/internal/config.defaultRepo=their-org/tavernator \
//	  -X github.com/jefffroman/tavernator/internal/config.defaultAPIBaseURL=https://ghe.their-org.com/api/v3"
//
// A stamped value that is malformed is caught by Validate at first start, with
// the path to the offending config named — not silently ignored.
//
// These are vars rather than consts solely so -X can reach them. Runtime config
// still wins: this only decides what a fresh install starts out pointing at.
var (
	defaultRepo       = "jefffroman/tavernator"
	defaultAPIBaseURL = "https://api.github.com"
)

// Config is the on-disk client configuration.
type Config struct {
	Schema int `json:"schema"`

	// UpdatesEnabled turns the self-update loop off entirely. Operators who
	// manage rollout themselves need this, and so does anyone debugging.
	UpdatesEnabled bool `json:"updates_enabled"`

	// Repo is the "owner/name" the release feed is read from, and APIBaseURL is
	// the API host. Both are configurable so a fork can point the fleet at its
	// own releases without a code change — and so tests can point at a local
	// server.
	Repo       string `json:"repo"`
	APIBaseURL string `json:"api_base_url"`

	// CheckInterval is the poll period. CheckJitter is subtracted or added at
	// random on each cycle so a fleet does not converge on the same instant and
	// stampede the release host the moment a version lands.
	CheckInterval Duration `json:"check_interval"`
	CheckJitter   Duration `json:"check_jitter"`

	ListenAddr string `json:"listen_addr"`

	// ProbeTimeout is how long a freshly installed version has to report itself
	// healthy before it is rolled back. DrainTimeout bounds how long a restart
	// waits for in-flight requests to finish.
	ProbeTimeout Duration `json:"probe_timeout"`
	DrainTimeout Duration `json:"drain_timeout"`

	// MaxUpdateAttempts is how many times a given version may fail to come up
	// before it is blacklisted and never retried. Without a cap, a bad release
	// produces an infinite install/crash/rollback loop.
	MaxUpdateAttempts int `json:"max_update_attempts"`

	// unknown preserves fields written by a *newer* version of the program that
	// this binary does not understand. Without this, an older binary rewriting
	// the file after a rollback would silently delete the newer version's
	// settings — which is precisely the "clobbering user edits" this package
	// promises not to do.
	unknown map[string]json.RawMessage
}

// Default returns the configuration used when no file exists yet.
func Default() Config {
	return Config{
		Schema:            Schema,
		UpdatesEnabled:    true,
		Repo:              defaultRepo,
		APIBaseURL:        defaultAPIBaseURL,
		CheckInterval:     Duration(1 * time.Hour),
		CheckJitter:       Duration(10 * time.Minute),
		ListenAddr:        "127.0.0.1:8080",
		ProbeTimeout:      Duration(30 * time.Second),
		DrainTimeout:      Duration(15 * time.Second),
		MaxUpdateAttempts: 2,
	}
}

// DefaultPath returns the per-user config path: ~/.config/tavernator/config.json
// on Linux, ~/Library/Application Support/tavernator/config.json on macOS, and
// %AppData%\tavernator\config.json on Windows.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate user config dir: %w", err)
	}
	return filepath.Join(dir, "tavernator", "config.json"), nil
}

// LoadOrCreate reads the config at path, filling in defaults for anything
// absent. If the file does not exist it is created with defaults. If loading it
// produced any change — a new key defaulted, a schema migration — the file is
// rewritten so the on-disk form stays self-documenting.
//
// It reports whether the file was written.
func LoadOrCreate(path string) (Config, bool, error) {
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		c := Default()
		if err := c.Save(path); err != nil {
			return Config{}, false, err
		}
		return c, true, nil
	case err != nil:
		return Config{}, false, fmt.Errorf("read config %s: %w", path, err)
	}

	c := Default()
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, false, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := c.migrate(); err != nil {
		return Config{}, false, err
	}
	if err := c.Validate(); err != nil {
		return Config{}, false, fmt.Errorf("config %s: %w", path, err)
	}

	// Rewrite only when the canonical form actually differs, so a normal start
	// does not churn the file's mtime.
	want, err := c.marshal()
	if err != nil {
		return Config{}, false, err
	}
	if string(want) == string(raw) {
		return c, false, nil
	}
	if err := c.Save(path); err != nil {
		return Config{}, false, err
	}
	return c, true, nil
}

// Save atomically writes the config.
func (c Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	b, err := c.marshal()
	if err != nil {
		return err
	}
	if err := atomicfile.Write(path, b, 0o644); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}

// Validate rejects settings that would produce bad behaviour at runtime.
func (c Config) Validate() error {
	if c.CheckInterval.Duration() < time.Minute {
		return fmt.Errorf("check_interval must be at least 1m, got %s", c.CheckInterval)
	}
	if c.CheckJitter < 0 {
		return fmt.Errorf("check_jitter must not be negative, got %s", c.CheckJitter)
	}
	// Jitter is applied as ±jitter, so a jitter at or above the interval could
	// schedule the next check in the past and spin.
	if c.CheckJitter.Duration() >= c.CheckInterval.Duration() {
		return fmt.Errorf("check_jitter (%s) must be less than check_interval (%s)", c.CheckJitter, c.CheckInterval)
	}
	if c.ProbeTimeout.Duration() <= 0 {
		return fmt.Errorf("probe_timeout must be positive, got %s", c.ProbeTimeout)
	}
	if c.DrainTimeout.Duration() <= 0 {
		return fmt.Errorf("drain_timeout must be positive, got %s", c.DrainTimeout)
	}
	if c.MaxUpdateAttempts < 1 {
		return fmt.Errorf("max_update_attempts must be at least 1, got %d", c.MaxUpdateAttempts)
	}
	if _, _, err := net.SplitHostPort(c.ListenAddr); err != nil {
		return fmt.Errorf("listen_addr %q is not host:port: %w", c.ListenAddr, err)
	}
	if err := validateRepo(c.Repo); err != nil {
		return err
	}
	return validateAPIBaseURL(c.APIBaseURL)
}

func validateRepo(repo string) error {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("repo %q must be in owner/name form", repo)
	}
	return nil
}

func validateAPIBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("api_base_url %q is not a URL: %w", raw, err)
	}
	if u.Host == "" {
		return fmt.Errorf("api_base_url %q has no host", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		// Plaintext is permitted only to loopback, where it cannot be
		// intercepted. This keeps the integration tests able to run a local
		// release server without opening a downgrade path in production: an
		// attacker who can edit the config can already do worse, but a
		// mistyped fork URL should not silently drop TLS.
		host := u.Hostname()
		if ip := net.ParseIP(host); (ip != nil && ip.IsLoopback()) || host == "localhost" {
			return nil
		}
		return fmt.Errorf("api_base_url %q uses http for a non-loopback host; use https", raw)
	default:
		return fmt.Errorf("api_base_url %q must use http or https, got %q", raw, u.Scheme)
	}
}

// migrate brings an older config forward. Each step must be idempotent: a
// rollback can hand the same file back to an older binary and then forward
// again.
func (c *Config) migrate() error {
	if c.Schema > Schema {
		// Written by a newer binary. Its unknown keys are preserved on save, so
		// proceed with our own understanding of the fields we do know rather
		// than refusing to start.
		return nil
	}
	// No migrations yet: schema 1 is the first release. Future steps go here,
	// each guarded on the schema it upgrades from.
	c.Schema = Schema
	return nil
}

func (c Config) marshal() ([]byte, error) {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode config: %w", err)
	}
	return append(b, '\n'), nil
}

// MarshalJSON emits the known fields plus any preserved unknown ones.
func (c Config) MarshalJSON() ([]byte, error) {
	type alias Config // shed the custom marshaller to avoid recursing
	b, err := json.Marshal(alias(c))
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for k, v := range c.unknown {
		if _, isKnown := m[k]; !isKnown {
			m[k] = v
		}
	}
	return json.Marshal(m)
}

// UnmarshalJSON fills known fields, leaving absent ones at whatever the caller
// pre-seeded (the defaults), and squirrels away anything unrecognised.
func (c *Config) UnmarshalJSON(b []byte) error {
	type alias Config
	a := alias(*c) // preserve pre-seeded defaults for absent keys
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*c = Config(a)

	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	for k := range knownFields() {
		delete(m, k)
	}
	if len(m) > 0 {
		c.unknown = m
	}
	return nil
}

func knownFields() map[string]struct{} {
	t := reflect.TypeOf(Config{})
	out := make(map[string]struct{}, t.NumField())
	for i := range t.NumField() {
		tag, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if tag != "" && tag != "-" {
			out[tag] = struct{}{}
		}
	}
	return out
}
