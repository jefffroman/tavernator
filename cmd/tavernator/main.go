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
	"os/signal"
	"syscall"
	"time"

	"github.com/jefffroman/tavernator/internal/config"
	"github.com/jefffroman/tavernator/internal/httpapi"
	"github.com/jefffroman/tavernator/internal/install"
	"github.com/jefffroman/tavernator/internal/netx"
	"github.com/jefffroman/tavernator/internal/proc"
	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/release/github"
	"github.com/jefffroman/tavernator/internal/tavern"
	"github.com/jefffroman/tavernator/internal/updater"
	"github.com/jefffroman/tavernator/internal/verify"
	"github.com/jefffroman/tavernator/internal/version"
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

	if err := fs.Parse(args); err != nil {
		return err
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

	// Recover from a crash that landed between the two renames of a swap,
	// leaving no current binary. Done before anything else touches the install.
	inst := install.New(paths, nil)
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

	opts := []httpapi.Option{httpapi.WithRestartInfo(inherited, proc.New().ZeroDowntime())}
	upd := buildUpdater(cfg, store, paths, restarter, log)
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

// loadWordLists prefers the installed data artifact, falling back to the
// embedded defaults.
//
// Falling back rather than failing is deliberate: a client whose word list file
// is corrupt should keep serving names and complain, not refuse to start. We
// cannot reach these machines to fix them, so every failure mode should land on
// "running and loud".
func loadWordLists(paths install.Paths, log *slog.Logger) (*wordlist.Store, error) {
	for _, candidate := range []struct{ label, path string }{
		{"installed", paths.Data},
		{"previous", paths.DataBackup},
	} {
		lists, err := wordlist.ParseFile(candidate.path)
		switch {
		case err == nil:
			log.Info("loaded word lists", "source", candidate.label, "version", lists.Version)
			return wordlist.NewStore(lists), nil
		case errors.Is(err, os.ErrNotExist):
			// Ordinary on a fresh install; nothing to report.
		default:
			log.Warn("word lists unusable, falling back", "source", candidate.label, "error", err)
		}
	}
	return wordlist.NewStoreFromDefaults()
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
	restarter updater.Restarter,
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
	})
	if err != nil {
		log.Error("self-update unavailable", "error", err)
		return nil
	}

	log.Info("self-update enabled", "source", src.String(), "interval", cfg.CheckInterval)
	return upd
}
