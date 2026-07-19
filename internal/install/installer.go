package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jefffroman/tavernator/internal/verify"
)

// SelfCheckTimeout bounds the pre-flight run of a staged binary. A binary that
// cannot report its own identity in this long is not one to swap in.
const SelfCheckTimeout = 10 * time.Second

// SelfCheck is what a binary reports when run with --selfcheck.
//
// The type is shared between the binary that prints it and the installer that
// parses it, so the two cannot drift apart.
type SelfCheck struct {
	OK            bool   `json:"ok"`
	CodeVersion   string `json:"code_version"`
	Platform      string `json:"platform"`
	DataSchemaMin int    `json:"data_schema_min"`
	DataSchemaMax int    `json:"data_schema_max"`
}

// ErrSelfCheck means a staged binary failed its pre-flight run.
var ErrSelfCheck = errors.New("staged binary failed self-check")

// Installer performs staging and swapping within one installation.
type Installer struct {
	paths    Paths
	verifier verify.Verifier
}

// New returns an Installer for the given paths.
func New(paths Paths, v verify.Verifier) *Installer {
	return &Installer{paths: paths, verifier: v}
}

// Paths returns the layout this Installer operates on.
func (i *Installer) Paths() Paths { return i.paths }

// Stage writes r into the staging directory, verifying its digest as it goes.
//
// Hashing during the write rather than by re-reading afterwards avoids a second
// pass over the file and, more importantly, removes the window in which what was
// verified and what was written could differ.
func (i *Installer) Stage(name string, r io.Reader, wantSHA256 string, mode os.FileMode) (string, error) {
	if err := os.MkdirAll(i.paths.Staging, 0o755); err != nil {
		return "", fmt.Errorf("create staging dir: %w", err)
	}

	f, err := os.CreateTemp(i.paths.Staging, stagingPattern(name, mode))
	if err != nil {
		return "", fmt.Errorf("create staging file: %w", err)
	}
	staged := f.Name()

	cleanup := func() {
		f.Close()
		_ = os.Remove(staged)
	}

	h := verify.NewHasher()
	if _, err := io.Copy(io.MultiWriter(f, h), r); err != nil {
		cleanup()
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	if err := f.Chmod(mode); err != nil {
		cleanup()
		return "", fmt.Errorf("chmod staged %s: %w", name, err)
	}
	// Durable before it is executed or renamed into place.
	if err := f.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("sync staged %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(staged)
		return "", fmt.Errorf("close staged %s: %w", name, err)
	}

	if err := i.verifier.Artifact(h.Hex(), wantSHA256); err != nil {
		_ = os.Remove(staged)
		return "", err
	}
	return staged, nil
}

// stagingPattern names a staged file so it can still be executed where it lies.
//
// The pre-flight runs the staged binary before anything is swapped, and Windows
// will only execute a file whose extension appears in PATHEXT. A temp name like
// "tavernator.417328913" is not executable there, so the self-check would fail
// for every update and self-update would be broken on Windows entirely — while
// looking, from a POSIX workstation, as though it worked.
//
// The random component therefore goes in the middle, keeping the extension at
// the end where the platform expects it.
func stagingPattern(name string, mode os.FileMode) string {
	// Reduce to a bare filename, treating both separators as such regardless of
	// platform. filepath.Base only knows the local one, so a Windows-style name
	// would pass through a POSIX build unsanitised. The name comes from a signed
	// manifest and so is only hostile if the signing key already is — but this
	// costs nothing.
	base := name
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	if base == "" || base == "." || base == ".." {
		base = "artifact"
	}
	ext := filepath.Ext(base)

	if runtime.GOOS == "windows" && mode&0o111 != 0 && !strings.EqualFold(ext, ".exe") {
		ext = ".exe"
	}
	return strings.TrimSuffix(base, filepath.Ext(base)) + "-*" + ext
}

// SelfCheck runs a staged binary and requires it to report the expected version.
//
// This is the pre-flight gate, and it is the cheapest large win in the whole
// design. It catches a wrong architecture, a missing shared library, a binary
// the kernel refuses to exec (an unsigned darwin/arm64 build is SIGKILLed), and
// anything else that makes a binary fail immediately on startup — while the
// old, working version is still the one installed. It converts what would be a
// bricked client into a merely rejected update.
func (i *Installer) SelfCheck(ctx context.Context, staged, wantVersion string) (SelfCheck, error) {
	ctx, cancel := context.WithTimeout(ctx, SelfCheckTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, staged, "--selfcheck")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return SelfCheck{}, fmt.Errorf("%w: exit %d: %s",
				ErrSelfCheck, exitErr.ExitCode(), strings.TrimSpace(string(exitErr.Stderr)))
		}
		return SelfCheck{}, fmt.Errorf("%w: %v", ErrSelfCheck, err)
	}

	var sc SelfCheck
	if err := json.Unmarshal(out, &sc); err != nil {
		return SelfCheck{}, fmt.Errorf("%w: output was not valid JSON: %v", ErrSelfCheck, err)
	}
	if !sc.OK {
		return sc, fmt.Errorf("%w: binary reported itself unhealthy", ErrSelfCheck)
	}
	if sc.CodeVersion != wantVersion {
		return sc, fmt.Errorf("%w: reported version %s, manifest declared %s",
			ErrSelfCheck, sc.CodeVersion, wantVersion)
	}
	return sc, nil
}

