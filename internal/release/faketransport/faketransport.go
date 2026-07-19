// Package faketransport is a stand-in GitHub Releases API for tests.
//
// It speaks the real protocol — the same JSON shape, ETag semantics, Date
// header, and asset URLs — so tests drive the *production* github.Source
// against it rather than a stub. A hand-written stub of the Source interface
// would pass whether or not the real client parses GitHub's responses
// correctly; this does not.
//
// It deliberately does not import testing, so it can be used from integration
// binaries and benchmarks as well as unit tests.
package faketransport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

// Server is a fake release host.
type Server struct {
	http *httptest.Server

	mu       sync.Mutex
	tag      string
	assets   map[string][]byte
	order    []string
	now      time.Time
	requests map[string]int
	// failNext maps a path suffix to a status code to return once.
	failNext map[string]int
	noDate   bool
}

// New starts a fake release host. Close it when done.
func New() *Server {
	s := &Server{
		assets:   map[string][]byte{},
		now:      time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC),
		requests: map[string]int{},
		failNext: map[string]int{},
	}
	s.http = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

// URL is the API base URL to configure a client with.
func (s *Server) URL() string { return s.http.URL }

// Close shuts the server down.
func (s *Server) Close() { s.http.Close() }

// SetRelease publishes a release with the given tag, manifest, and signature.
func (s *Server) SetRelease(tag string, manifest, signature []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tag = tag
	s.setAssetLocked("manifest.json", manifest)
	s.setAssetLocked("manifest.json.sig", signature)
}

// SetAsset publishes an additional downloadable artifact.
func (s *Server) SetAsset(name string, content []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setAssetLocked(name, content)
}

func (s *Server) setAssetLocked(name string, content []byte) {
	if _, exists := s.assets[name]; !exists {
		s.order = append(s.order, name)
	}
	s.assets[name] = content
}

// ClearRelease makes the server report that nothing has been published.
func (s *Server) ClearRelease() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tag = ""
}

// SetNow sets the clock reported in the Date header, which is what drives
// release-embargo decisions on the client.
func (s *Server) SetNow(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = t
}

// SuppressDate makes the server omit the Date header, so tests can assert the
// client fails closed rather than falling back to the local clock.
func (s *Server) SuppressDate(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noDate = v
}

// FailNext makes the next request whose path ends in suffix return status.
func (s *Server) FailNext(suffix string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failNext[suffix] = status
}

// Requests returns how many requests hit paths ending in suffix. Tests use this
// to assert that conditional requests are actually saving round trips.
func (s *Server) Requests(suffix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for path, n := range s.requests {
		if strings.HasSuffix(path, suffix) {
			total += n
		}
	}
	return total
}

// AssetURL is the download URL the server advertises for an asset.
func (s *Server) AssetURL(name string) string { return s.http.URL + "/assets/" + name }

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests[r.URL.Path]++
	now, tag, noDate := s.now, s.tag, s.noDate
	for suffix, status := range s.failNext {
		if strings.HasSuffix(r.URL.Path, suffix) {
			delete(s.failNext, suffix)
			s.mu.Unlock()
			if status == http.StatusForbidden {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", "1784500000")
			}
			setDate(w, now, noDate)
			w.WriteHeader(status)
			return
		}
	}
	s.mu.Unlock()

	setDate(w, now, noDate)

	switch {
	case strings.HasSuffix(r.URL.Path, "/releases/latest"):
		s.handleLatest(w, r, tag)
	case strings.HasPrefix(r.URL.Path, "/assets/"):
		s.handleAsset(w, r)
	default:
		http.NotFound(w, r)
	}
}

// setDate controls the Date header. Suppressing it requires nilling the map
// entry rather than simply not setting it: net/http adds a Date to every
// response by default, so "don't set it" is not the same as "don't send it".
func setDate(w http.ResponseWriter, now time.Time, suppress bool) {
	if suppress {
		w.Header()["Date"] = nil
		return
	}
	w.Header().Set("Date", now.UTC().Format(http.TimeFormat))
}

func (s *Server) handleLatest(w http.ResponseWriter, r *http.Request, tag string) {
	if tag == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	s.mu.Lock()
	manifest := s.assets["manifest.json"]
	assets := make([]map[string]any, 0, len(s.order))
	for _, name := range s.order {
		assets = append(assets, map[string]any{
			"name":                 name,
			"browser_download_url": s.http.URL + "/assets/" + name,
			"size":                 len(s.assets[name]),
		})
	}
	s.mu.Unlock()

	// The ETag tracks the manifest, so publishing a release changes it and
	// re-polling an unchanged one does not.
	sum := sha256.Sum256(append([]byte(tag), manifest...))
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)

	if match := r.Header.Get("If-None-Match"); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"tag_name":   tag,
		"draft":      false,
		"prerelease": false,
		"assets":     assets,
	})
}

func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/assets/")

	s.mu.Lock()
	content, ok := s.assets[name]
	s.mu.Unlock()

	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(len(content)))
	_, _ = w.Write(content)
}
