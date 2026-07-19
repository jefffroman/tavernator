// Package httpapi serves the tavern name generator and the diagnostics the
// update machinery reports through.
package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"github.com/jefffroman/tavernator/internal/probation"
	"github.com/jefffroman/tavernator/internal/tavern"
	"github.com/jefffroman/tavernator/internal/updater"
	"github.com/jefffroman/tavernator/internal/wordlist"
)

// Server wires the generator and word lists to HTTP routes.
type Server struct {
	gen     *tavern.Generator
	store   *wordlist.Store
	started time.Time
	now     func() time.Time

	updateStatus func() updater.Status
	checkNow     func(context.Context) (string, error)

	probationState func() probation.State

	listenerInherited   bool
	zeroDowntimeRestart bool
}

// WithProbation reports rollback and blacklist state on /health.
func WithProbation(state func() probation.State) Option {
	return func(s *Server) { s.probationState = state }
}

// WithRestartInfo records how this process got its socket and what the next
// restart will be able to do, both of which are reported on /health.
func WithRestartInfo(listenerInherited, zeroDowntime bool) Option {
	return func(s *Server) {
		s.listenerInherited = listenerInherited
		s.zeroDowntimeRestart = zeroDowntime
	}
}

// Option configures a Server.
type Option func(*Server)

// WithClock overrides the time source, for tests that assert on uptime.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithUpdater exposes update state on /health and enables the admin check
// endpoint. Omitted when self-update is disabled or unavailable, in which case
// /health simply reports no update section.
func WithUpdater(status func() updater.Status, checkNow func(context.Context) (string, error)) Option {
	return func(s *Server) {
		s.updateStatus = status
		s.checkNow = checkNow
	}
}

// New returns a Server drawing names from gen and reporting on store.
func New(gen *tavern.Generator, store *wordlist.Store, opts ...Option) *Server {
	s := &Server{gen: gen, store: store, now: time.Now}
	for _, opt := range opts {
		opt(s)
	}
	s.started = s.now()
	return s
}

// Handler returns the routed handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// "/{$}" matches the root path exactly. Registering a bare "/" catch-all
	// would match every path and every method, which costs the 405 that
	// ServeMux otherwise returns when a path matches but the method does not.
	// Unmatched paths already 404 without one.
	mux.HandleFunc("GET /{$}", s.handleRoot)
	mux.HandleFunc("GET /name", s.handleName)
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /healthz", s.handleHealthz)

	if s.checkNow != nil {
		mux.HandleFunc("POST /admin/check", s.handleAdminCheck)
	}

	return mux
}

func (s *Server) handleName(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Name string `json:"name"`
	}{s.gen.Name()})
}

// handleHealthz is deliberately free of dependencies: it touches no word lists,
// no generator, and no update state. A health probe that can fail for an
// unrelated reason is worse than no probe, because the rollback path trusts it.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

// handleAdminCheck forces an immediate update check.
//
// It exists so a demonstration or an integration test can trigger the update
// path deterministically instead of sleeping out a poll interval — which is the
// difference between a reliable end-to-end test and a flaky one.
//
// Restricted to loopback: this endpoint causes the process to download and
// install code, so it must not be reachable from the network even when the
// server is bound to a routable address.
func (s *Server) handleAdminCheck(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r.RemoteAddr) {
		http.Error(w, "admin endpoints are loopback-only", http.StatusForbidden)
		return
	}

	decision, err := s.checkNow(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, struct {
			Error string `json:"error"`
		}{err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Decision string `json:"decision"`
	}{decision})
}

func isLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
