package watchdog

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/clock"
	"github.com/jefffroman/tavernator/internal/install"
	"github.com/jefffroman/tavernator/internal/lockfile"
	"github.com/jefffroman/tavernator/internal/probation"
)

const (
	oldVersion = "2026.07.18.1"
	newVersion = "2026.07.19.1"
)

type fixture struct {
	dir     string
	paths   install.Paths
	store   *probation.Store
	started []string
}

// newFixture lays out an installation mid-update: the new binary in place, the
// previous one retained, and probation recorded.
func newFixture(t *testing.T) *fixture {
	t.Helper()

	dir := t.TempDir()
	paths := install.PathsFor(dir, "tavernator")

	writeFile(t, paths.Current, "new binary")
	writeFile(t, paths.Backup, "old binary")

	store, err := probation.Open(paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Begin(oldVersion, newVersion, false); err != nil {
		t.Fatal(err)
	}

	return &fixture{dir: dir, paths: paths, store: store}
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (f *fixture) config(deadline time.Duration) Config {
	return Config{
		InstallDir:   f.dir,
		ExeName:      "tavernator",
		Expect:       newVersion,
		Deadline:     deadline,
		AppArgs:      []string{"--config", "/etc/tavernator.json"},
		PollInterval: time.Millisecond,
		Clock:        clock.Real{},
		Start: func(binary string, args []string) error {
			f.started = append(f.started, binary)
			return nil
		},
	}
}

// The case nothing else can cover: the successor never reported anything, so
// the previous version goes back and is started.
func TestRevertsWhenTheVersionNeverReportsHealthy(t *testing.T) {
	f := newFixture(t)

	outcome, err := Run(context.Background(), f.config(10*time.Millisecond))
	if err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}
	if outcome != Reverted {
		t.Fatalf("outcome = %q, want %q", outcome, Reverted)
	}

	if got := readFile(t, f.paths.Current); got != "old binary" {
		t.Errorf("installed binary is %q, want the previous one restored", got)
	}
	if len(f.started) != 1 || f.started[0] != f.paths.Current {
		t.Errorf("started %v, want the restored binary started once", f.started)
	}

	// Reopen: the watchdog is a separate process, so only what reached disk
	// counts.
	store, err := probation.Open(f.paths.State)
	if err != nil {
		t.Fatal(err)
	}
	st := store.State()
	if st.Phase != probation.Idle {
		t.Errorf("Phase = %q, want %q — a restored version must not itself be on trial",
			st.Phase, probation.Idle)
	}
	if store.Blacklist()[newVersion] < 1 {
		t.Errorf("%s was not blacklisted; it would be reinstalled on the next poll", newVersion)
	}
}

// A version that promotes itself must be left entirely alone. This is the
// failure mode a probing watchdog would have: reverting something healthy
// because it could not be reached.
func TestStandsDownWhenTheVersionPromotesItself(t *testing.T) {
	f := newFixture(t)
	if err := f.store.Promote(); err != nil {
		t.Fatal(err)
	}

	outcome, err := Run(context.Background(), f.config(time.Minute))
	if err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}
	if outcome != Promoted {
		t.Fatalf("outcome = %q, want %q", outcome, Promoted)
	}
	if got := readFile(t, f.paths.Current); got != "new binary" {
		t.Errorf("installed binary is %q; a healthy version was reverted", got)
	}
	if len(f.started) != 0 {
		t.Errorf("started %v, want nothing started", f.started)
	}
}

// The in-process prober may have already reverted, and a second revert would
// undo a perfectly good installation.
func TestStandsDownWhenAnotherVersionIsInPlay(t *testing.T) {
	f := newFixture(t)
	if err := f.store.Begin(newVersion, "2026.07.20.1", false); err != nil {
		t.Fatal(err)
	}

	outcome, err := Run(context.Background(), f.config(time.Minute))
	if err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}
	if outcome != Superseded {
		t.Fatalf("outcome = %q, want %q", outcome, Superseded)
	}
	if len(f.started) != 0 {
		t.Errorf("started %v, want nothing started", f.started)
	}
}

