// Package tavern generates fantasy tavern names by pairing a word from the
// adjective table with one from the noun table: "The Rusty Tankard".
package tavern

import (
	"math/rand/v2"
	"sync"

	"github.com/jefffroman/tavernator/internal/wordlist"
)

// Generator produces tavern names from the word lists currently held in a Store.
//
// It reads the Store on every call rather than caching the lists, so a data
// hot-reload takes effect on the very next name with no coordination.
type Generator struct {
	store *wordlist.Store

	// math/rand/v2's *Rand is not safe for concurrent use, and the HTTP server
	// calls Name from many goroutines. The critical section is two integer
	// draws, so a mutex is cheaper than the alternatives and keeps the sequence
	// reproducible for a given seed — which is what makes the tests meaningful.
	mu  sync.Mutex
	rnd *rand.Rand
}

// New returns a Generator drawing from store.
//
// A nil src seeds randomly, which is what production wants. Tests pass an
// explicit source (rand.NewPCG) to get a deterministic sequence.
func New(store *wordlist.Store, src rand.Source) *Generator {
	if src == nil {
		src = rand.NewPCG(rand.Uint64(), rand.Uint64())
	}
	return &Generator{store: store, rnd: rand.New(src)}
}

// Name returns one tavern name.
func (g *Generator) Name() string {
	// Take the lists once. Holding the pointer for the whole call means a
	// concurrent Swap cannot invalidate the indices drawn below.
	l := g.store.Load()

	g.mu.Lock()
	adj := l.Adjectives[g.rnd.IntN(len(l.Adjectives))]
	noun := l.Nouns[g.rnd.IntN(len(l.Nouns))]
	g.mu.Unlock()

	return "The " + adj + " " + noun
}
