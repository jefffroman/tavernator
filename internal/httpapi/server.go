// Package httpapi serves the tavern name generator and the diagnostics the
// update machinery reports through.
package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/jefffroman/tavernator/internal/tavern"
	"github.com/jefffroman/tavernator/internal/wordlist"
)

// Server wires the generator and word lists to HTTP routes.
type Server struct {
	gen     *tavern.Generator
	store   *wordlist.Store
	started time.Time
	now     func() time.Time
}

// Option configures a Server.
type Option func(*Server)

// WithClock overrides the time source, for tests that assert on uptime.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
