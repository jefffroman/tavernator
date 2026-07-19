// Command tavernator-manifest builds the release manifest.
//
// It exists as a program rather than a pile of shell in the release workflow
// because the manifest is the signed root of trust: every digest a client
// checks comes from here. Building it in Go means it is validated by the same
// code the client validates it with, so a malformed release fails at the point
// it is created rather than silently at every client.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/verify"
	"github.com/jefffroman/tavernator/internal/wordlist"
)

// artifactPrefix is the naming convention the build step produces:
// tavernator_<goos>_<goarch>[.exe]. The platform key in the manifest is derived
// from it, so the two cannot disagree.
const artifactPrefix = "tavernator_"

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "tavernator-manifest:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("tavernator-manifest", flag.ContinueOnError)
	fs.SetOutput(stderr)

	dir := fs.String("dir", "", "directory holding the built artifacts (required)")
	baseURL := fs.String("base-url", "", "URL prefix the artifacts will be served from (required)")
	codeVersion := fs.String("code-version", "", "CalVer version of the binaries (required)")
	dataVersion := fs.String("data-version", "", "CalVer version of the word lists (required)")
	releasedAt := fs.String("released-at", "", "date the release becomes eligible, YYYY-MM-DD (default: the code version's date)")
	builtAt := fs.String("built-at", "", "RFC3339 build time (default: now)")
	out := fs.String("out", "manifest.json", "where to write the manifest")
	notes := fs.String("notes", "", "human-readable release notes")

	if err := fs.Parse(args); err != nil {
		return err
	}
	for name, v := range map[string]string{
		"-dir": *dir, "-base-url": *baseURL, "-code-version": *codeVersion, "-data-version": *dataVersion,
	} {
		if v == "" {
			return fmt.Errorf("%s is required", name)
		}
	}

	codeVer, err := release.ParseVersion(*codeVersion)
	if err != nil {
		return err
	}

	// A release goes live on its version's date unless deliberately held for a
	// later one. Defaulting this way means the common case cannot disagree with
	// itself, and staging stays an explicit act.
	eligible := codeVer.Date()
	if *releasedAt != "" {
		if eligible, err = time.Parse(time.DateOnly, *releasedAt); err != nil {
			return fmt.Errorf("parse -released-at: %w", err)
		}
	}

	built := time.Now().UTC()
	if *builtAt != "" {
		if built, err = time.Parse(time.RFC3339, *builtAt); err != nil {
			return fmt.Errorf("parse -built-at: %w", err)
		}
	}

	code, err := codeArtifacts(*dir, strings.TrimSuffix(*baseURL, "/"))
	if err != nil {
		return err
	}
	data, dataSchema, err := dataArtifact(*dir, strings.TrimSuffix(*baseURL, "/"))
	if err != nil {
		return err
	}

	m := release.Manifest{
		Schema:      release.ManifestSchema,
		CodeVersion: *codeVersion,
		DataVersion: *dataVersion,
		ReleasedAt:  eligible.UTC(),
		BuiltAt:     built,
		DataSchema:  dataSchema,
		Code:        code,
		Data:        data,
		Notes:       *notes,
	}

	// Validate here, where a mistake costs a failed build, rather than at every
	// client, where it costs a release nobody can install.
	if err := m.Validate(); err != nil {
		return fmt.Errorf("refusing to emit an invalid manifest: %w", err)
	}

	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}

	fmt.Fprintf(stdout, "manifest %s: code %s, data %s, %d platforms, eligible %s\n",
		*out, m.CodeVersion, m.DataVersion, len(m.Code), eligible.Format(time.DateOnly))
	return nil
}

// codeArtifacts finds the built binaries and derives their platform keys from
// their filenames.
func codeArtifacts(dir, baseURL string) (map[string]release.Artifact, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read artifact dir: %w", err)
	}

	code := map[string]release.Artifact{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, artifactPrefix) {
			continue
		}
		platform, err := platformFor(name)
		if err != nil {
			return nil, err
		}
		art, err := artifactFor(filepath.Join(dir, name), baseURL)
		if err != nil {
			return nil, err
		}
		code[platform] = art
	}
	if len(code) == 0 {
		return nil, fmt.Errorf("no artifacts named %s* in %s", artifactPrefix, dir)
	}
	return code, nil
}

// platformFor turns tavernator_darwin_arm64 into "darwin/arm64".
func platformFor(filename string) (string, error) {
	rest := strings.TrimSuffix(strings.TrimPrefix(filename, artifactPrefix), ".exe")
	goos, goarch, ok := strings.Cut(rest, "_")
	if !ok || goos == "" || goarch == "" {
		return "", fmt.Errorf("artifact %q is not named %s<goos>_<goarch>", filename, artifactPrefix)
	}
	return goos + "/" + goarch, nil
}

// dataArtifact hashes the word lists and reads back the schema they declare, so
// the manifest cannot claim a schema the file does not have.
func dataArtifact(dir, baseURL string) (release.Artifact, int, error) {
	path := filepath.Join(dir, "wordlists.json")

	lists, err := wordlist.ParseFile(path)
	if err != nil {
		return release.Artifact{}, 0, fmt.Errorf("word lists: %w", err)
	}
	art, err := artifactFor(path, baseURL)
	if err != nil {
		return release.Artifact{}, 0, err
	}
	return art, lists.Schema, nil
}

func artifactFor(path, baseURL string) (release.Artifact, error) {
	f, err := os.Open(path)
	if err != nil {
		return release.Artifact{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return release.Artifact{}, err
	}
	digest, err := verify.SHA256Reader(f)
	if err != nil {
		return release.Artifact{}, err
	}

	name := filepath.Base(path)
	return release.Artifact{
		Name: name,
		// Absolute, so a data-only release can point its code entries at the
		// binaries of an earlier release that is still hosted.
		URL:    baseURL + "/" + name,
		SHA256: digest,
		Size:   info.Size(),
	}, nil
}
