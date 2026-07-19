// Package faketransport is a stand-in GitHub Releases API for tests.
//
// It speaks the real protocol — the same JSON shape, ETag semantics, Date
// header, and asset URLs — so tests drive the *production* github.Source
// against it rather than a stub. A hand-written stub of the Source interface
// would pass whether or not the real client parses GitHub's responses
// correctly; this does not.
//
// It holds several releases at once on purpose. An earlier single-release
// version could not express a staged release sitting behind a later hotfix,
// which is exactly the situation that hid two real bugs.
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

// Release is one published release.
type Release struct {
	Tag        string
	Manifest   []byte
	Signature  []byte
	Draft      bool
	Prerelease bool
}

// Server is a fake release host.
type Server struct {
	http *httptest.Server

	mu       sync.Mutex
	releases []Release
	assets   map[string][]byte
	now      time.Time
	requests map[string]int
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

// SetReleases replaces the entire published set.
//
// Replacing rather than appending is what lets a test withdraw a release, which
// is how a bad release is actually pulled in production.
func (s *Server) SetReleases(rs ...Release) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releases = rs
	for _, r := range rs {
		s.assets[manifestAsset(r.Tag)] = r.Manifest
		s.assets[signatureAsset(r.Tag)] = r.Signature
	}
}

// AddRelease publishes one more release alongside the existing ones.
func (s *Server) AddRelease(r Release) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releases = append(s.releases, r)
	s.assets[manifestAsset(r.Tag)] = r.Manifest
	s.assets[signatureAsset(r.Tag)] = r.Signature
}

// SetRelease publishes a single release, replacing any others.
func (s *Server) SetRelease(tag string, manifest, signature []byte) {
	s.SetReleases(Release{Tag: tag, Manifest: manifest, Signature: signature})
}

// SetAsset publishes a downloadable artifact.
func (s *Server) SetAsset(name string, content []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.assets[name] = content
}

// ClearReleases makes the server report that nothing is published.
func (s *Server) ClearReleases() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releases = nil
}

// ClearRelease is ClearReleases, kept for readability at call sites that only
// ever published one.
func (s *Server) ClearRelease() { s.ClearReleases() }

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

// Requests counts requests whose path contains match. Tests use this to assert
// that conditional requests are saving round trips, and — more importantly —
// that an embargoed release's manifest is never downloaded at all.
func (s *Server) Requests(match string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for path, n := range s.requests {
		if strings.Contains(path, match) {
			total += n
		}
	}
	return total
}

// AssetURL is the download URL the server advertises for an asset.
func (s *Server) AssetURL(name string) string { return s.http.URL + "/assets/" + name }

func manifestAsset(tag string) string  { return "manifest-" + tag + ".json" }
func signatureAsset(tag string) string { return "manifest-" + tag + ".json.sig" }

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests[r.URL.Path]++
	now, noDate := s.now, s.noDate
	for suffix, status := range s.failNext {
		if strings.Contains(r.URL.Path, suffix) {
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
	case strings.HasSuffix(r.URL.Path, "/releases"):
		s.handleList(w, r)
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

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	releases := append([]Release(nil), s.releases...)
	s.mu.Unlock()

	if len(releases) == 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	out := make([]map[string]any, 0, len(releases))
	fingerprint := sha256.New()
	for _, rel := range releases {
		fingerprint.Write([]byte(rel.Tag))
		fingerprint.Write(rel.Manifest)

		out = append(out, map[string]any{
			"tag_name":   rel.Tag,
			"draft":      rel.Draft,
			"prerelease": rel.Prerelease,
			"assets": []map[string]any{
				{
					"name":                 "manifest.json",
					"browser_download_url": s.AssetURL(manifestAsset(rel.Tag)),
					"size":                 len(rel.Manifest),
				},
				{
					"name":                 "manifest.json.sig",
					"browser_download_url": s.AssetURL(signatureAsset(rel.Tag)),
					"size":                 len(rel.Signature),
				},
			},
		})
	}

	// The ETag covers the whole set, so publishing or withdrawing any release
	// invalidates it while re-polling an unchanged feed does not.
	etag := `"` + hex.EncodeToString(fingerprint.Sum(nil)[:8]) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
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
