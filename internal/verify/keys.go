package verify

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// embeddedKeysHex is the trust root: a comma-separated list of hex-encoded
// ed25519 public keys, baked in at link time by the release pipeline.
//
//	-ldflags "-X github.com/jefffroman/tavernator/internal/verify.embeddedKeysHex=<hex>[,<hex>]"
//
// It is a var rather than a const solely so -X can reach it. It is deliberately
// NOT configurable by file, flag, or environment variable: the trust root has to
// live somewhere an attacker who can write to the config or the environment
// cannot reach, or it is not a trust root at all.
//
// An unstamped build has no keys, so it can verify nothing and therefore cannot
// update. That is the correct default: a development binary should never
// install code.
var embeddedKeysHex = ""

// ErrNoTrustedKeys means this binary was built without a signing key, so it
// cannot verify releases and must not update.
var ErrNoTrustedKeys = errors.New("verify: no trusted signing keys are compiled into this binary")

// Embedded returns a Verifier for the compiled-in trust root.
func Embedded() (*Ed25519Verifier, error) {
	keys, err := ParseKeyList(embeddedKeysHex)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, ErrNoTrustedKeys
	}
	return NewEd25519Verifier(keys...)
}

// HasEmbeddedKeys reports whether this build carries a trust root, so startup
// can report the reason self-update is inert rather than failing silently.
func HasEmbeddedKeys() bool {
	keys, err := ParseKeyList(embeddedKeysHex)
	return err == nil && len(keys) > 0
}

// ParseKeyList parses a comma-separated list of hex-encoded ed25519 public keys.
func ParseKeyList(s string) ([]ed25519.PublicKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	var keys []ed25519.PublicKey
	for i, field := range strings.Split(s, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		b, err := hex.DecodeString(field)
		if err != nil {
			return nil, fmt.Errorf("verify: key %d is not hex: %w", i, err)
		}
		if len(b) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("verify: key %d is %d bytes, want %d", i, len(b), ed25519.PublicKeySize)
		}
		keys = append(keys, ed25519.PublicKey(b))
	}
	return keys, nil
}

// EncodeKey renders a public key for embedding.
func EncodeKey(k ed25519.PublicKey) string { return hex.EncodeToString(k) }
