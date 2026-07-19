// Command tavernator serves random fantasy tavern names and keeps itself
// up to date.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jefffroman/tavernator/internal/config"
	"github.com/jefffroman/tavernator/internal/httpapi"
	"github.com/jefffroman/tavernator/internal/install"
	"github.com/jefffroman/tavernator/internal/netx"
	"github.com/jefffroman/tavernator/internal/probation"
	"github.com/jefffroman/tavernator/internal/proc"
	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/release/github"
	"github.com/jefffroman/tavernator/internal/tavern"
	"github.com/jefffroman/tavernator/internal/updater"
	"github.com/jefffroman/tavernator/internal/verify"
	"github.com/jefffroman/tavernator/internal/version"
	"github.com/jefffroman/tavernator/internal/watchdog"
	"github.com/jefffroman/tavernator/internal/wordlist"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "tavernator:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("tavernator", flag.ContinueOnError)
	fs.SetOutput(stderr)

	// selfcheck is the pre-flight gate: before swapping in a newly downloaded
	// binary, the running process executes the staged one with this flag and
	// requires a clean exit reporting the expected version. It catches a wrong
	// architecture, a missing shared library, or a binary the kernel refuses to
	// exec — turning a bricked client into a merely rejected update.
	selfcheck := fs.Bool("selfcheck", false, "print build identity as JSON and exit; used to validate a staged binary")
	showVersion := fs.Bool("version", false, "print version and exit")
	configPath := fs.String("config", "", "path to config file (default: per-user config dir)")
	addr := fs.String("addr", "", "address to serve on (overrides listen_addr from config)")

	// Watchdog mode. Started from the previous binary just before an update
	// restarts, to revert a successor that never reports itself healthy.
	watchdogMode := fs.Bool("watchdog", false, "supervise an update and revert it if it never becomes healthy")
	wdExpect := fs.String("expect", "", "watchdog: the version being proved")
	wdDir := fs.String("install-dir", "", "watchdog: the installation to supervise")
	wdExe := fs.String("exe-name", "", "watchdog: the installed binary's filename")
	wdDeadline := fs.Duration("deadline", 0, "watchdog: how long to wait before reverting")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if *watchdogMode {
		// Arguments after "--" are the ones to restart the restored binary with.
		return runWatchdog(*wdDir, *wdExe, *wdExpect, *wdDeadline, fs.Args(), stderr)
	}

	info := version.Get()

	switch {
	case *selfcheck:
		return runSelfCheck(stdout, info)
	case *showVersion:
		fmt.Fprintln(stdout, info)
		return nil
	}

	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if *configPath == "" {
		p, err := config.DefaultPath()
		if err != nil {
			return err
		}
		*configPath = p
	}
	cfg, wrote, err := config.LoadOrCreate(*configPath)
	if err != nil {
		return err
	}
	if wrote {
		log.Info("config written", "path", *configPath)
	}

	listenAddr := cfg.ListenAddr
	if *addr != "" {
		listenAddr = *addr
	}

	paths, err := install.DefaultPaths()
	if err != nil {
		return err
	}

	inst := install.New(paths, nil)

	prob, err := probation.Open(paths.State)
	if err != nil {
		return err
	}

	// Startup recovery, in this order and as early as possible. Everything below
	// exists to make a client that installed a bad version fix itself without
	// anyone reaching it.
	onProbation, err := recoverStartup(prob, inst, cfg, info.Code, log)
	if err != nil {
		return err
	}

	// Recover from a crash that landed between the two renames of a swap,
	// leaving no current binary.
	if recovered, err := inst.RecoverInterruptedSwap(); err != nil {
		log.Error("could not recover an interrupted update", "error", err)
	} else if recovered {
		log.Warn("recovered an interrupted update: restored the previous binary")
	}
	if err := inst.Sweep(); err != nil {
		log.Warn("could not clear the staging directory", "error", err)
	}

	store, err := loadWordLists(paths, log)
	if err != nil {
		return err
	}
	lists := store.Load()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Buffered so the updater is never blocked handing off a restart.
	restartCh := make(chan string, 1)
	restarter := &chanRestarter{ch: restartCh, log: log}

	ln, inherited, err := netx.Listen(listenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listenAddr, err)
	}

	opts := []httpapi.Option{
		httpapi.WithRestartInfo(inherited, proc.New().ZeroDowntime()),
		httpapi.WithProbation(prob.State),
	}
	upd := buildUpdater(cfg, store, paths, prob, restarter, os.Args[1:], log)
	if upd != nil {
		opts = append(opts, httpapi.WithUpdater(upd.Status, func(ctx context.Context) (string, error) {
			// The check is synchronous — it is quick, and the caller wants the
			// decision. Applying is not, for two reasons that both bite:
			//
			// Installing a code update drains the HTTP server, and the drain
			// waits for in-flight requests to finish — including this one. Doing
			// it inline deadlocks until the drain times out.
			//
			// And the request context is cancelled the moment the server begins
			// shutting down, which would abort the download partway through.
			// The update therefore runs on a background context, outliving the
			// request that asked for it.
			plan, err := upd.CheckNow(ctx)
			if err != nil || !plan.Any() {
				return plan.Reason, err
			}
			go func() {
				if err := upd.Apply(context.Background(), plan); err != nil {
					log.Error("triggered update failed", "error", err)
				}
			}()
			return plan.Reason + " (applying)", nil
		}))
	}

	srv := httpapi.New(tavern.New(store, nil), store, opts...)

	httpServer := &http.Server{
		Handler: srv.Handler(),
		// Bound the header read so a stalled client cannot hold a connection
		// open indefinitely — which would also stall a graceful restart.
		ReadHeaderTimeout: 10 * time.Second,
	}

	if upd != nil {
		go upd.Run(ctx)
	}

	// Prove this version works, or put the previous one back. Started only after
	// the server is listening, since the probe goes out through the network
	// stack to check the thing that actually matters.
	if onProbation {
		go proveOrRevert(ctx, prob, inst, cfg, info.Code, ln.Addr().String(), restartCh, log)
	}

	log.Info("tavernator starting",
		"version", info.Code,
		"commit", info.ShortCommit(),
		"platform", info.Platform,
		"data_version", lists.Version,
		"combinations", lists.Combinations(),
		"addr", ln.Addr().String(),
		"listener_inherited", inherited,
		"config", *configPath,
		"updates_enabled", cfg.UpdatesEnabled,
	)
	if info.Dev {
		log.Warn("development build: self-update is disabled")
	}

	serveErr := make(chan error, 1)
	go func() {
		err := httpServer.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		serveErr <- err
	}()

	select {
	case err := <-serveErr:
		return err

	case binary := <-restartCh:
		// An update has been installed and this process should become it.
		return restartInto(binary, httpServer, ln, listenAddr, cfg.DrainTimeout.Duration(), log)

	case <-ctx.Done():
		// Stop trapping signals so a second interrupt kills the process
		// immediately rather than being swallowed by an in-progress drain.
		stop()
		log.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.DrainTimeout.Duration())
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	return <-serveErr
}

