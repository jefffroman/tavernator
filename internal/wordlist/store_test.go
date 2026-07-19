package wordlist

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLists(t *testing.T, dir, name, version string, adjectives, nouns []string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	b, err := json.Marshal(Lists{
		Schema:     SchemaMin,
		Version:    version,
		Adjectives: adjectives,
		Nouns:      nouns,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadFirstPrefersTheInstalledFile(t *testing.T) {
	dir := t.TempDir()
	current := writeLists(t, dir, "wordlists.json", "2026.07.20.1", []string{"Moonlit"}, []string{"Kraken"})
	previous := writeLists(t, dir, "wordlists.prev.json", "2026.07.12.1", []string{"Rusty"}, []string{"Tankard"})

	store, used, rejected, err := LoadFirst(current, previous)
	if err != nil {
		t.Fatal(err)
	}
	if used != current {
		t.Errorf("used %q, want the installed file", used)
	}
	if len(rejected) != 0 {
		t.Errorf("rejected %v, want none", rejected)
	}
	if got := store.Load().Version; got != "2026.07.20.1" {
		t.Errorf("version = %q, want the installed one", got)
	}
}

// A bad data release must degrade to the last known-good vocabulary rather than
// all the way back to what shipped with the binary — and it must say why.
func TestLoadFirstFallsBackToThePreviousFile(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "wordlists.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	previous := writeLists(t, dir, "wordlists.prev.json", "2026.07.12.1", []string{"Rusty"}, []string{"Tankard"})

	store, used, rejected, err := LoadFirst(corrupt, previous)
	if err != nil {
		t.Fatal(err)
	}
	if used != previous {
		t.Errorf("used %q, want the retained previous file", used)
	}
	if len(rejected) != 1 {
		t.Errorf("rejected %d candidates, want 1 — the corrupt file should be reported", len(rejected))
	}
	if got := store.Load().Version; got != "2026.07.12.1" {
		t.Errorf("version = %q, want the previous one", got)
	}
}

// Word lists written for a newer binary are unparseable here. This is the state
// a client lands in if a code rollback happens but the data rollback does not,
// and it must still be able to serve.
func TestLoadFirstFallsBackWhenDataIsFromTheFuture(t *testing.T) {
	dir := t.TempDir()
	future := filepath.Join(dir, "wordlists.json")
	b, err := json.Marshal(Lists{
		Schema:     SchemaMax + 1,
		Version:    "2026.08.01.1",
		Adjectives: []string{"Quantum"},
		Nouns:      []string{"Flagon"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(future, b, 0o644); err != nil {
		t.Fatal(err)
	}
	previous := writeLists(t, dir, "wordlists.prev.json", "2026.07.12.1", []string{"Rusty"}, []string{"Tankard"})

	store, used, rejected, err := LoadFirst(future, previous)
	if err != nil {
		t.Fatal(err)
	}
	if used != previous {
		t.Errorf("used %q, want the previous file", used)
	}
	if len(rejected) != 1 || !strings.Contains(rejected[0].Error(), "schema") {
		t.Errorf("rejected = %v, want a schema complaint", rejected)
	}
	if got := store.Load().Version; got != "2026.07.12.1" {
		t.Errorf("version = %q, want the previous one", got)
	}
}

// Nothing on disk is the ordinary state of a fresh install, and must not be
// reported as a problem.
func TestLoadFirstUsesEmbeddedDefaultsWhenNothingIsInstalled(t *testing.T) {
	dir := t.TempDir()

	store, used, rejected, err := LoadFirst(
		filepath.Join(dir, "wordlists.json"),
		filepath.Join(dir, "wordlists.prev.json"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if used != "" {
		t.Errorf("used %q, want the embedded defaults", used)
	}
	if len(rejected) != 0 {
		t.Errorf("absent files were reported as problems: %v", rejected)
	}
	if store.Load().Combinations() == 0 {
		t.Error("embedded defaults produced no combinations")
	}
}

// The last resort must hold even when every file on disk is unusable.
func TestLoadFirstFallsBackToDefaultsWhenEverythingIsCorrupt(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"wordlists.json", "wordlists.prev.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("garbage"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	store, used, rejected, err := LoadFirst(
		filepath.Join(dir, "wordlists.json"),
		filepath.Join(dir, "wordlists.prev.json"),
	)
	if err != nil {
		t.Fatalf("LoadFirst() = %v; a client must still start with everything corrupt", err)
	}
	if used != "" {
		t.Errorf("used %q, want the embedded defaults", used)
	}
	if len(rejected) != 2 {
		t.Errorf("rejected %d candidates, want both reported", len(rejected))
	}
	if store.Load().Combinations() == 0 {
		t.Error("embedded defaults produced no combinations")
	}
}
