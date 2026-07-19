// Command tavernator-verify checks a downloaded release before you run it.
//
// Every update after the first is verified by the program itself, against a key
// compiled into the binary. The first install is the one nothing has checked for
// you, and this closes that gap without requiring a Go toolchain or a source
// checkout.
//
// It carries the same compiled-in trust root as the client, so there is no key
// to copy from a web page — and it prints that key, so it can be compared
// against the one published in the README, which travels by a different route.
//
// A caveat worth stating plainly: a verifier downloaded from the same place as
// the artifact cannot, by itself, establish that the place is trustworthy.
// Anyone able to replace one could replace both. What it does give you is a
// check that is independent of the client, and a key you can compare against a
// source that is not the release page.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/verify"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "FAILED:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("tavernator-verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `tavernator-verify — check a downloaded release before running it

  tavernator-verify [-manifest manifest.json] [-artifact <file>]

Verifies that the manifest was signed by the key this tool trusts, and that the
artifact is one the manifest declares. Exits non-zero if either fails.

`)
		fs.PrintDefaults()
	}

	manifestPath := fs.String("manifest", "manifest.json", "the release manifest")
	sigPath := fs.String("sig", "", "detached signature (default: <manifest>.sig)")
	artifact := fs.String("artifact", "", "a downloaded file to check against the manifest")
	showKeys := fs.Bool("keys", false, "print the trusted keys and exit")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sigPath == "" {
		*sigPath = *manifestPath + ".sig"
	}

	v, err := verify.Embedded()
	if err != nil {
		return fmt.Errorf("this build carries no trust root, so it can verify nothing: %w", err)
	}

	// Print the key first, always. Comparing it against the one published in the
	// README — which reaches you by a different route than the release page — is
	// what makes this more than a self-consistent check.
	for _, k := range v.Keys() {
		fmt.Fprintf(stdout, "trusted key: %s\n", verify.EncodeKey(k))
	}
	if *showKeys {
		return nil
	}

	raw, err := os.ReadFile(*manifestPath)
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	sigRaw, err := os.ReadFile(*sigPath)
	if err != nil {
		return fmt.Errorf("read signature: %w", err)
	}
	sig, err := verify.DecodeSignature(sigRaw)
	if err != nil {
		return err
	}

	// Signature before parse, exactly as the client does it.
	if err := v.Manifest(raw, sig); err != nil {
		return fmt.Errorf("signature: %w", err)
	}
	m, err := release.ParseManifest(raw)
	if err != nil {
		return fmt.Errorf("signature is valid but the manifest is not: %w", err)
	}
	fmt.Fprintf(stdout, "signature:   OK   code %s, data %s, %d platforms\n",
		m.CodeVersion, m.DataVersion, len(m.Code))

	if *artifact == "" {
		fmt.Fprintf(stdout, "\nPass -artifact <file> to also check a downloaded binary.\n")
		return nil
	}
	return checkArtifact(stdout, m, *artifact)
}

// checkArtifact hashes a downloaded file and looks for it anywhere in the
// manifest.
//
// It searches rather than requiring the caller to name their platform: the
// question a person actually has is "is this file one of yours", and making them
// first work out whether they are darwin/arm64 only invites a wrong answer.
func checkArtifact(stdout io.Writer, m *release.Manifest, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("read artifact: %w", err)
	}
	defer f.Close()

	digest, err := verify.SHA256Reader(f)
	if err != nil {
		return err
	}

	for platform, a := range m.Code {
		if a.SHA256 == digest {
			fmt.Fprintf(stdout, "artifact:    OK   %s is the %s build of %s\n",
				filepath.Base(path), platform, m.CodeVersion)
			return nil
		}
	}
	if m.Data.SHA256 == digest {
		fmt.Fprintf(stdout, "artifact:    OK   %s is the word lists, version %s\n",
			filepath.Base(path), m.DataVersion)
		return nil
	}

	return fmt.Errorf("%s (sha256 %s) is not any artifact this manifest declares — "+
		"it may be corrupt, from a different release, or not ours", filepath.Base(path), digest)
}