// restartInto drains the server and replaces this process with binary.
//
// It does not return on success. The ordering here is load-bearing:
//
//  1. Duplicate the listening socket. This must precede the drain, because
//     Shutdown closes the listener — and with it the socket and everything
//     queued behind it — unless something else still holds a reference.
//  2. Drain. Replacing the process severs every goroutine instantly, so
//     in-flight responses would otherwise be cut mid-write.
//  3. Exec. The duplicate keeps the port bound throughout, so connections
//     arriving during the drain wait in the accept queue and are served by the
//     new process rather than refused.
func restartInto(
	binary string,
	srv *http.Server,
	ln net.Listener,
	listenAddr string,
	drain time.Duration,
	log *slog.Logger,
) error {
	restarter := proc.New()
	spec := proc.Spec{Path: binary, Args: os.Args[1:]}

	handoff, env, err := netx.Handoff(ln, listenAddr)
	if err != nil {
		// No handoff available. Fall back to spawn-and-exit and accept the gap:
		// refusing to restart would leave old code running against a new binary
		// on disk, which is worse than a moment of refused connections.
		log.Warn("socket handoff unavailable; the port will be briefly unbound",
			"error", err)
		restarter = proc.Spawn()
	} else {
		spec.Env = env
		spec.Inherit = []*os.File{handoff}
		// Only reached if the restart fails; on success exec never returns.
		defer handoff.Close()
	}

	log.Info("restarting into new version",
		"binary", binary,
		"drain", drain,
		"zero_downtime", restarter.ZeroDowntime(),
	)

	drainCtx, cancel := context.WithTimeout(context.Background(), drain)
	defer cancel()
	if err := srv.Shutdown(drainCtx); err != nil {
		log.Warn("draining before restart timed out", "error", err)
	}

	if err := restarter.Restart(context.Background(), spec); err != nil {
		return fmt.Errorf("restart into %s: %w", binary, err)
	}
	return nil // unreachable: Restart does not return on success
}

