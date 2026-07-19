package updater

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jefffroman/tavernator/internal/lockfile"
	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/wordlist"
)

// ErrApplyUnavailable means this process cannot install updates — no installer
// was configured, typically because the install directory is not writable.
var ErrApplyUnavailable = errors.New("updater: applying updates is not available")

// Restarter replaces the running process with a newly installed binary.
//
// Implemented outside this package because a correct restart has to drain the
// HTTP server and, on POSIX, hand off its listening socket — both of which
// belong to whoever owns the server, not to the updater.
type Restarter interface {
	// Restart does not return on success.
	Restart(ctx context.Context, binaryPath string) error
}

// Apply carries out a plan.
//
// The ordering below is the whole point of this function, and each step is
// placed where it is for a reason:
//
//  1. take the lock, so two processes cannot race on the swap
//  2. download and verify the digest before anything touches the install
//  3. run the staged binary's self-check while the working version is still
//     the installed one
//  4. stage the data artifact, still without committing anything
//  5. commit the code, then the data — code first so a failure there leaves the
//     data untouched
//  6. release the lock *before* restarting
//  7. restart
//
// Step 6 is not cosmetic. On POSIX a flock survives execve, so a process that
// restarts while holding the lock hands the new image a lock it does not know
// it holds, and the next update deadlocks. That surfaces only on the second
// update.
func (u *Updater) Apply(ctx context.Context, plan Plan) error {
	if !plan.Any() {
		return nil
	}
	if u.installer == nil {
		return ErrApplyUnavailable
	}

	// In-process single-flight. The lock file guards against *other* processes;
	// this guards against the poll loop and an operator-triggered check landing
	// on the same release at once, which would otherwise have them racing to
	// stage and swap the same files.
	if !u.applying.CompareAndSwap(false, true) {
		u.log.Info("update already in progress")
		return nil
	}
	defer u.applying.Store(false)

	lock, err := lockfile.Acquire(u.installer.Paths().Lock)
	if errors.Is(err, lockfile.ErrLocked) {
		// Another process is already on it. Not an error: come back next poll.
		u.log.Info("update already in progress in another process")
		return nil
	}
	if err != nil {
		return err
	}

	released := false
	releaseLock := func() {
		if !released {
			released = true
			if err := lock.Release(); err != nil {
				u.log.Warn("releasing update lock", "error", err)
			}
		}
	}
	defer releaseLock()

	if plan.Code {
		err = u.applyCode(ctx, plan, releaseLock)
	} else {
		err = u.applyData(ctx, plan)
	}
	if err != nil {
		u.record(func(s *Status) { s.LastUpdateError = err.Error() })
		return err
	}
	u.record(func(s *Status) { s.LastUpdateError = "" })
	return nil
}

