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
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(info)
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

	// Word lists come from the embedded defaults for now. Phase 5 introduces the
	// install directory and loads the on-disk data artifact in preference,
	// falling back to these if it is missing or corrupt.
	store, err := wordlist.NewStoreFromDefaults()
	if err != nil {
		return err
	}
	lists := store.Load()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opts := []httpapi.Option{}
	if upd := buildUpdater(cfg, store, log); upd != nil {
		opts = append(opts, httpapi.WithUpdater(upd.Status, func(ctx context.Context) (string, error) {
			plan, err := upd.CheckNow(ctx)
			return plan.Reason, err
		}))
		go upd.Run(ctx)
	}

	srv := httpapi.New(tavern.New(store, nil), store, opts...)

	httpServer := &http.Server{
		Handler: srv.Handler(),
		// Bound the header read so a stalled client cannot hold a connection
		// open indefinitely — which would also stall a graceful restart.
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listenAddr, err)
	}

	log.Info("tavernator starting",
		"version", info.Code,
		"commit", info.ShortCommit(),
		"platform", info.Platform,
		"data_version", lists.Version,
		"combinations", lists.Combinations(),
		"addr", ln.Addr().String(),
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

// buildUpdater returns a running-capable Updater, or nil with a logged reason.
//
// Every path that disables self-update says so out loud. Silent inertness is
// the worst outcome for this feature: a fleet that has quietly stopped updating
// looks exactly like a fleet that is up to date.
func buildUpdater(cfg config.Config, store *wordlist.Store, log *slog.Logger) *updater.Updater {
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

	upd, err := updater.New(updater.Options{
		Config:   cfg,
		Source:   src,
		Verifier: v,
		Logger:   log,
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
	})
	if err != nil {
		log.Error("self-update unavailable", "error", err)
		return nil
	}

	log.Info("self-update enabled", "source", src.String(), "interval", cfg.CheckInterval)
	return upd
}