// watchdogDeadline is how long the watchdog waits before concluding a version
// never arrived.
//
// It is derived from the probe timeout rather than fixed, so the two cannot
// drift apart. A healthy version promotes within one probe timeout, and an
// unhealthy one reverts itself at that same deadline — so by the time the
// watchdog wakes, either outcome is already recorded and it stands down. It
// therefore only ever acts when a process never got far enough to decide for
// itself, which is precisely the case it exists for.
func watchdogDeadline(probeTimeout time.Duration) time.Duration { return 2 * probeTimeout }

// runWatchdog is the entry point for the supervising process.
func runWatchdog(installDir, exeName, expect string, deadline time.Duration, appArgs []string, stderr io.Writer) error {
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo})).
		With("component", "watchdog")

	if installDir == "" || expect == "" || deadline <= 0 {
		return errors.New("watchdog requires -install-dir, -expect and -deadline")
	}
	if exeName == "" {
		exeName = install.ExeName()
	}

	outcome, err := watchdog.Run(context.Background(), watchdog.Config{
		InstallDir: installDir,
		ExeName:    exeName,
		Expect:     expect,
		Deadline:   deadline,
		AppArgs:    appArgs,
		Log:        log,
		Start: func(binary string, args []string) error {
			return proc.Spawn().Restart(context.Background(), proc.Spec{Path: binary, Args: args})
		},
	})
	if err != nil {
		return err
	}
	log.Info("watchdog finished", "outcome", outcome)
	return nil
}

// spawnWatchdog returns the hook the updater calls just before restarting.
//
// The watchdog runs from paths.Backup, which at that moment is the binary this
// very process is executing — the version known to work, because it is the one
// making the decision. That also means it is guaranteed to understand the
// watchdog flags, which a merely-older binary might not.
func spawnWatchdog(paths install.Paths, probeTimeout time.Duration, appArgs []string, log *slog.Logger) func(string) error {
	return func(expect string) error {
		deadline := watchdogDeadline(probeTimeout)

		args := []string{
			"--watchdog",
			"--expect", expect,
			"--install-dir", paths.Dir,
			"--exe-name", filepath.Base(paths.Current),
			"--deadline", deadline.String(),
			"--",
		}
		args = append(args, appArgs...)

		cmd := exec.Command(paths.Backup, args...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("start watchdog: %w", err)
		}
		// It must outlive this process, which is about to be replaced.
		if err := cmd.Process.Release(); err != nil {
			return fmt.Errorf("detach watchdog: %w", err)
		}
		log.Info("watchdog spawned", "expect", expect, "deadline", deadline)
		return nil
	}
}

// proveOrRevert probes this version and, if it cannot serve, restores the
// previous one and hands over to it.
//
// The revert deliberately clears probation *before* restarting. A rollback must
// never itself be put on trial: the restored binary failing to prove itself
// would revert again, and again, forever.
func proveOrRevert(
	ctx context.Context,
	prob *probation.Store,
	inst *install.Installer,
	cfg config.Config,
	runningVersion string,
	addr string,
	restartCh chan<- string,
	log *slog.Logger,
) {
	prober := &probation.Prober{
		Addr:    addr,
		Version: runningVersion,
		Timeout: cfg.ProbeTimeout.Duration(),
		Log:     log,
	}

	if err := prober.Run(ctx); err == nil {
		if err := prob.Promote(); err != nil {
			log.Error("could not record promotion", "error", err)
			return
		}
		log.Info("version promoted: proved itself healthy", "version", runningVersion)
		return
	} else if ctx.Err() != nil {
		// Shutting down, not failing. Leave the state alone: this version is
		// still on probation and will be given another attempt next start.
		return
	} else {
		log.Error("version failed to prove itself; rolling back",
			"version", runningVersion, "error", err)
	}

	st := prob.State()
	if st.DataRolledForward {
		if err := inst.RollbackData(); err != nil {
			log.Error("could not roll back word lists", "error", err)
		}
	}
	if err := inst.RollbackCode(); err != nil {
		// Nothing left to roll back to. Keep serving rather than exiting: a
		// running client that complains is recoverable, a dead one is not.
		log.Error("could not roll back; continuing to run the unhealthy version",
			"error", err)
		return
	}
	if err := prob.Fail(runningVersion, "failed its health probe"); err != nil {
		log.Error("could not record the failure", "error", err)
	}

	// Hand the restart to main, which owns the drain and the socket handoff.
	select {
	case restartCh <- inst.Paths().Current:
	case <-ctx.Done():
	}
}

