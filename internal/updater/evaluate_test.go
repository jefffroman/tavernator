package updater

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/verify"
)

var (
	testPub  ed25519.PublicKey
	testPriv ed25519.PrivateKey
)

func init() {
	var err error
	testPub, testPriv, err = ed25519.GenerateKey(nil)
	if err != nil {
		panic(err)
	}
}

func art(name string) release.Artifact {
	return release.Artifact{
		Name:   name,
		URL:    "https://example.com/" + name,
		SHA256: strings.Repeat("ab", 32),
		Size:   1024,
	}
}

func manifest(mut func(*release.Manifest)) *release.Manifest {
	m := &release.Manifest{
		Schema:      release.ManifestSchema,
		CodeVersion: "2026.07.19.1",
		DataVersion: "2026.07.12.1",
		ReleasedAt:  time.Date(2026, 7, 19, 9, 0, 0, 0, time.UTC),
		BuiltAt:     time.Date(2026, 7, 19, 8, 0, 0, 0, time.UTC),
		DataSchema:  1,
		Code: map[string]release.Artifact{
			"darwin/arm64": art("tavernator_darwin_arm64"),
			"linux/amd64":  art("tavernator_linux_amd64"),
		},
		Data: art("wordlists.json"),
	}
	if mut != nil {
		mut(m)
	}
	return m
}

func verifier(t *testing.T) verify.Verifier {
	t.Helper()
	v, err := verify.NewEd25519Verifier(testPub)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// signRaw signs arbitrary bytes, so tests can pair any payload with a genuine
// or a bogus signature independently.
func signRaw(raw []byte) []byte { return ed25519.Sign(testPriv, raw) }

func marshal(t *testing.T, m *release.Manifest) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// baseInputs describes a client running 2026.07.18.1 on darwin/arm64, on a day
// when 2026.07.19.1 is available.
func baseInputs(t *testing.T, m *release.Manifest) Inputs {
	t.Helper()
	raw := marshal(t, m)
	return Inputs{
		Raw:           raw,
		Sig:           signRaw(raw),
		ServerTime:    time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC),
		RunningCode:   release.MustParseVersion("2026.07.18.1"),
		RunningData:   release.MustParseVersion("2026.07.12.1"),
		Platform:      "darwin/arm64",
		DataSchemaMin: 1,
		DataSchemaMax: 1,
		Blacklist:     map[string]int{},
		MaxAttempts:   2,
	}
}

func TestEvaluatePlansACodeUpdate(t *testing.T) {
	in := baseInputs(t, manifest(nil))

	plan, err := Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if !plan.Code {
		t.Errorf("Code = false, want true (reason: %s)", plan.Reason)
	}
	if plan.Data {
		t.Error("Data = true, want false: data version is unchanged")
	}
	if plan.CodeArtifact.Name != "tavernator_darwin_arm64" {
		t.Errorf("CodeArtifact = %q, want the darwin/arm64 build", plan.CodeArtifact.Name)
	}
}

// The single most important ordering property in the system: the signature is
// checked before the bytes are parsed, so a JSON decoder is never run over
// attacker-controlled input in order to decide whether to trust it.
//
// Asserted by pairing malformed bytes with a *valid* signature and with an
// invalid one. If parsing came first, both would report a parse error. Because
// verification comes first, only the correctly signed garbage reaches the parser.
func TestEvaluateVerifiesSignatureBeforeParsing(t *testing.T) {
	garbage := []byte("{this is not a manifest")

	in := baseInputs(t, manifest(nil))
	in.Raw, in.Sig = garbage, signRaw(garbage)
	_, err := Evaluate(verifier(t), in)
	if err == nil {
		t.Fatal("Evaluate() = nil for malformed manifest, want an error")
	}
	if errors.Is(err, verify.ErrSignature) {
		t.Fatal("correctly signed garbage reported a signature error, want a parse error")
	}

	in.Sig = []byte(strings.Repeat("\x00", ed25519.SignatureSize))
	if _, err := Evaluate(verifier(t), in); !errors.Is(err, verify.ErrSignature) {
		t.Errorf("Evaluate() = %v for badly signed garbage, want ErrSignature — "+
			"the parser must not be reached before verification", err)
	}
}

func TestEvaluateRejectsTamperedManifest(t *testing.T) {
	in := baseInputs(t, manifest(nil))
	// Signature was over the original bytes; swap the payload underneath it.
	in.Raw = marshal(t, manifest(func(m *release.Manifest) {
		m.Code["darwin/arm64"] = art("evil_binary")
	}))

	_, err := Evaluate(verifier(t), in)
	if !errors.Is(err, verify.ErrSignature) {
		t.Errorf("Evaluate() = %v, want ErrSignature", err)
	}
}

func TestEvaluateRejectsSignatureFromAnUntrustedKey(t *testing.T) {
	otherPub, otherPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = otherPub

	in := baseInputs(t, manifest(nil))
	in.Sig = ed25519.Sign(otherPriv, in.Raw)

	if _, err := Evaluate(verifier(t), in); !errors.Is(err, verify.ErrSignature) {
		t.Errorf("Evaluate() = %v, want ErrSignature", err)
	}
}

