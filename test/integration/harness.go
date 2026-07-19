//go:build integration

package integration

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/httpapi"
	"github.com/jefffroman/tavernator/internal/install"
	"github.com/jefffroman/tavernator/internal/probation"
	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/release/faketransport"
	"github.com/jefffroman/tavernator/internal/verify"
	"github.com/jefffroman/tavernator/internal/version"
	"github.com/jefffroman/tavernator/internal/wordlist"
)

const (
	modulePath   = "github.com/jefffroman/tavernator"
	versionPkg   = modulePath + "/internal/version"
	verifyPkg    = modulePath + "/internal/verify"
	pollInterval = 50 * time.Millisecond
)

// harness runs a real tavernator process against a fake release host.
//
// Everything here is deliberately end to end: real binaries built by the real
// toolchain, signed with a real ed25519 key, served over real HTTP to the real
// GitHub client, installed by the real installer. The only thing standing in
// for production is the host serving the release, and it speaks the same
// protocol GitHub does.
type harness struct {
	t *testing.T

	dir     string // work dir
	install string // install dir: where the running binary lives
	server  *faketransport.Server

	pub  ed25519.PublicKey
	priv ed25519.PrivateKey

	addr       string // host:port the app serves on
	configPath string
	logPath    string

	configOverrides map[string]any
	logFile         *os.File

	cmd *exec.Cmd
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	h := &harness{
		t:       t,
		dir:     dir,
		install: filepath.Join(dir, "install"),
		server:  faketransport.New(),
		pub:     pub,
		priv:    priv,
		addr:    "127.0.0.1:" + freePort(t),
		logPath: filepath.Join(dir, "app.log"),
	}
	t.Cleanup(h.server.Close)
	t.Cleanup(h.stop)

	if err := os.MkdirAll(h.install, 0o755); err != nil {
		t.Fatal(err)
	}
	h.writeConfig()
	return h
}

// freePort asks the kernel for an unused port and immediately releases it.
// There is an inherent race, but binding :0 and reading it back is the only way
// to hand a *subprocess* a port it can bind, and the window is tiny.
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// overrideConfig rewrites the config with the given keys replaced.
func (h *harness) overrideConfig(overrides map[string]any) {
	h.t.Helper()
	h.configOverrides = overrides
	h.writeConfig()
}

func (h *harness) writeConfig() {
	h.t.Helper()
	h.configPath = filepath.Join(h.dir, "config.json")

	cfg := map[string]any{
		"schema":              1,
		"updates_enabled":     true,
		"repo":                "example/tavernator",
		"api_base_url":        h.server.URL(),
		"check_interval":      "1h",
		"check_jitter":        "1m",
		"listen_addr":         h.addr,
		"probe_timeout":       "30s",
		"drain_timeout":       "5s",
		"max_update_attempts": 2,
	}
	for k, v := range h.configOverrides {
		cfg[k] = v
	}

	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.configPath, b, 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// paths is the installation layout, named exactly as the product names it.
// Hardcoding "tavernator" here is what broke every Windows run: an executable
// must end in .exe there, and install.ExeName is the single place that knows so.
func (h *harness) paths() install.Paths {
	return install.PathsFor(h.install, install.ExeName())
}

// installedBinary is where the running binary lives.
func (h *harness) installedBinary() string { return h.paths().Current }

// backupName is the retained previous binary's filename.
func (h *harness) backupName() string { return filepath.Base(h.paths().Backup) }

// build compiles tavernator at the given version, with this harness's public
// key as its trust root, and returns the binary's path.
func (h *harness) build(codeVersion, outPath string) string {
	h.t.Helper()

	ldflags := fmt.Sprintf("-X %s.Code=%s -X %s.embeddedKeysHex=%s",
		versionPkg, codeVersion, verifyPkg, verify.EncodeKey(h.pub))

	cmd := exec.Command("go", "build", "-o", outPath, "-ldflags", ldflags, "./cmd/tavernator")
	cmd.Dir = repoRoot(h.t)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("building %s: %v\n%s", codeVersion, err, out)
	}
	return outPath
}

