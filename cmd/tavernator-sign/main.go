// Command tavernator-sign signs a release manifest.
//
// It signs and does nothing else. Verification lives in tavernator-verify,
// which needs no secret and ships with each release. Keeping them apart matters
// more than the line count saved by combining them: one tool takes the private
// key that controls the fleet, the other is meant to be handed to strangers, and
// a single binary that did both invited exactly the confusion of wondering which
// mode wanted which key.
//
// It signs the manifest and nothing else. The manifest carries the SHA-256 of
// every artifact, so one signature transitively covers all the bytes — and,
// unlike per-artifact signatures, it binds those bytes to a version number.
// Signing artifacts individually would prove who built a binary but not what
// version it was published as, leaving room to serve an old, validly signed
// binary under a new label.
package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/verify"
)

// signingKeyEnv carries the key in CI, where writing a secret to disk would
// leave it in the runner's filesystem and any uploaded artifacts.
const signingKeyEnv = "TAVERNATOR_SIGNING_KEY"

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "tavernator-sign:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("tavernator-sign", flag.ContinueOnError)
	fs.SetOutput(stderr)
	in := fs.String("in", "", "manifest to sign (required)")
	out := fs.String("out", "", "signature output path (default: <in>.sig)")
	keyFile := fs.String("key", "", "private key file (default: $"+signingKeyEnv+")")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *in == "" {
		return errors.New("-in is required")
	}
	if *out == "" {
		*out = *in + ".sig"
	}

	priv, err := loadKey(*keyFile)
	if err != nil {
		return err
	}

	raw, err := os.ReadFile(*in)
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}

	// Validate before signing. A signature is a promise that these bytes are
	// ours, and it is far cheaper to catch a malformed manifest here than to
	// discover it after every client has rejected the release.
	if _, err := release.ParseManifest(raw); err != nil {
		return fmt.Errorf("refusing to sign an invalid manifest: %w", err)
	}

	// Sign the exact bytes on disk, not a re-encoding of the parsed manifest:
	// clients verify against what they are served, and any re-marshalling
	// (key order, whitespace) would invalidate the signature.
	sig := verify.EncodeSignature(ed25519.Sign(priv, raw))

	if err := os.WriteFile(*out, []byte(sig+"\n"), 0o644); err != nil {
		return fmt.Errorf("write signature: %w", err)
	}
	fmt.Fprintf(stdout, "signed %s -> %s\n", *in, *out)
	return nil
}

func loadKey(path string) (ed25519.PrivateKey, error) {
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read signing key: %w", err)
		}
		return verify.ParsePrivateKey(string(b))
	}
	if env := os.Getenv(signingKeyEnv); env != "" {
		return verify.ParsePrivateKey(env)
	}
	return nil, fmt.Errorf("no signing key: pass -key or set $%s", signingKeyEnv)
}