// Rotation has to be possible without stranding clients that only trust the old
// key, so a verifier holding several keys accepts a signature from any of them.
func TestEvaluateAcceptsAnyTrustedKey(t *testing.T) {
	newPub, newPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := verify.NewEd25519Verifier(testPub, newPub)
	if err != nil {
		t.Fatal(err)
	}

	in := baseInputs(t, manifest(nil))
	in.Sig = ed25519.Sign(newPriv, in.Raw)

	plan, err := Evaluate(v, in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil for a signature from the rotated-in key", err)
	}
	if !plan.Code {
		t.Errorf("Code = false, want true (reason: %s)", plan.Reason)
	}
}

// A release dated in the future is held until its day, so a rollout can be
// timed to an announcement.
func TestEvaluateHoldsStagedReleases(t *testing.T) {
	m := manifest(func(m *release.Manifest) {
		m.CodeVersion = "2026.08.01.1"
		m.ReleasedAt = time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	})
	in := baseInputs(t, m)

	plan, err := Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if plan.Code {
		t.Error("Code = true for a future-dated release, want false")
	}
	if !strings.Contains(plan.Reason, "staged") {
		t.Errorf("Reason = %q, want it to explain the release is staged", plan.Reason)
	}

	// Once the server's date arrives, the same manifest is eligible.
	in.ServerTime = time.Date(2026, 8, 1, 6, 0, 0, 0, time.UTC)
	plan, err = Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if !plan.Code {
		t.Errorf("Code = false once the release date arrived (reason: %s)", plan.Reason)
	}
}

// A release dated today but timestamped later today must not be held until
// tomorrow: CalVer expresses days, so the comparison is at day granularity.
func TestEvaluateAppliesReleasesLaterOnTheSameDay(t *testing.T) {
	m := manifest(func(m *release.Manifest) {
		m.ReleasedAt = time.Date(2026, 7, 19, 23, 30, 0, 0, time.UTC)
	})
	in := baseInputs(t, m)
	in.ServerTime = time.Date(2026, 7, 19, 0, 15, 0, 0, time.UTC)

	plan, err := Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if !plan.Code {
		t.Errorf("Code = false for a release dated today (reason: %s)", plan.Reason)
	}
}

// The embargo must key off the server's clock, never the client's: a client
// with a broken clock would otherwise install early or never install at all.
func TestEvaluateIgnoresTheLocalClock(t *testing.T) {
	m := manifest(func(m *release.Manifest) {
		m.CodeVersion = "2026.08.01.1"
		m.ReleasedAt = time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	})
	in := baseInputs(t, m)
	// Evaluate takes no clock at all — ServerTime is the only time input, which
	// is what makes this property structural rather than a convention.
	in.ServerTime = time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC)

	plan, _ := Evaluate(verifier(t), in)
	if plan.Code {
		t.Error("a staged release was applied; the decision consulted something other than ServerTime")
	}
}

func TestEvaluateRefusesDowngrades(t *testing.T) {
	m := manifest(func(m *release.Manifest) {
		m.CodeVersion = "2026.07.10.1"
		m.ReleasedAt = time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC)
	})
	in := baseInputs(t, m)

	plan, err := Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if plan.Code {
		t.Error("Code = true for an older release, want false")
	}
	if !strings.Contains(plan.Reason, "downgrade") {
		t.Errorf("Reason = %q, want it to name the refused downgrade", plan.Reason)
	}
}

func TestEvaluateSkipsBlacklistedVersions(t *testing.T) {
	in := baseInputs(t, manifest(nil))
	in.Blacklist = map[string]int{"2026.07.19.1": 2}

	plan, err := Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if plan.Code {
		t.Error("Code = true for a blacklisted version, want false")
	}
	if !strings.Contains(plan.Reason, "will not be retried") {
		t.Errorf("Reason = %q, want it to explain the version is blacklisted", plan.Reason)
	}
}

// Below the threshold a version is still retried: one transient failure should
// not permanently pin a fleet to an old release.
func TestEvaluateRetriesBelowTheAttemptLimit(t *testing.T) {
	in := baseInputs(t, manifest(nil))
	in.Blacklist = map[string]int{"2026.07.19.1": 1}

	plan, err := Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if !plan.Code {
		t.Errorf("Code = false after only one failure (reason: %s)", plan.Reason)
	}
}

func TestEvaluateSkipsWhenNoArtifactForPlatform(t *testing.T) {
	in := baseInputs(t, manifest(nil))
	in.Platform = "openbsd/riscv64"

	plan, err := Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if plan.Code {
		t.Error("Code = true with no artifact for this platform, want false")
	}
	if !strings.Contains(plan.Reason, "openbsd/riscv64") {
		t.Errorf("Reason = %q, want it to name the unsupported platform", plan.Reason)
	}
}