// recoverStartup runs before anything that could fail in an interesting way,
// and reports whether this process must prove itself.
//
// The ordering is the point. A version that panics during startup leaves no
// trace except what was written before it panicked, so the attempt counter is
// incremented and fsynced first — ahead of loading word lists, binding a
// socket, or anything else with an opinion. Whatever restarts the program next
// then sees the count and can roll back, which is how a client self-heals with
// no live process to do the healing.
func recoverStartup(
	prob *probation.Store,
	inst *install.Installer,
	cfg config.Config,
	runningVersion string,
	log *slog.Logger,
) (onProbation bool, err error) {
	st := prob.State()

	// This process is the result of a revert that already happened: state still
	// names an update, but a different version is running. Clear the probation
	// and keep the blacklist, so the failed version is not retried.
	if st.IsRevertResult(runningVersion) {
		log.Warn("started after a rollback",
			"failed_version", st.ToVersion,
			"running", runningVersion)
		return false, prob.ClearProbation()
	}

	if !st.OnProbation(runningVersion) {
		return false, nil
	}

	attempts, err := prob.RecordAttempt()
	if err != nil {
		// Without a durable record nothing can roll this back later, so decline
		// to run on trial at all rather than run unmonitored.
		return false, fmt.Errorf("record probation attempt: %w", err)
	}

	if attempts > cfg.MaxUpdateAttempts {
		// This version has had its chances. Put the previous one back and hand
		// over to it.
		reason := fmt.Sprintf("failed to start %d times", attempts)
		log.Error("rolling back a version that will not start",
			"version", runningVersion, "attempts", attempts)

		if st.DataRolledForward {
			if err := inst.RollbackData(); err != nil {
				log.Error("could not roll back word lists", "error", err)
			}
		}
		if err := inst.RollbackCode(); err != nil {
			return false, fmt.Errorf("roll back %s: %w", runningVersion, err)
		}
		if err := prob.Fail(runningVersion, reason); err != nil {
			log.Error("could not record the failure", "error", err)
		}

		// Hand over to the restored binary. No socket to carry across — nothing
		// has been bound yet — and no probation, because a rollback is never
		// itself put on trial.
		if err := proc.New().Restart(context.Background(), proc.Spec{
			Path: inst.Paths().Current,
			Args: os.Args[1:],
		}); err != nil {
			return false, fmt.Errorf("restart into the restored version: %w", err)
		}
		return false, nil // unreachable
	}

	log.Warn("on probation: this version must prove itself",
		"version", runningVersion,
		"replacing", st.FromVersion,
		"attempt", attempts,
		"of", cfg.MaxUpdateAttempts)
	return true, nil
}

// chanRestarter hands a restart request to main rather than performing it.
//
// Doing it inline is a trap. Draining the server makes Serve return
// ErrServerClosed, which main's run loop reads as "we are shutting down" and
// exits on — so the process would die before the replacement was ever spawned,
// with the restart goroutine racing the process it runs inside. Whoever owns
// the process lifecycle has to own the restart.
//
// This also puts the restart in the one place that holds the listener, which is
// what Phase 6 needs to hand the socket to the new process on POSIX.
type chanRestarter struct {
	ch  chan string
	log *slog.Logger
}

func (r *chanRestarter) Restart(ctx context.Context, binaryPath string) error {
	select {
	case r.ch <- binaryPath:
	case <-ctx.Done():
		return ctx.Err()
	}
	// main owns the restart now and is about to replace this process. Block, so
	// the "does not return on success" contract holds and no caller carries on
	// as though the update merely finished.
	<-make(chan struct{})
	return nil
}