// CommitCode swaps a staged binary into place.
//
// The order is rename-away-first — move the current binary aside, then move the
// new one in — rather than renaming over the target. On Windows os.Rename must
// delete the destination, and a running .exe cannot be deleted; it *can* be
// renamed. So this order is the only one that works there, and it behaves
// identically on POSIX, which keeps this package free of build tags.
//
// The cost is a sub-millisecond window in which Current does not exist. Startup
// recovery closes it: a process that finds Current missing and Backup present
// restores the backup.
func (i *Installer) CommitCode(staged string) error {
	if err := rename(i.paths.Current, i.paths.Backup); err != nil {
		return fmt.Errorf("move current binary aside: %w", err)
	}
	if err := rename(staged, i.paths.Current); err != nil {
		// Put it back. Leaving no binary at all is the one outcome worse than a
		// failed update.
		if undo := rename(i.paths.Backup, i.paths.Current); undo != nil {
			return fmt.Errorf("install staged binary: %w (and restoring the previous one failed: %v)", err, undo)
		}
		return fmt.Errorf("install staged binary: %w", err)
	}
	return nil
}

// RollbackCode restores the previous binary. It is idempotent: calling it when
// there is nothing to roll back is not an error, because the recovery paths may
// each independently decide a rollback is needed.
//
// Like CommitCode, this moves the current binary aside before moving the
// replacement in, and for the same reason: renaming *onto* an existing file
// requires deleting that file, and on Windows the file in question is the
// running executable, which cannot be deleted. It can be renamed, so it is.
//
// Doing it in this order also means a crash midway leaves no current binary and
// a backup still present, which is exactly the state RecoverInterruptedSwap
// repairs at the next start.
func (i *Installer) RollbackCode() error {
	if _, err := os.Stat(i.paths.Backup); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if _, err := os.Stat(i.paths.Current); err == nil {
		if err := i.discardCurrent(); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return rename(i.paths.Backup, i.paths.Current)
}

// discardCurrent moves the failed binary into staging, where the next start
// sweeps it away.
//
// It is not deleted here because on Windows it is still executing — this call
// happens from the very process it is the image of. Staging is on the same
// filesystem, so the move is atomic, and Sweep clears it once that process is
// gone.
func (i *Installer) discardCurrent() error {
	if err := os.MkdirAll(i.paths.Staging, 0o755); err != nil {
		return fmt.Errorf("create staging dir: %w", err)
	}

	// Reserve a unique name rather than reusing a fixed one, so repeated
	// rollbacks in a single run cannot collide.
	ext := filepath.Ext(i.paths.Current)
	tmp, err := os.CreateTemp(i.paths.Staging, "rolled-back-*"+ext)
	if err != nil {
		return fmt.Errorf("reserve a name for the failed binary: %w", err)
	}
	discarded := tmp.Name()
	tmp.Close()

	if err := rename(i.paths.Current, discarded); err != nil {
		return fmt.Errorf("move the failed binary aside: %w", err)
	}
	return nil
}

// CommitData swaps staged word lists into place, keeping the previous set so a
// code rollback can take the data back with it.
func (i *Installer) CommitData(staged string) error {
	if _, err := os.Stat(i.paths.Data); err == nil {
		if err := rename(i.paths.Data, i.paths.DataBackup); err != nil {
			return fmt.Errorf("move current word lists aside: %w", err)
		}
	}
	if err := rename(staged, i.paths.Data); err != nil {
		_ = rename(i.paths.DataBackup, i.paths.Data)
		return fmt.Errorf("install staged word lists: %w", err)
	}
	return nil
}

// RollbackData restores the previous word lists.
func (i *Installer) RollbackData() error {
	if _, err := os.Stat(i.paths.DataBackup); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return rename(i.paths.DataBackup, i.paths.Data)
}

// Discard removes a staged file that will not be used.
func (i *Installer) Discard(staged string) error {
	if staged == "" {
		return nil
	}
	if err := os.Remove(staged); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Sweep clears the staging directory.
//
// Run at startup: a download interrupted by a crash or a kill leaves a partial
// file behind, and without this they accumulate silently in the install
// directory of a machine nobody is watching.
func (i *Installer) Sweep() error {
	entries, err := os.ReadDir(i.paths.Staging)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(i.paths.Staging, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RecoverInterruptedSwap restores the backup if a crash landed between
// CommitCode's two renames, leaving no current binary.
//
// It reports whether it did anything, so startup can say so out loud rather
// than papering over a crash silently.
func (i *Installer) RecoverInterruptedSwap() (bool, error) {
	if _, err := os.Stat(i.paths.Current); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if _, err := os.Stat(i.paths.Backup); errors.Is(err, os.ErrNotExist) {
		// No current binary and no backup. Nothing to do — and nothing this
		// process can do about it, since it is itself already running.
		return false, nil
	}
	if err := rename(i.paths.Backup, i.paths.Current); err != nil {
		return false, err
	}
	return true, nil
}

// renameRetries bounds how long a rename is retried on Windows.
const (
	renameRetries = 10
	renameBackoff = 100 * time.Millisecond
)

// rename is os.Rename with a bounded retry on Windows.
//
// Windows file operations fail intermittently when another process holds a
// transient handle on the file. Anti-malware scanners do exactly this to
// freshly written executables — which is precisely what a staged binary is — so
// an unretried rename here would produce rare, unreproducible update failures
// in the field.
func rename(from, to string) error {
	err := os.Rename(from, to)
	if err == nil || runtime.GOOS != "windows" {
		return err
	}
	for range renameRetries {
		time.Sleep(renameBackoff)
		if err = os.Rename(from, to); err == nil {
			return nil
		}
	}
	return err
}