// repoRoot walks up from this test file to the module root.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source file")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// publish puts a signed release on the fake host, serving binaryPath as the
// code artifact for the current platform.
func (h *harness) publish(codeVersion, dataVersion, binaryPath string, mutate func(*release.Manifest)) {
	h.t.Helper()

	binary, err := os.ReadFile(binaryPath)
	if err != nil {
		h.t.Fatal(err)
	}
	data := h.defaultWordLists(dataVersion)

	m := &release.Manifest{
		Schema:      release.ManifestSchema,
		CodeVersion: codeVersion,
		DataVersion: dataVersion,
		ReleasedAt:  mustDate(h.t, codeVersion),
		// Built the day before release, which is the ordinary case: a staged
		// release is built before it ships.
		BuiltAt:    mustDate(h.t, codeVersion).Add(-24 * time.Hour),
		DataSchema: wordlist.SchemaMin,
		Code: map[string]release.Artifact{
			version.Platform(): {
				Name:   "tavernator",
				URL:    h.server.AssetURL("tavernator"),
				SHA256: sha256Hex(h.t, binary),
				Size:   int64(len(binary)),
			},
		},
		Data: release.Artifact{
			Name:   "wordlists.json",
			URL:    h.server.AssetURL("wordlists.json"),
			SHA256: sha256Hex(h.t, data),
			Size:   int64(len(data)),
		},
	}
	if mutate != nil {
		mutate(m)
	}

	raw, err := json.Marshal(m)
	if err != nil {
		h.t.Fatal(err)
	}
	sig := verify.EncodeSignature(ed25519.Sign(h.priv, raw))

	h.server.SetAsset("tavernator", binary)
	h.server.SetAsset("wordlists.json", data)
	h.server.SetRelease("v"+codeVersion, raw, []byte(sig))
}

// stage builds a signed release without publishing it, so a test can place
// several on the server at once and control the order they appear in.
func (h *harness) stage(codeVersion, binaryPath string, mutate func(*release.Manifest)) faketransport.Release {
	h.t.Helper()

	binary, err := os.ReadFile(binaryPath)
	if err != nil {
		h.t.Fatal(err)
	}
	data := h.defaultWordLists("2026.07.12.1")

	m := &release.Manifest{
		Schema:      release.ManifestSchema,
		CodeVersion: codeVersion,
		DataVersion: "2026.07.12.1",
		ReleasedAt:  mustDate(h.t, codeVersion),
		BuiltAt:     mustDate(h.t, codeVersion).Add(-24 * time.Hour),
		DataSchema:  wordlist.SchemaMin,
		Code: map[string]release.Artifact{
			version.Platform(): {
				Name:   "tavernator-" + codeVersion,
				URL:    h.server.AssetURL("tavernator-" + codeVersion),
				SHA256: sha256Hex(h.t, binary),
				Size:   int64(len(binary)),
			},
		},
		Data: release.Artifact{
			Name:   "wordlists.json",
			URL:    h.server.AssetURL("wordlists.json"),
			SHA256: sha256Hex(h.t, data),
			Size:   int64(len(data)),
		},
	}
	if mutate != nil {
		mutate(m)
	}

	raw, err := json.Marshal(m)
	if err != nil {
		h.t.Fatal(err)
	}

	h.server.SetAsset("tavernator-"+codeVersion, binary)
	h.server.SetAsset("wordlists.json", data)

	return faketransport.Release{
		Tag:       "v" + codeVersion,
		Manifest:  raw,
		Signature: []byte(verify.EncodeSignature(ed25519.Sign(h.priv, raw))),
	}
}

// publishSignedBy is publish with a different signing key, for the rejection
// tests.
func (h *harness) publishSignedBy(priv ed25519.PrivateKey, codeVersion, binaryPath string) {
	h.t.Helper()
	orig := h.priv
	h.priv = priv
	defer func() { h.priv = orig }()
	h.publish(codeVersion, "2026.07.12.1", binaryPath, nil)
}