func TestEvaluateReportsUpToDate(t *testing.T) {
	in := baseInputs(t, manifest(nil))
	in.RunningCode = release.MustParseVersion("2026.07.19.1")

	plan, err := Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if plan.Any() {
		t.Errorf("plan calls for action when already current: %+v", plan)
	}
	if !strings.Contains(plan.Reason, "up to date") {
		t.Errorf("Reason = %q, want it to say up to date", plan.Reason)
	}
}

// A word list bump with unchanged code is the no-restart path.
func TestEvaluatePlansDataOnlyUpdate(t *testing.T) {
	m := manifest(func(m *release.Manifest) { m.DataVersion = "2026.07.20.1" })
	in := baseInputs(t, m)
	in.RunningCode = release.MustParseVersion("2026.07.19.1")

	plan, err := Evaluate(verifier(t), in)
	if err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}
	if plan.Code {
		t.Error("Code = true when only the word lists moved, want false")
	}
	if !plan.Data {
		t.Errorf("Data = false, want true (reason: %s)", plan.Reason)
	}
	if plan.DataArtifact.Name != "wordlists.json" {
		t.Errorf("DataArtifact = %q, want the word list artifact", plan.DataArtifact.Name)
	}
}

// Word lists written for a newer binary must not be loaded on their own: this
// process could not parse them. Taken together with the code update they are
// fine, because the new binary reads them at startup.
func TestEvaluateHandlesDataSchemaAheadOfBinary(t *testing.T) {
	m := manifest(func(m *release.Manifest) {
		m.DataVersion = "2026.07.20.1"
		m.DataSchema = 2
	})

	t.Run("alone it is skipped", func(t *testing.T) {
		in := baseInputs(t, m)
		in.RunningCode = release.MustParseVersion("2026.07.19.1") // no code update

		plan, err := Evaluate(verifier(t), in)
		if err != nil {
			t.Fatalf("Evaluate() = %v, want nil", err)
		}
		if plan.Data {
			t.Error("Data = true for a schema this binary cannot parse, want false")
		}
		if !strings.Contains(plan.Reason, "newer binary") {
			t.Errorf("Reason = %q, want it to explain a newer binary is needed", plan.Reason)
		}
	})

	t.Run("alongside a code update it is taken", func(t *testing.T) {
		in := baseInputs(t, m) // running 2026.07.18.1, so code updates too

		plan, err := Evaluate(verifier(t), in)
		if err != nil {
			t.Fatalf("Evaluate() = %v, want nil", err)
		}
		if !plan.Code || !plan.Data {
			t.Errorf("Code=%v Data=%v, want both true (reason: %s)", plan.Code, plan.Data, plan.Reason)
		}
	})
}

func TestEvaluateRejectsManifestFromANewerPipeline(t *testing.T) {
	m := manifest(func(m *release.Manifest) { m.Schema = release.ManifestSchema + 1 })
	in := baseInputs(t, m)

	_, err := Evaluate(verifier(t), in)
	if !errors.Is(err, release.ErrManifestSchema) {
		t.Errorf("Evaluate() = %v, want ErrManifestSchema", err)
	}
}

func TestEvaluateRejectsMalformedManifests(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*release.Manifest)
	}{
		{"bad code version", func(m *release.Manifest) { m.CodeVersion = "v2.0" }},
		{"impossible date", func(m *release.Manifest) { m.CodeVersion = "2026.02.30.1" }},
		{"no released_at", func(m *release.Manifest) { m.ReleasedAt = time.Time{} }},
		{"no code artifacts", func(m *release.Manifest) { m.Code = nil }},
		{"relative artifact url", func(m *release.Manifest) {
			a := m.Code["darwin/arm64"]
			a.URL = "/downloads/tavernator"
			m.Code["darwin/arm64"] = a
		}},
		{"short digest", func(m *release.Manifest) {
			a := m.Code["darwin/arm64"]
			a.SHA256 = "abc123"
			m.Code["darwin/arm64"] = a
		}},
		{"non-hex digest", func(m *release.Manifest) {
			a := m.Code["darwin/arm64"]
			a.SHA256 = strings.Repeat("zz", 32)
			m.Code["darwin/arm64"] = a
		}},
		{"zero size", func(m *release.Manifest) {
			a := m.Code["darwin/arm64"]
			a.Size = 0
			m.Code["darwin/arm64"] = a
		}},
		{"platform key not goos/goarch", func(m *release.Manifest) {
			m.Code = map[string]release.Artifact{"darwin-arm64": art("x")}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := baseInputs(t, manifest(tt.mutate))
			if _, err := Evaluate(verifier(t), in); err == nil {
				t.Error("Evaluate() = nil, want an error for a malformed manifest")
			}
		})
	}
}

// A signature of the wrong length must be rejected outright rather than reaching
// ed25519.Verify, which panics on a malformed key or signature size.
func TestEvaluateRejectsMalformedSignature(t *testing.T) {
	in := baseInputs(t, manifest(nil))
	in.Sig = []byte("too short")

	if _, err := Evaluate(verifier(t), in); !errors.Is(err, verify.ErrSignature) {
		t.Errorf("Evaluate() = %v, want ErrSignature", err)
	}
}
