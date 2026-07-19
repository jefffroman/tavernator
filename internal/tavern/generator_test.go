package tavern

import (
	"math/rand/v2"
	"strings"
	"sync"
	"testing"

	"github.com/jefffroman/tavernator/internal/wordlist"
)

func testStore(t *testing.T, adjectives, nouns []string) *wordlist.Store {
	t.Helper()
	l := &wordlist.Lists{
		Schema:     wordlist.SchemaMin,
		Version:    "2026.01.01.1",
		Adjectives: adjectives,
		Nouns:      nouns,
	}
	if err := l.Validate(); err != nil {
		t.Fatalf("test lists invalid: %v", err)
	}
	return wordlist.NewStore(l)
}

func TestNameUsesBothLists(t *testing.T) {
	g := New(testStore(t, []string{"Rusty"}, []string{"Tankard"}), rand.NewPCG(1, 2))
	if got, want := g.Name(), "The Rusty Tankard"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}

func TestNameIsDeterministicForASeed(t *testing.T) {
	adjectives := []string{"Rusty", "Purple", "Gilded", "Drunken"}
	nouns := []string{"Tankard", "Dragon", "Griffin", "Anchor"}

	draw := func() []string {
		g := New(testStore(t, adjectives, nouns), rand.NewPCG(42, 99))
		out := make([]string, 10)
		for i := range out {
			out[i] = g.Name()
		}
		return out
	}

	first, second := draw(), draw()
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("draw %d differs across identical seeds: %q vs %q", i, first[i], second[i])
		}
	}
}

func TestNameDrawsFromTheWholeTable(t *testing.T) {
	adjectives := []string{"Rusty", "Purple", "Gilded"}
	nouns := []string{"Tankard", "Dragon", "Griffin"}
	g := New(testStore(t, adjectives, nouns), rand.NewPCG(7, 7))

	seen := map[string]bool{}
	for range 500 {
		seen[g.Name()] = true
	}
	if want := len(adjectives) * len(nouns); len(seen) != want {
		t.Errorf("saw %d distinct names over 500 draws, want all %d combinations", len(seen), want)
	}
}

// A hot data reload must be visible to the very next call, with no restart and
// no coordination. This is the behaviour Phase 8 depends on.
func TestNameReflectsSwappedLists(t *testing.T) {
	store := testStore(t, []string{"Rusty"}, []string{"Tankard"})
	g := New(store, rand.NewPCG(1, 2))

	if got, want := g.Name(), "The Rusty Tankard"; got != want {
		t.Fatalf("before swap: Name() = %q, want %q", got, want)
	}

	store.Swap(&wordlist.Lists{
		Schema:     wordlist.SchemaMin,
		Version:    "2026.02.02.1",
		Adjectives: []string{"Moonlit"},
		Nouns:      []string{"Kraken"},
	})

	if got, want := g.Name(), "The Moonlit Kraken"; got != want {
		t.Errorf("after swap: Name() = %q, want %q", got, want)
	}
}

// Run with -race: the server calls Name from many goroutines while the updater
// may Swap underneath it.
func TestNameIsSafeUnderConcurrentSwap(t *testing.T) {
	store := testStore(t, []string{"Rusty", "Purple"}, []string{"Tankard", "Dragon"})
	g := New(store, rand.NewPCG(3, 4))

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if !strings.HasPrefix(g.Name(), "The ") {
					t.Error("generated name missing expected prefix")
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 100 {
			store.Swap(&wordlist.Lists{
				Schema:     wordlist.SchemaMin,
				Version:    "2026.03.03.1",
				Adjectives: []string{"Swapped"},
				Nouns:      []string{"Cask", "Flagon"},
			})
			_ = i
		}
	}()
	wg.Wait()
}
