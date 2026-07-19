// Command tavernator-keygen creates the ed25519 signing key for releases.
//
// The private key signs release manifests and belongs in a secret store — a
// GitHub Actions secret for this project. The public key is compiled into every
// client binary as its trust root:
//
//	go build -ldflags "-X github.com/jefffroman/tavernator/internal/verify.embeddedKeysHex=<public key>"
//
// Clients trust a *set* of keys, so rotating means shipping a release that
// trusts both old and new, waiting for it to roll out, then signing with the
// new key alone. Retiring a key before clients have adopted its replacement
// strands every client that has not updated.
package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/jefffroman/tavernator/internal/verify"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "tavernator-keygen:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("tavernator-keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "write the private key here (required)")
	force := fs.Bool("force", false, "overwrite an existing private key file")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("-out is required")
	}

	// Refuse to clobber an existing key by default. Overwriting the signing key
	// for a fleet already trusting its public half is unrecoverable: no future
	// release can be verified by the clients in the field.
	if !*force {
		if _, err := os.Stat(*out); err == nil {
			return fmt.Errorf("%s already exists; pass -force only if you are certain no clients trust it", *out)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return fmt.Errorf("generate key: %w", err)
	}

	// 0600: the file is a secret, and a signing key readable by other local
	// users is no longer a trust root.
	if err := os.WriteFile(*out, []byte(verify.EncodePrivateKey(priv)+"\n"), 0o600); err != nil {
		return fmt.Errorf("write private key: %w", err)
	}

	fmt.Fprintf(stdout, "private key written to %s (keep secret; store as a CI secret)\n\n", *out)
	fmt.Fprintf(stdout, "public key (compile into clients):\n%s\n\n", verify.EncodeKey(pub))
	fmt.Fprintf(stdout, "build flag:\n-ldflags \"-X github.com/jefffroman/tavernator/internal/verify.embeddedKeysHex=%s\"\n",
		verify.EncodeKey(pub))
	return nil
}
