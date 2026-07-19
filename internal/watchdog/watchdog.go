// Package watchdog reverts an update whose successor never came up.
//
// It exists for one hole that nothing else can cover. The pre-flight self-check
// catches binaries that cannot run at all, and the durable attempt counter
// recovers when a bad version starts, records an attempt, and then dies. But a
// version that dies *before* recording anything — a panic in init, a kernel
// that refuses the image, a missing library — leaves no running process to
// notice and no counter to trip. Something outside that process has to be
// watching.
//
// So the previous, known-good binary is spawned as a detached watchdog just
// before the swap, and it waits to see whether the new version reports itself
// healthy. If it never does, the watchdog puts the old version back.
//
// It watches the state file rather than probing over HTTP, and that is
// deliberate. A probing watchdog decides a version is unhealthy whenever it
// cannot reach it — which also happens on a firewall prompt, a machine bound to
// an unexpected interface, or a laptop that slept. Reverting a *healthy* version
// is worse than recovering slowly: it is silent, and it recurs on every update.
// Watching state removes that failure mode entirely, because the only thing that
// clears probation is the new version deciding for itself that it is well.
package watchdog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jefffroman/tavernator/internal/clock"
	"github.com/jefffroman/tavernator/internal/install"
	"github.com/jefffroman/tavernator/internal/lockfile"
	"github.com/jefffroman/tavernator/internal/probation"
)

// DefaultPollInterval is how often the state file is re-read.
const DefaultPollInterval = time.Second

// Config describes one watch.
type Config struct {
	// InstallDir and ExeName locate the installation. They are passed in rather
	// than derived, because the watchdog is running as the *backup* binary and
	// its own path says nothing about what the current one is called.
	InstallDir string
	ExeName    string

	// Expect is the version on trial. The watch is only ever about this one.
	Expect string

	// Deadline is how long to wait before concluding it never arrived. It must
	// comfortably exceed the in-process prober's own window, so the watchdog
	// only ever fires when the process never got far enough to decide for
	// itself.
	Deadline time.Duration

	// AppArgs are the arguments to restart the restored binary with.
	AppArgs []string

	// Start launches the restored binary. Injectable so a test can observe the
	// decision without spawning a process.
	Start func(binary string, args []string) error

	Clock        clock.Clock
	Log          *slog.Logger
	PollInterval time.Duration
}

// Outcome reports how the watch ended.
type Outcome string

const (
	// Promoted: the new version reported itself healthy. Nothing to do.
	Promoted Outcome = "promoted"
	// Superseded: the state file no longer describes the version being watched,
	// so something else has already resolved it.
	Superseded Outcome = "superseded"
	// Reverted: the deadline passed and the previous version was restored.
	Reverted Outcome = "reverted"
	// Abandoned: the watch could not proceed — the lock was held, or the state
	// could not be read.
	Abandoned Outcome = "abandoned"
)

// Run watches until the version on trial resolves, or the deadline passes.
func Run(ctx context.Context, cfg Config) (Outcome, error) {
	if cfg.Clock == nil {
		cfg.Clock = clock.Real{}
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultPollInterval
	}

	paths := install.PathsFor(cfg.InstallDir, cfg.ExeName)
	deadline := cfg.Clock.Now().Add(cfg.Deadline)

	cfg.Log.Info("watchdog started",
		"expect", cfg.Expect, "deadline", cfg.Deadline, "install_dir", cfg.InstallDir)

	for {
		store, err := probation.Open(paths.State)
		if err != nil {
			// Cannot read the state, so cannot tell healthy from dead. Reverting
			// on a guess would be worse than doing nothing.
			cfg.Log.Error("watchdog cannot read probation state; standing down", "error", err)
			return Abandoned, err
		}

		switch st := store.State(); {
		case st.Phase == probation.Idle && store.Blacklist()[cfg.Expect] > 0:
			// Idle *and* blacklisted: the in-process prober already decided this
			// version was bad and reverted it. Nothing left to do, and saying
			// "promoted" here would be a lie in the logs.
			cfg.Log.Info("watchdog standing down: version was already reverted", "version", cfg.Expect)
			return Superseded, nil

		case st.Phase == probation.Idle:
			// Probation cleared without a blacklisting, which is what promotion
			// looks like from outside the process.
			cfg.Log.Info("watchdog standing down: version promoted itself", "version", cfg.Expect)
			return Promoted, nil

		case st.ToVersion != cfg.Expect:
			// A different update is in flight, or a revert already happened.
			// Either way this watch is stale.
			cfg.Log.Info("watchdog standing down: no longer the version in question",
				"expect", cfg.Expect, "state_version", st.ToVersion)
			return Superseded, nil
		}

		if !cfg.Clock.Now().Before(deadline) {
			return revert(paths, cfg)
		}
		if err := cfg.Clock.Sleep(ctx, cfg.PollInterval); err != nil {
			// Cancelled. Leaving the state untouched means the version stays on
			// probation and gets another attempt at next start.
			return Abandoned, nil
		}
	}
}

// revert restores the previous version and starts it.
func revert(paths install.Paths, cfg Config) (Outcome, error) {
	cfg.Log.Error("watchdog reverting: version never reported itself healthy",
		"version", cfg.Expect, "waited", cfg.Deadline)

	// Take the update lock so this cannot race a process that is midway through
	// its own swap.
	lock, err := lockfile.Acquire(paths.Lock)
	if errors.Is(err, lockfile.ErrLocked) {
		// Someone else is actively working on this installation. Stand down
		// rather than fight them; the attempt counter still provides eventual
		// recovery.
		cfg.Log.Warn("watchdog standing down: another process holds the update lock")
		return Abandoned, nil
	}
	if err != nil {
		return Abandoned, err
	}
	defer func() { _ = lock.Release() }()

	store, err := probation.Open(paths.State)
	if err != nil {
		return Abandoned, err
	}
	st := store.State()

	// Re-check under the lock. The version may have promoted itself in the
	// moment between the last poll and acquiring the lock, and reverting a
	// healthy version is the one outcome this design refuses to risk.
	if st.Phase == probation.Idle || st.ToVersion != cfg.Expect {
		cfg.Log.Info("watchdog standing down: resolved while acquiring the lock")
		return Superseded, nil
	}

	inst := install.New(paths, nil)
	if st.DataRolledForward {
		if err := inst.RollbackData(); err != nil {
			cfg.Log.Error("watchdog could not roll back word lists", "error", err)
		}
	}
	if err := inst.RollbackCode(); err != nil {
		return Abandoned, fmt.Errorf("watchdog could not restore the previous binary: %w", err)
	}

	// Fail clears the probation as well as blacklisting, so the restored version
	// is not itself put on trial — a rollback that went on probation would fail
	// to prove itself and revert again, forever.
	if err := store.Fail(cfg.Expect, "never reported itself healthy"); err != nil {
		cfg.Log.Error("watchdog could not record the failure", "error", err)
	}

	if cfg.Start == nil {
		cfg.Log.Warn("watchdog restored the previous version but cannot start it")
		return Reverted, nil
	}
	if err := cfg.Start(paths.Current, cfg.AppArgs); err != nil {
		return Reverted, fmt.Errorf("watchdog could not start the restored version: %w", err)
	}

	cfg.Log.Info("watchdog reverted and restarted the previous version", "version", st.FromVersion)
	return Reverted, nil
}