// It waits: a version that takes its time must not be cut short.
func TestWaitsForTheDeadlineBeforeReverting(t *testing.T) {
	f := newFixture(t)

	cfg := f.config(150 * time.Millisecond)
	cfg.PollInterval = 10 * time.Millisecond

	// Promote partway through the wait, as a slow-but-healthy version would.
	go func() {
		time.Sleep(40 * time.Millisecond)
		_ = f.store.Promote()
	}()

	outcome, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}
	if outcome != Promoted {
		t.Errorf("outcome = %q, want %q: a slow but healthy version was reverted", outcome, Promoted)
	}
	if got := readFile(t, f.paths.Current); got != "new binary" {
		t.Errorf("installed binary is %q; a healthy version was reverted", got)
	}
}

// Word lists installed with the code are taken back with it.
func TestRevertsDataWhenItWasRolledForward(t *testing.T) {
	f := newFixture(t)
	writeFile(t, f.paths.Data, "new lists")
	writeFile(t, f.paths.DataBackup, "old lists")
	if err := f.store.Begin(oldVersion, newVersion, true); err != nil {
		t.Fatal(err)
	}

	if _, err := Run(context.Background(), f.config(10*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, f.paths.Data); got != "old lists" {
		t.Errorf("word lists are %q, want the previous ones restored alongside the code", got)
	}
}

// Word lists that arrived on their own are not this update's to take back.
func TestLeavesStandaloneDataAlone(t *testing.T) {
	f := newFixture(t)
	writeFile(t, f.paths.Data, "standalone lists")
	writeFile(t, f.paths.DataBackup, "older lists")
	// Begin already recorded dataRolledForward = false.

	if _, err := Run(context.Background(), f.config(10*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, f.paths.Data); got != "standalone lists" {
		t.Errorf("word lists are %q; the watchdog reverted lists it did not install", got)
	}
}

// Cancellation must leave the state untouched, so the version keeps its trial
// and gets another attempt at next start.
func TestCancellationLeavesStateAlone(t *testing.T) {
	f := newFixture(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cfg := f.config(time.Minute)
	outcome, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}
	if outcome != Abandoned {
		t.Errorf("outcome = %q, want %q", outcome, Abandoned)
	}
	if got := readFile(t, f.paths.Current); got != "new binary" {
		t.Errorf("installed binary is %q; a cancelled watch reverted anyway", got)
	}
}

// Another process actively updating owns the installation; the watchdog must
// not fight it. Eventual recovery still comes from the attempt counter.
func TestStandsDownWhenTheUpdateLockIsHeld(t *testing.T) {
	f := newFixture(t)

	held, err := lockPath(f.paths.Lock)
	if err != nil {
		t.Fatal(err)
	}
	defer held()

	outcome, err := Run(context.Background(), f.config(10*time.Millisecond))
	if err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}
	if outcome != Abandoned {
		t.Errorf("outcome = %q, want %q", outcome, Abandoned)
	}
	if got := readFile(t, f.paths.Current); got != "new binary" {
		t.Errorf("installed binary is %q; the watchdog reverted while another process held the lock", got)
	}
}

// An installation with no probation recorded has nothing on trial, so the
// watchdog must do nothing rather than revert on a guess.
func TestStandsDownWhenNothingIsOnTrial(t *testing.T) {
	cfg := Config{
		InstallDir:   filepath.Join(t.TempDir(), "does-not-exist"),
		ExeName:      "tavernator",
		Expect:       newVersion,
		Deadline:     time.Millisecond,
		PollInterval: time.Millisecond,
		Start: func(string, []string) error {
			t.Error("started a binary for an installation with nothing on trial")
			return nil
		},
	}
	outcome, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}
	if outcome == Reverted {
		t.Errorf("outcome = %q; the watchdog reverted an installation with no probation recorded", outcome)
	}
}

// After the in-process prober reverts, the watchdog must recognise that and not
// report it as a promotion — the difference matters in the logs when diagnosing
// why a client is on an older version.
func TestRecognisesAnAlreadyRevertedVersion(t *testing.T) {
	f := newFixture(t)
	if err := f.store.Fail(newVersion, "failed its health probe"); err != nil {
		t.Fatal(err)
	}

	outcome, err := Run(context.Background(), f.config(time.Minute))
	if err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}
	if outcome != Superseded {
		t.Errorf("outcome = %q, want %q for a version the prober already reverted", outcome, Superseded)
	}
	if len(f.started) != 0 {
		t.Errorf("started %v, want nothing started", f.started)
	}
}

// lockPath takes the update lock and returns a function that releases it.
func lockPath(path string) (func(), error) {
	l, err := lockfile.Acquire(path)
	if err != nil {
		return nil, err
	}
	return func() { _ = l.Release() }, nil
}