// publishDataOnly publishes a release that changes only the word lists.
//
// The code version is unchanged and its artifacts point at the binary already
// installed, which is what lets the two version streams move independently. The
// release tag advances, so the client still notices it.
func (h *harness) publishDataOnly(tag, codeVersion, dataVersion string, lists *wordlist.Lists, binaryPath string) {
	h.t.Helper()

	binary, err := os.ReadFile(binaryPath)
	if err != nil {
		h.t.Fatal(err)
	}
	lists.Version = dataVersion
	data, err := json.Marshal(lists)
	if err != nil {
		h.t.Fatal(err)
	}

	m := &release.Manifest{
		Schema:      release.ManifestSchema,
		CodeVersion: codeVersion,
		DataVersion: dataVersion,
		ReleasedAt:  mustDate(h.t, tag),
		BuiltAt:     mustDate(h.t, tag),
		DataSchema:  wordlist.SchemaMin,
		Code: map[string]release.Artifact{
			version.Platform(): {
				Name:   "tavernator",
				URL:    h.server.AssetURL("tavernator"),
				SHA256: sha256Hex(h.t, binary),
				Size:   int64(len(binary)),
			},
		},
		Data: release.Artifact{
			Name:   "wordlists.json",
			URL:    h.server.AssetURL("wordlists-" + dataVersion + ".json"),
			SHA256: sha256Hex(h.t, data),
			Size:   int64(len(data)),
		},
	}

	raw, err := json.Marshal(m)
	if err != nil {
		h.t.Fatal(err)
	}

	h.server.SetAsset("tavernator", binary)
	h.server.SetAsset("wordlists-"+dataVersion+".json", data)
	h.server.SetRelease("v"+tag, raw, []byte(verify.EncodeSignature(ed25519.Sign(h.priv, raw))))
}

// writeWordLists installs a data file directly, for tests that need a
// particular vocabulary already in place.
func (h *harness) writeWordLists(name, dataVersion string, adjectives, nouns []string) {
	h.t.Helper()
	b, err := json.Marshal(wordlist.Lists{
		Schema:     wordlist.SchemaMin,
		Version:    dataVersion,
		Adjectives: adjectives,
		Nouns:      nouns,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.install, name), b, 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// name asks the running server to generate one tavern name.
func (h *harness) name() string {
	h.t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url("/name"), nil)
	if err != nil {
		h.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("generating a name: %v\n%s", err, h.logs())
	}
	defer resp.Body.Close()

	var out struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		h.t.Fatal(err)
	}
	return out.Name
}

// waitForDataVersion polls until the serving process reports dataVersion.
func (h *harness) waitForDataVersion(dataVersion string, within time.Duration) httpapi.Health {
	h.t.Helper()
	deadline := time.Now().Add(within)
	var last string
	for time.Now().Before(deadline) {
		got, err := h.health()
		if err == nil {
			last = got.DataVersion
			if got.DataVersion == dataVersion {
				return got
			}
		}
		time.Sleep(pollInterval)
	}
	h.t.Fatalf("server never reported data version %s within %s (last seen %q)\n%s",
		dataVersion, within, last, h.logs())
	return httpapi.Health{}
}

func (h *harness) defaultWordLists(dataVersion string) []byte {
	h.t.Helper()
	lists, err := wordlist.Defaults()
	if err != nil {
		h.t.Fatal(err)
	}
	lists.Version = dataVersion
	b, err := json.Marshal(lists)
	if err != nil {
		h.t.Fatal(err)
	}
	return b
}

// start launches the installed binary and waits for it to serve.
func (h *harness) start() {
	h.t.Helper()

	logFile, err := os.Create(h.logPath)
	if err != nil {
		h.t.Fatal(err)
	}
	h.logFile = logFile

	cmd := exec.Command(h.installedBinary(), "--config", h.configPath)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		h.t.Fatalf("starting tavernator: %v", err)
	}
	h.cmd = cmd

	h.waitForHealthy(15 * time.Second)
}

// stop kills whatever process currently owns the port.
//
// It cannot simply signal h.cmd: after a self-update that process is gone and a
// replacement it spawned owns the port, so the pid to kill is read from the
// live server.
func (h *harness) stop() {
	if pid, err := h.pid(); err == nil {
		if p, err := os.FindProcess(pid); err == nil {
			// Interrupt cannot be delivered to another process on Windows, so
			// fall back to Kill. Leaving the successor alive there keeps the log
			// file open, and Windows refuses to delete an open file — which
			// surfaces as a confusing TempDir cleanup failure rather than as
			// what it is.
			if err := p.Signal(os.Interrupt); err != nil {
				_ = p.Kill()
			}
		}
	}
	if h.cmd != nil && h.cmd.Process != nil {
		_ = h.cmd.Process.Kill()
		_, _ = h.cmd.Process.Wait()
	}
	// Give the survivor a moment to release the port before the next test.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := h.health(); err != nil {
			break
		}
		time.Sleep(pollInterval)
	}
	if h.logFile != nil {
		_ = h.logFile.Close()
		h.logFile = nil
	}
}

