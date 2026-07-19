// Package verify is the trust root for the update mechanism.
//
// An auto-updater is remote code execution by design: whoever controls the
// release feed controls every deployed client. TLS protects the transport, but
// it says nothing about whether the artifact at the other end is one we
// published — a compromised release host serves attacker bytes over a perfectly
// valid certificate. So the manifest is signed, the public key is compiled into
// the binary, and nothing is parsed or installed before that signature checks
// out.
package verify

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
)

// ErrSignature means the manifest was not signed by any key this binary trusts.
// It is deliberately indistinguishable between "wrong key" and "tampered
// bytes": both mean the same thing to a client, which is refuse.
var ErrSignature = errors.New("manifest signature is not from a trusted key")

// ErrDigest means an artifact's contents did not match the digest the signed
// manifest declared.
var ErrDigest = errors.New("artifact digest mismatch")

// Verifier checks release material against the trust root.
type Verifier interface {
	// Manifest checks a detached signature over the raw manifest bytes. Callers
	// must call this before parsing those bytes.
	Manifest(raw, sig []byte) error

	// Artifact compares a computed digest against the one the signed manifest
	// declared.
	Artifact(got, want string) error
}

// Ed25519Verifier trusts a set of public keys.
//
// A set rather than a single key is what makes rotation survivable. Releases
// can be signed by a new key while clients that only trust the old one are
// still in the field: publish a version trusting both, wait for it to roll out,
// then switch signing keys. With one key, rotation means every client that has
// not yet updated is stranded forever.
type Ed25519Verifier struct {
	keys []ed25519.PublicKey
}

// NewEd25519Verifier returns a Verifier trusting keys. At least one is required:
// a verifier with no keys would accept nothing, which is safe, but silently
// producing one is not — it turns a misconfigured build into a client that can
// never update again.
func NewEd25519Verifier(keys ...ed25519.PublicKey) (*Ed25519Verifier, error) {
	if len(keys) == 0 {
		return nil, errors.New("verify: at least one public key is required")
	}
	for i, k := range keys {
		if len(k) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("verify: key %d is %d bytes, want %d", i, len(k), ed25519.PublicKeySize)
		}
	}
	return &Ed25519Verifier{keys: keys}, nil
}

// Manifest reports whether sig is a valid signature over raw by a trusted key.
func (v *Ed25519Verifier) Manifest(raw, sig []byte) error {
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("%w: signature is %d bytes, want %d", ErrSignature, len(sig), ed25519.SignatureSize)
	}
	for _, k := range v.keys {
		if ed25519.Verify(k, raw, sig) {
			return nil
		}
	}
	return ErrSignature
}

// Artifact compares digests. Both values come from non-secret data — the
// downloaded bytes and the signed manifest — so an ordinary comparison is
// appropriate; there is no secret whose length or content could leak.
func (v *Ed25519Verifier) Artifact(got, want string) error {
	if !strings.EqualFold(got, want) {
		return fmt.Errorf("%w: computed %s, manifest declared %s", ErrDigest, got, want)
	}
	return nil
}

// Keys returns the trusted public keys, for reporting on /health.
func (v *Ed25519Verifier) Keys() []ed25519.PublicKey { return v.keys }

// Hasher computes an artifact digest while the artifact streams past.
//
// Downloads are hashed as they are written rather than by re-reading the file
// afterwards: it avoids a second pass over a large file, and it removes the
// window in which what was verified and what was written could differ.
type Hasher struct{ h hash.Hash }

// NewHasher returns a Hasher for SHA-256.
func NewHasher() *Hasher { return &Hasher{h: sha256.New()} }

func (h *Hasher) Write(p []byte) (int, error) { return h.h.Write(p) }

// Hex returns the digest computed so far.
func (h *Hasher) Hex() string { return hex.EncodeToString(h.h.Sum(nil)) }

// SHA256Reader returns the digest of everything readable from r.
func SHA256Reader(r io.Reader) (string, error) {
	h := NewHasher()
	if _, err := io.Copy(h, r); err != nil {
		return "", fmt.Errorf("hash: %w", err)
	}
	return h.Hex(), nil
}
