package probation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestMissingStateIsIdle(t *testing.T) {
	s, _ := openTemp(t)
	if got := s.State().Phase; got != Idle {
		t.Errorf("Phase = %q, want %q", got, Idle)
	}
}

// A corrupt state file must not stop the program starting. It costs one missed
// rollback; refusing to start costs the client entirely, with no way to fix it
// remotely.
func TestCorruptStateFallsBackToIdle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open() = %v, want nil for a corrupt state file", err)
	}
	if got := s.State().Phase; got != Idle {
		t.Errorf("Phase = %q, want %q", got, Idle)
	}
}

func TestBeginRecordsThePendingUpdate(t *testing.T) {
	s, path := openTemp(t)

	if err := s.Begin("2026.07.18.1", "2026.07.19.1", true); err != nil {
		t.Fatal(err)
	}

	// It must be on disk, not just in memory: the process that reads it next is
	// a different one.
	var onDisk State
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk.Phase != Pending {
		t.Errorf("Phase = %q, want %q", onDisk.Phase, Pending)
	}
	if onDisk.ToVersion != "2026.07.19.1" || onDisk.FromVersion != "2026.07.18.1" {
		t.Errorf("recorded %s -> %s, want 2026.07.18.1 -> 2026.07.19.1", onDisk.FromVersion, onDisk.ToVersion)
	}
	if !onDisk.DataRolledForward {
		t.Error("DataRolledForward = false; a revert would leave new word lists with old code")
	}
}

// The attempt counter is what lets a version that panics on startup be rolled
// back later, with no live process to notice at the time.
func TestRecordAttemptAccumulates(t *testing.T) {
	s, path := openTemp(t)
	if err := s.Begin("2026.07.18.1", "2026.07.19.1", false); err != nil {
		t.Fatal(err)
	}

	for want := 1; want <= 3; want++ {
		got, err := s.RecordAttempt()
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("RecordAttempt() = %d, want %d", got, want)
		}
	}

	// And it survives a reopen, which is the only way it is ever read.
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.State().Attempts; got != 3 {
		t.Errorf("after reopen Attempts = %d, want 3", got)
	}
	if got := reopened.State().Phase; got != Probation {
		t.Errorf("Phase = %q, want %q", got, Probation)
	}
}

func TestOnProbationRequiresAMatchingVersion(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.Begin("2026.07.18.1", "2026.07.19.1", false); err != nil {
		t.Fatal(err)
	}
	st := s.State()

	if !st.OnProbation("2026.07.19.1") {
		t.Error("the version being installed is not recognised as on probation")
	}
	// A different version running while state says probation means a revert
	// already happened and this is the restored binary — not a candidate.
	if st.OnProbation("2026.07.18.1") {
		t.Error("the restored version was treated as being on probation")
	}
	if !st.IsRevertResult("2026.07.18.1") {
		t.Error("the restored version was not recognised as the result of a revert")
	}
}

func TestPromoteClearsProbation(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.Begin("2026.07.18.1", "2026.07.19.1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordAttempt(); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote(); err != nil {
		t.Fatal(err)
	}

	st := s.State()
	if st.Phase != Idle {
		t.Errorf("Phase = %q, want %q", st.Phase, Idle)
	}
	if st.OnProbation("2026.07.19.1") {
		t.Error("still on probation after promotion")
	}
	if len(st.FailedVersions) != 0 {
		t.Error("promotion blacklisted something")
	}
}

// Failing must both blacklist the version and clear the probation. Leaving
// probation set would put the *restored* binary on trial, and its failing to
// prove itself would revert again, forever.
func TestFailBlacklistsAndClears(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.Begin("2026.07.18.1", "2026.07.19.1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordAttempt(); err != nil {
		t.Fatal(err)
	}
	if err := s.Fail("2026.07.19.1", "failed its health probe"); err != nil {
		t.Fatal(err)
	}

	st := s.State()
	if st.Phase != Idle {
		t.Errorf("Phase = %q, want %q — a rollback must not itself be on probation", st.Phase, Idle)
	}
	if st.OnProbation("2026.07.18.1") {
		t.Error("the restored version was left on probation")
	}
	if got := s.Blacklist()["2026.07.19.1"]; got < 1 {
		t.Errorf("blacklist records %d attempts for the failed version, want at least 1", got)
	}
	if st.LastRollback == nil || st.LastRollback.Reason == "" {
		t.Error("no rollback reason recorded; /health could not explain the older version")
	}
}

// A version that dies before recording a start of its own — the watchdog's
// case — still has to reach the blacklist threshold, or it is reinstalled and
// reverted forever.
func TestFailAdvancesEvenWhenTheVersionNeverStarted(t *testing.T) {
	s, _ := openTemp(t)

	const maxAttempts = 2
	for round := 1; round <= maxAttempts; round++ {
		// Begin leaves Attempts at zero: the successor never ran our code, so
		// nothing incremented it.
		if err := s.Begin("2026.07.18.1", "2026.07.19.1", false); err != nil {
			t.Fatal(err)
		}
		if err := s.Fail("2026.07.19.1", "never reported itself healthy"); err != nil {
			t.Fatal(err)
		}
		if got := s.Blacklist()["2026.07.19.1"]; got != round {
			t.Fatalf("after %d failures the blacklist records %d attempts, want %d", round, got, round)
		}
	}

	if got := s.Blacklist()["2026.07.19.1"]; got < maxAttempts {
		t.Errorf("blacklist records %d attempts after %d failures; the version would be retried forever",
			got, maxAttempts)
	}
}

// The blacklist is what stops a broken release being reinstalled on every poll.
func TestBlacklistSurvivesReopen(t *testing.T) {
	s, path := openTemp(t)
	if err := s.Begin("2026.07.18.1", "2026.07.19.1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordAttempt(); err != nil {
		t.Fatal(err)
	}
	if err := s.Fail("2026.07.19.1", "boom"); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Blacklist()["2026.07.19.1"]; got < 1 {
		t.Errorf("blacklist lost across reopen: %d attempts", got)
	}
}

func TestClearProbationDoesNotBlacklist(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.Begin("2026.07.18.1", "2026.07.19.1", false); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearProbation(); err != nil {
		t.Fatal(err)
	}

	if got := s.State().Phase; got != Idle {
		t.Errorf("Phase = %q, want %q", got, Idle)
	}
	if len(s.Blacklist()) != 0 {
		t.Error("ClearProbation blacklisted a version; it should only drop the trial")
	}
}
