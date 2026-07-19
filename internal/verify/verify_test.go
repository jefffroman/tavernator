package verify

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
)

func keypair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func TestManifestAcceptsGenuineSignature(t *testing.T) {
	pub, priv := keypair(t)
	v, err := NewEd25519Verifier(pub)
	if err != nil {
		t.Fatal(err)
	}

	raw := []byte(`{"schema":1}`)
	if err := v.Manifest(raw, ed25519.Sign(priv, raw)); err != nil {
		t.Errorf("Manifest() = %v, want nil", err)
	}
}

func TestManifestRejectsTamperedBytes(t *testing.T) {
	pub, priv := keypair(t)
	v, _ := NewEd25519Verifier(pub)

	raw := []byte(`{"code_version":"2026.07.19.1"}`)
	sig := ed25519.Sign(priv, raw)

	if err := v.Manifest([]byte(`{"code_version":"2026.07.19.2"}`), sig); !errors.Is(err, ErrSignature) {
		t.Errorf("Manifest() = %v, want ErrSignature", err)
	}
}

func TestManifestRejectsUntrustedKey(t *testing.T) {
	pub, _ := keypair(t)
	_, otherPriv := keypair(t)
	v, _ := NewEd25519Verifier(pub)

	raw := []byte(`{"schema":1}`)
	if err := v.Manifest(raw, ed25519.Sign(otherPriv, raw)); !errors.Is(err, ErrSignature) {
		t.Errorf("Manifest() = %v, want ErrSignature", err)
	}
}

// ed25519.Verify panics on a wrong-sized signature, so the length must be
// checked before it is reached. A malformed release must be rejected, not fatal.
func TestManifestRejectsWrongSizedSignatureWithoutPanicking(t *testing.T) {
	pub, _ := keypair(t)
	v, _ := NewEd25519Verifier(pub)

	for _, sig := range [][]byte{nil, {}, []byte("short"), bytes.Repeat([]byte{1}, 65)} {
		if err := v.Manifest([]byte(`{}`), sig); !errors.Is(err, ErrSignature) {
			t.Errorf("Manifest(sig len %d) = %v, want ErrSignature", len(sig), err)
		}
	}
}

// Rotation: a client trusting both keys accepts releases signed by either, which
// is what lets the signing key change without stranding clients in the field.
func TestVerifierAcceptsAnyOfSeveralKeys(t *testing.T) {
	oldPub, oldPriv := keypair(t)
	newPub, newPriv := keypair(t)

	v, err := NewEd25519Verifier(oldPub, newPub)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"schema":1}`)
	if err := v.Manifest(raw, ed25519.Sign(oldPriv, raw)); err != nil {
		t.Errorf("old key rejected: %v", err)
	}
	if err := v.Manifest(raw, ed25519.Sign(newPriv, raw)); err != nil {
		t.Errorf("new key rejected: %v", err)
	}
}

// Silently producing a verifier that trusts nothing would turn a misconfigured
// build into a client that can never update again.
func TestNewEd25519VerifierRequiresAKey(t *testing.T) {
	if _, err := NewEd25519Verifier(); err == nil {
		t.Error("NewEd25519Verifier() with no keys = nil error, want an error")
	}
}

func TestNewEd25519VerifierRejectsMalformedKey(t *testing.T) {
	if _, err := NewEd25519Verifier(ed25519.PublicKey([]byte("too short"))); err == nil {
		t.Error("NewEd25519Verifier() with a short key = nil error, want an error")
	}
}

func TestArtifactDigestComparison(t *testing.T) {
	v, _ := NewEd25519Verifier(mustPub(t))
	digest := strings.Repeat("ab", 32)

	if err := v.Artifact(digest, digest); err != nil {
		t.Errorf("Artifact() = %v for matching digests, want nil", err)
	}
	// Hex case must not decide whether an update installs.
	if err := v.Artifact(strings.ToUpper(digest), digest); err != nil {
		t.Errorf("Artifact() = %v for case-differing digests, want nil", err)
	}
	if err := v.Artifact(strings.Repeat("cd", 32), digest); !errors.Is(err, ErrDigest) {
		t.Errorf("Artifact() = %v for mismatched digests, want ErrDigest", err)
	}
}

func TestHasherMatchesKnownDigest(t *testing.T) {
	// SHA-256 of the empty input.
	const empty = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got := NewHasher().Hex(); got != empty {
		t.Errorf("Hex() = %s, want %s", got, empty)
	}

	// SHA-256 of "abc".
	const abc = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	got, err := SHA256Reader(strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}
	if got != abc {
		t.Errorf("SHA256Reader() = %s, want %s", got, abc)
	}
}

// Downloads are hashed as they stream, so incremental writes must produce the
// same digest as a single one.
func TestHasherAccumulatesAcrossWrites(t *testing.T) {
	h := NewHasher()
	for _, chunk := range []string{"a", "b", "c"} {
		if _, err := h.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	want, err := SHA256Reader(strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Hex(); got != want {
		t.Errorf("chunked digest = %s, want %s", got, want)
	}
}

func TestParseKeyList(t *testing.T) {
	pub1, _ := keypair(t)
	pub2, _ := keypair(t)

	keys, err := ParseKeyList(EncodeKey(pub1) + "," + EncodeKey(pub2))
	if err != nil {
		t.Fatalf("ParseKeyList() = %v, want nil", err)
	}
	if len(keys) != 2 {
		t.Fatalf("ParseKeyList() returned %d keys, want 2", len(keys))
	}
	if !keys[0].Equal(pub1) || !keys[1].Equal(pub2) {
		t.Error("ParseKeyList() did not round trip the keys")
	}

	// Whitespace around entries is a realistic result of shell quoting in CI.
	if _, err := ParseKeyList("  " + EncodeKey(pub1) + " , " + EncodeKey(pub2) + " "); err != nil {
		t.Errorf("ParseKeyList() rejected padded input: %v", err)
	}

	if keys, err := ParseKeyList(""); err != nil || len(keys) != 0 {
		t.Errorf("ParseKeyList(\"\") = %v, %v; want no keys and no error", keys, err)
	}
	if _, err := ParseKeyList("nothex"); err == nil {
		t.Error("ParseKeyList(nothex) = nil error, want an error")
	}
	if _, err := ParseKeyList("abcd"); err == nil {
		t.Error("ParseKeyList() accepted a key of the wrong length")
	}
}

// An unstamped build carries no trust root and therefore cannot update. This is
// the safe default, and it must be reported as such rather than as a crash.
func TestUnstampedBuildHasNoTrustRoot(t *testing.T) {
	if HasEmbeddedKeys() {
		t.Skip("this test binary was built with keys stamped in")
	}
	if _, err := Embedded(); !errors.Is(err, ErrNoTrustedKeys) {
		t.Errorf("Embedded() = %v, want ErrNoTrustedKeys", err)
	}
}

func mustPub(t *testing.T) ed25519.PublicKey {
	t.Helper()
	pub, _ := keypair(t)
	return pub
}