func (u *Updater) applyCode(ctx context.Context, plan Plan, releaseLock func()) error {
	inst := u.installer
	runningCode, _ := u.versions()

	staged, err := u.stage(ctx, plan.CodeArtifact, 0o755)
	if err != nil {
		return err
	}
	defer func() { _ = inst.Discard(staged) }()

	// Pre-flight the new binary while the old one is still installed. Anything
	// that makes it fail on startup is caught here, where the cost is a rejected
	// update rather than a client that no longer runs.
	sc, err := inst.SelfCheck(ctx, staged, plan.CodeVersion.String())
	if err != nil {
		return err
	}

	// Stage the data too, but do not commit it yet: if anything below fails,
	// nothing has been swapped.
	var stagedData string
	if plan.Data {
		// The incoming binary must actually be able to read the incoming word
		// lists. It reports its supported range in the self-check, so this is
		// checked before either is committed rather than discovered at startup.
		if ds := plan.Manifest.DataSchema; ds < sc.DataSchemaMin || ds > sc.DataSchemaMax {
			return fmt.Errorf("word list schema %d is outside the incoming binary's supported range %d-%d",
				ds, sc.DataSchemaMin, sc.DataSchemaMax)
		}
		if stagedData, err = u.stage(ctx, plan.DataArtifact, 0o644); err != nil {
			return err
		}
		defer func() { _ = inst.Discard(stagedData) }()
	}

	if err := inst.CommitCode(staged); err != nil {
		return err
	}
	if plan.Data {
		if err := inst.CommitData(stagedData); err != nil {
			// Undo the code swap so the installation stays internally
			// consistent: old binary, old data.
			if rb := inst.RollbackCode(); rb != nil {
				return fmt.Errorf("install word lists: %w (rolling back the binary also failed: %v)", err, rb)
			}
			return fmt.Errorf("install word lists: %w", err)
		}
	}

	// Record the attempt before restarting. Everything after this point can go
	// wrong in ways this process will not survive to observe — a crash between
	// the renames, a successor that panics in init — and this file is the only
	// thing that will still be true afterwards.
	if u.probation != nil {
		if err := u.probation.Begin(runningCode.String(), plan.CodeVersion.String(), plan.Data); err != nil {
			// Rather than restart into a version nothing is watching, put the
			// old one back. An unmonitored update is how fleets get bricked.
			if rb := inst.RollbackCode(); rb != nil {
				return fmt.Errorf("record probation: %w (rollback also failed: %v)", err, rb)
			}
			if plan.Data {
				_ = inst.RollbackData()
			}
			return fmt.Errorf("record probation: %w", err)
		}
	}

	// Spawn a watchdog from the binary just moved aside — the version known to
	// work, since it is the one running this code. It waits to see the successor
	// report itself healthy and restores this one if it never does. That is the
	// only cover for a successor that dies before it can record anything, when
	// no process is left to notice.
	//
	// Failure to spawn it is not fatal. The update is already installed, and
	// refusing to restart would leave old code running against a new binary on
	// disk. It costs the fastest recovery path, not recovery itself.
	if u.watchdog != nil {
		if err := u.watchdog(plan.CodeVersion.String()); err != nil {
			u.log.Warn("could not start the watchdog; recovery will rely on the attempt counter",
				"error", err)
		}
	}

	u.log.Info("installed update",
		"version", plan.CodeVersion,
		"data_version", plan.DataVersion,
		"restarting", true,
	)

	// Must happen before the restart: see the note on Apply.
	releaseLock()

	if u.restarter == nil {
		u.log.Warn("no restarter configured; the new version starts on next launch")
		return nil
	}

	if err := u.restarter.Restart(ctx, inst.Paths().Current); err != nil {
		// The swap did not happen, so this process still owns its listener and
		// is still the old version — but the *installed* binary is now the new
		// one. Put it back so the two agree, and clear the probation record,
		// since nothing is on trial after all.
		if u.probation != nil {
			_ = u.probation.ClearProbation()
		}
		if rb := inst.RollbackCode(); rb != nil {
			return fmt.Errorf("restart: %w (rollback also failed: %v)", err, rb)
		}
		if plan.Data {
			_ = inst.RollbackData()
		}
		return fmt.Errorf("restart: %w", err)
	}
	return nil // unreachable on success
}

// applyData installs word lists without a restart.
func (u *Updater) applyData(ctx context.Context, plan Plan) error {
	staged, err := u.stage(ctx, plan.DataArtifact, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = u.installer.Discard(staged) }()

	// Parse before committing. A file that hashes correctly can still be
	// unusable, and swapping in word lists that produce empty names would be a
	// silent product failure rather than a loud one.
	lists, err := wordlist.ParseFile(staged)
	if err != nil {
		return err
	}
	if err := u.installer.CommitData(staged); err != nil {
		return err
	}

	// Publish to the live store: an atomic pointer swap, visible to the next
	// request, with no restart and no coordination.
	if u.store != nil {
		u.store.Swap(lists)
	}
	u.log.Info("word lists reloaded", "data_version", plan.DataVersion, "combinations", lists.Combinations())
	return nil
}

func (u *Updater) stage(ctx context.Context, a release.Artifact, mode os.FileMode) (string, error) {
	rc, err := u.src.Fetch(ctx, a)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	return u.installer.Stage(a.Name, rc, a.SHA256, mode)
}