func (h *harness) url(path string) string { return "http://" + h.addr + path }

func (h *harness) health() (httpapi.Health, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url("/health"), nil)
	if err != nil {
		return httpapi.Health{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return httpapi.Health{}, err
	}
	defer resp.Body.Close()

	var out httpapi.Health
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return httpapi.Health{}, err
	}
	return out, nil
}

func (h *harness) pid() (int, error) {
	got, err := h.health()
	if err != nil {
		return 0, err
	}
	return got.PID, nil
}

func (h *harness) waitForHealthy(within time.Duration) httpapi.Health {
	h.t.Helper()
	deadline := time.Now().Add(within)
	var lastErr error
	for time.Now().Before(deadline) {
		got, err := h.health()
		if err == nil {
			return got
		}
		lastErr = err
		time.Sleep(pollInterval)
	}
	h.t.Fatalf("no healthy server on %s within %s (last error: %v)\n%s",
		h.addr, within, lastErr, h.logs())
	return httpapi.Health{}
}

// waitForVersion polls until the serving process reports codeVersion.
//
// Polling rather than sleeping is what makes this deterministic: the test
// asserts on the state it cares about instead of guessing how long a restart
// takes on a loaded CI machine.
func (h *harness) waitForVersion(codeVersion string, within time.Duration) httpapi.Health {
	h.t.Helper()
	deadline := time.Now().Add(within)
	var last string
	for time.Now().Before(deadline) {
		got, err := h.health()
		if err == nil {
			last = got.Code
			if got.Code == codeVersion {
				return got
			}
		}
		time.Sleep(pollInterval)
	}
	h.t.Fatalf("server never reported version %s within %s (last seen %q)\n%s",
		codeVersion, within, last, h.logs())
	return httpapi.Health{}
}

// triggerCheck forces an update check, bypassing the poll interval.
func (h *harness) triggerCheck() string {
	h.t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url("/admin/check"), nil)
	if err != nil {
		h.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("triggering update check: %v\n%s", err, h.logs())
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var out struct {
		Decision string `json:"decision"`
		Error    string `json:"error"`
	}
	_ = json.Unmarshal(body, &out)
	if out.Error != "" {
		return out.Error
	}
	return out.Decision
}

func (h *harness) logs() string {
	b, err := os.ReadFile(h.logPath)
	if err != nil {
		return "(no log)"
	}
	return "--- app log ---\n" + string(b)
}

// writeState seeds the probation state file, so a test can place the
// installation in a state that would otherwise take a real failure to reach.
func (h *harness) writeState(st probation.State) {
	h.t.Helper()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.install, "state.json"), append(b, '\n'), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// tryReadState reads the probation state if it exists yet.
func (h *harness) tryReadState() (probation.State, bool) {
	raw, err := os.ReadFile(filepath.Join(h.install, "state.json"))
	if err != nil {
		return probation.State{}, false
	}
	var st probation.State
	if err := json.Unmarshal(raw, &st); err != nil {
		return probation.State{}, false
	}
	return st, true
}

// waitForBlacklist polls until a version has been recorded as failed.
//
// This is the signal that a rollback actually happened. Waiting on the running
// version instead would be useless here: the client is already back on the old
// one before the update starts, so that assertion passes before anything has
// occurred.
func (h *harness) waitForBlacklist(codeVersion string, within time.Duration) probation.State {
	h.t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if st, ok := h.tryReadState(); ok && st.FailedVersions[codeVersion].Attempts > 0 {
			return st
		}
		time.Sleep(pollInterval)
	}
	h.t.Fatalf("%s was never recorded as failed within %s\n%s", codeVersion, within, h.logs())
	return probation.State{}
}

// readState reads the probation state back off disk.
func (h *harness) readState() probation.State {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.install, "state.json"))
	if err != nil {
		h.t.Fatalf("reading probation state: %v\n%s", err, h.logs())
	}
	var st probation.State
	if err := json.Unmarshal(raw, &st); err != nil {
		h.t.Fatal(err)
	}
	return st
}

func (h *harness) installedFiles() []string {
	h.t.Helper()
	entries, err := os.ReadDir(h.install)
	if err != nil {
		h.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}
