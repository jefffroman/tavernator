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

	"github.com/jefffroman/tavernator/internal/httpapi"
	"github.com/jefffroman/tavernator/internal/tavern"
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
	addr := fs.String("addr", "127.0.0.1:8080", "address to serve on")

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

	// Word lists come from the embedded defaults for now. Phase 5 introduces the
	// install directory and loads the on-disk data artifact in preference,
	// falling back to these if it is missing or corrupt.
	store, err := wordlist.NewStoreFromDefaults()
	if err != nil {
		return err
	}
	lists := store.Load()

	srv := httpapi.New(tavern.New(store, nil), store)

	httpServer := &http.Server{
		Handler: srv.Handler(),
		// Bound the header read so a stalled client cannot hold a connection
		// open indefinitely — which would also stall a graceful restart.
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *addr, err)
	}

	log.Info("tavernator starting",
		"version", info.Code,
		"commit", info.ShortCommit(),
		"platform", info.Platform,
		"data_version", lists.Version,
		"combinations", lists.Combinations(),
		"addr", ln.Addr().String(),
	)
	if info.Dev {
		log.Warn("development build: self-update is disabled")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	return <-serveErr
}
