//go:build integration

package integration

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/probation"
	"github.com/jefffroman/tavernator/internal/wordlist"
)

// A word list release changes what the program says without restarting it.
//
// This is what the independent versioning is for: vocabulary moves on its own
// schedule, and a change to it costs no downtime and no risk. The pid is the
// evidence — an unchanged pid across a changed data version means the swap
// happened inside the running process.
func TestDataOnlyReleaseAppliesWithoutRestarting(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	installed := filepath.Join(h.install, "tavernator")
	h.build(v1, installed)

	// The new vocabulary shares no words with the old, so a generated name says
	// unambiguously which lists are live.
	h.publishDataOnly("2026.07.20.1", v1, "2026.07.20.1", &wordlist.Lists{
		Schema:     wordlist.SchemaMin,
		Adjectives: []string{"Spectral"},
		Nouns:      []string{"Alembic"},
	}, installed)

	h.start()
	before := h.waitForHealthy(15 * time.Second)

	h.triggerCheck()
	after := h.waitForDataVersion("2026.07.20.1", 30*time.Second)

	if after.PID != before.PID {
		t.Errorf("pid changed %d -> %d; a word list update must not restart the process",
			before.PID, after.PID)
	}
	if after.Code != v1 {
		t.Errorf("code version changed to %s; only the word lists should have moved", after.Code)
	}
	if got := h.name(); got != "The Spectral Alembic" {
		t.Errorf("generated %q, want a name from the newly installed lists", got)
	}
}

// Word lists installed as part of a code update must be rolled back with it.
// Leaving new data behind old code is how an installation ends up internally
// inconsistent — and in the worst case, unparseable.
func TestRollingBackCodeAlsoRollsBackData(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	h.build(v2, filepath.Join(h.install, "tavernator"))
	h.build(v1, filepath.Join(h.install, "tavernator.prev"))

	// The state an installation is in immediately after a code-plus-data update.
	h.writeWordLists("wordlists.json", "2026.07.19.1", []string{"Spectral"}, []string{"Alembic"})
	h.writeWordLists("wordlists.prev.json", "2026.07.12.1", []string{"Rusty"}, []string{"Tankard"})
	h.writeState(probation.State{
		Schema:            probation.Schema,
		Phase:             probation.Probation,
		FromVersion:       v1,
		ToVersion:         v2,
		Attempts:          2, // out of attempts, so the next start rolls back
		DataRolledForward: true,
	})

	h.start()

	got := h.waitForVersion(v1, 30*time.Second)
	if got.Code != v1 {
		t.Fatalf("running %s, want the restored %s", got.Code, v1)
	}
	if got.DataVersion != "2026.07.12.1" {
		t.Errorf("data version = %s, want the previous 2026.07.12.1 restored alongside the code",
			got.DataVersion)
	}
	if name := h.name(); !strings.Contains(name, "Rusty") && !strings.Contains(name, "Tankard") {
		t.Errorf("generated %q, want a name from the restored word lists", name)
	}
}

// A standalone word list update is not part of any code update, so a later code
// rollback must leave it alone.
func TestCodeRollbackLeavesStandaloneDataAlone(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	h.build(v2, filepath.Join(h.install, "tavernator"))
	h.build(v1, filepath.Join(h.install, "tavernator.prev"))

	h.writeWordLists("wordlists.json", "2026.07.20.1", []string{"Spectral"}, []string{"Alembic"})
	h.writeWordLists("wordlists.prev.json", "2026.07.12.1", []string{"Rusty"}, []string{"Tankard"})
	h.writeState(probation.State{
		Schema:      probation.Schema,
		Phase:       probation.Probation,
		FromVersion: v1,
		ToVersion:   v2,
		Attempts:    2,
		// The word lists arrived on their own, so they are not this update's to
		// take back.
		DataRolledForward: false,
	})

	h.start()

	got := h.waitForVersion(v1, 30*time.Second)
	if got.DataVersion != "2026.07.20.1" {
		t.Errorf("data version = %s; a code rollback reverted word lists it did not install",
			got.DataVersion)
	}
}
