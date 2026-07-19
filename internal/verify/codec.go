package verify

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// Signatures are base64 so a .sig file stays a single copy-pasteable line, and
// so CI can move one through an environment variable without binary-safety
// concerns. Keeping the encoding in one place means the signer and the verifier
// cannot drift apart.

// EncodeSignature renders a detached signature for writing to a .sig file.
func EncodeSignature(sig []byte) string {
	return base64.StdEncoding.EncodeToString(sig)
}

// DecodeSignature parses the contents of a .sig file, tolerating the trailing
// newline that every text editor and shell redirect will add.
func DecodeSignature(b []byte) ([]byte, error) {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("decode signature: %w", err)
	}
	if len(sig) != ed25519.SignatureSize {
		return nil, fmt.Errorf("signature is %d bytes, want %d", len(sig), ed25519.SignatureSize)
	}
	return sig, nil
}

// Private keys are stored as the 32-byte ed25519 seed rather than the expanded
// 64-byte form: it is the smaller secret to handle, and the expanded key is
// derivable from it.

// EncodePrivateKey renders a private key as a hex seed.
func EncodePrivateKey(priv ed25519.PrivateKey) string {
	return hex.EncodeToString(priv.Seed())
}

// ParsePrivateKey parses a hex seed produced by EncodePrivateKey.
func ParsePrivateKey(s string) (ed25519.PrivateKey, error) {
	seed, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("signing key is not hex: %w", err)
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("signing key is %d bytes, want a %d-byte seed", len(seed), ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