// runSelfCheck is the pre-flight the previous version runs against a staged
// binary before swapping it in.
//
// It does real work rather than just printing a version string: parsing the
// embedded word lists proves the binary can reach a serving state, not merely
// that it can start and exit. A binary whose data handling is broken fails here,
// while the working version is still the installed one.
func runSelfCheck(stdout io.Writer, info version.Info) error {
	result := install.SelfCheck{
		CodeVersion:   info.Code,
		Platform:      info.Platform,
		DataSchemaMin: wordlist.SchemaMin,
		DataSchemaMax: wordlist.SchemaMax,
	}

	if lists, err := wordlist.Defaults(); err != nil {
		result.OK = false
	} else {
		result.OK = lists.Combinations() > 0
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result); err != nil {
		return err
	}
	if !result.OK {
		return errors.New("self-check failed: embedded word lists are unusable")
	}
	return nil
}

// loadWordLists prefers the installed data artifact, then the retained previous
// one, then the copy embedded in the binary.
func loadWordLists(paths install.Paths, log *slog.Logger) (*wordlist.Store, error) {
	store, used, rejected, err := wordlist.LoadFirst(paths.Data, paths.DataBackup)
	if err != nil {
		return nil, err
	}
	for _, problem := range rejected {
		log.Warn("word lists unusable, falling back", "error", problem)
	}
	if used == "" {
		used = "embedded defaults"
	}
	log.Info("loaded word lists", "source", used, "version", store.Load().Version)
	return store, nil
}

// builtAt parses the link-time build stamp, which arms the build-regression
// gate. An unparseable stamp disables that gate rather than blocking updates:
// refusing to update because a timestamp is malformed would be a worse outcome
// than losing one defence-in-depth check.
func builtAt(log *slog.Logger) time.Time {
	t, err := time.Parse(time.RFC3339, version.BuildTime)
	if err != nil {
		log.Warn("build timestamp is not RFC3339; build-regression checking is off",
			"build_time", version.BuildTime)
		return time.Time{}
	}
	return t
}

// buildUpdater returns a running-capable Updater, or nil with a logged reason.
//
// Every path that disables self-update says so out loud. Silent inertness is
// the worst outcome for this feature: a fleet that has quietly stopped updating
// looks exactly like a fleet that is up to date.
func buildUpdater(
	cfg config.Config,
	store *wordlist.Store,
	paths install.Paths,
	prob *probation.Store,
	restarter updater.Restarter,
	appArgs []string,
	log *slog.Logger,
) *updater.Updater {
	switch {
	case !cfg.UpdatesEnabled:
		log.Info("self-update disabled by config")
		return nil
	case version.IsDev():
		// A dev build has no position in the version ordering, so the downgrade
		// gate could not protect it.
		log.Warn("self-update unavailable: development build")
		return nil
	}

	runningCode, err := release.ParseVersion(version.Code)
	if err != nil {
		log.Error("self-update unavailable: build version is not CalVer", "version", version.Code, "error", err)
		return nil
	}

	v, err := verify.Embedded()
	if err != nil {
		log.Error("self-update unavailable: no trust root compiled in", "error", err)
		return nil
	}

	src, err := github.New(github.Options{
		BaseURL:   cfg.APIBaseURL,
		Repo:      cfg.Repo,
		UserAgent: "tavernator/" + version.Code,
	})
	if err != nil {
		log.Error("self-update unavailable: bad release source config", "error", err)
		return nil
	}

	// A read-only install directory does not disable the updater — it makes it
	// report-only. The client still says on /health what it *would* install,
	// which is far more useful for diagnosis than silence.
	var inst *install.Installer
	if err := paths.Writable(); err != nil {
		log.Warn("updates will be reported but not installed", "reason", err)
	} else {
		inst = install.New(paths, v)
	}

	upd, err := updater.New(updater.Options{
		Config:    cfg,
		Source:    src,
		Verifier:  v,
		Logger:    log,
		Installer: inst,
		Restarter: restarter,
		Store:     store,
		Versions: func() (release.Version, release.Version) {
			// Data version is read live: it changes underneath us when word
			// lists are hot-reloaded.
			data, err := release.ParseVersion(store.Load().Version)
			if err != nil {
				data = release.Version{}
			}
			return runningCode, data
		},
		DataSchemaMin: wordlist.SchemaMin,
		DataSchemaMax: wordlist.SchemaMax,
		BuiltAt:       builtAt(log),
		Probation:     prob,
		Blacklist:     prob.Blacklist,
		Watchdog:      spawnWatchdog(paths, cfg.ProbeTimeout.Duration(), appArgs, log),
	})
	if err != nil {
		log.Error("self-update unavailable", "error", err)
		return nil
	}

	log.Info("self-update enabled", "source", src.String(), "interval", cfg.CheckInterval)
	return upd
}
