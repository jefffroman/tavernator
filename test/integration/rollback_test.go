//go:build integration

package integration

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/probation"
)

// The headline recovery property: a version that will not stay up is rolled
// back automatically, by the client, with nobody touching the machine.
//
// The scenario is set up rather than provoked. Reaching it for real means
// shipping a binary that starts, records an attempt, and then dies — which is
// precisely the case Phase 9's watchdog exists for. What matters here is that
// the *recovery* works: a client that finds itself repeatedly failing restores
// the previous version and hands over to it.
func TestRepeatedFailureToStartRollsBack(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	// v2 is installed and v1 is the retained previous version, exactly as they
	// would be immediately after an update.
	h.build(v2, filepath.Join(h.install, "tavernator"))
	h.build(v1, filepath.Join(h.install, "tavernator.prev"))

	// v2 has already used up its attempts.
	h.writeState(probation.State{
		Schema:      probation.Schema,
		Phase:       probation.Probation,
		FromVersion: v1,
		ToVersion:   v2,
		Attempts:    2, // equal to max_update_attempts in the harness config
	})

	h.start()

	// The next start pushes it past the limit, so it restores v1 and becomes it.
	got := h.waitForVersion(v1, 30*time.Second)
	if got.Code != v1 {
		t.Fatalf("running %s, want the restored %s", got.Code, v1)
	}

	st := h.readState()
	if st.Phase != probation.Idle {
		t.Errorf("Phase = %q, want %q — a rollback must not itself be on probation, "+
			"or the restored version would revert again forever", st.Phase, probation.Idle)
	}
	if st.FailedVersions[v2].Attempts < 1 {
		t.Errorf("%s was not blacklisted; it would be reinstalled on the next poll", v2)
	}
	if st.LastRollback == nil {
		t.Error("no rollback recorded; /health could not explain the older version")
	}
}

// Once rolled back, the failed version must not be reinstalled — otherwise the
// client oscillates between the two forever.
func TestBlacklistedVersionIsNotReinstalled(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	h.build(v1, filepath.Join(h.install, "tavernator"))
	h.publish(v2, "2026.07.12.1", h.build(v2, filepath.Join(h.dir, "v2", "tavernator")), nil)

	// v2 has already been tried and failed the maximum number of times.
	h.writeState(probation.State{
		Schema: probation.Schema,
		Phase:  probation.Idle,
		FailedVersions: map[string]probation.Failure{
			v2: {Attempts: 2, LastError: "failed its health probe"},
		},
	})

	h.start()
	decision := h.triggerCheck()

	// Give it every chance to do the wrong thing.
	time.Sleep(2 * time.Second)

	got := h.waitForHealthy(5 * time.Second)
	if got.Code != v1 {
		t.Fatalf("reinstalled the blacklisted %s; it should have stayed on %s", got.Code, v1)
	}
	if decision == "" {
		t.Error("no decision reported for the skipped release")
	}
	if got.Probation == nil || got.Probation.FailedVersions[v2].Attempts == 0 {
		t.Error("health does not report the blacklisted version")
	}
}

// A healthy version proves itself and is promoted, leaving no probation behind.
// Without this the client would roll back a perfectly good release.
func TestHealthyVersionIsPromoted(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	h.build(v2, filepath.Join(h.install, "tavernator"))
	h.build(v1, filepath.Join(h.install, "tavernator.prev"))

	h.writeState(probation.State{
		Schema:      probation.Schema,
		Phase:       probation.Probation,
		FromVersion: v1,
		ToVersion:   v2,
		Attempts:    0,
	})

	h.start()

	got := h.waitForVersion(v2, 30*time.Second)
	if got.Code != v2 {
		t.Fatalf("running %s, want %s to have been kept", got.Code, v2)
	}

	// Promotion is asynchronous: wait for the state to settle rather than
	// guessing how long the probe takes.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if h.readState().Phase == probation.Idle {
			break
		}
		time.Sleep(pollInterval)
	}

	st := h.readState()
	if st.Phase != probation.Idle {
		t.Errorf("Phase = %q, want %q: a healthy version was never promoted", st.Phase, probation.Idle)
	}
	if len(st.FailedVersions) != 0 {
		t.Errorf("a healthy version was blacklisted: %v", st.FailedVersions)
	}
	if h.readState().ToVersion != "" {
		t.Error("probation still names a version after promotion")
	}
}
