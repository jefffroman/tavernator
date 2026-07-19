package httpapi

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/tavern"
	"github.com/jefffroman/tavernator/internal/version"
	"github.com/jefffroman/tavernator/internal/wordlist"
)

func testServer(t *testing.T, opts ...Option) http.Handler {
	t.Helper()
	lists := &wordlist.Lists{
		Schema:     wordlist.SchemaMin,
		Version:    "2026.07.19.1",
		Adjectives: []string{"Rusty"},
		Nouns:      []string{"Tankard"},
	}
	if err := lists.Validate(); err != nil {
		t.Fatalf("test lists invalid: %v", err)
	}
	store := wordlist.NewStore(lists)
	return New(tavern.New(store, rand.NewPCG(1, 2)), store, opts...).Handler()
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// The brief asks the endpoint to report the version loudly and generate a name.
// Both must be present, or the app has not met its stated contract.
func TestRootReportsVersionAndGeneratesAName(t *testing.T) {
	rec := get(t, testServer(t), "/")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()

	if !strings.Contains(body, "TAVERNATOR") {
		t.Error("root body does not announce TAVERNATOR")
	}
	if !strings.Contains(body, strings.ToUpper(version.Code)) {
		t.Errorf("root body does not contain the running version %q", version.Code)
	}
	if !strings.Contains(body, "THE RUSTY TANKARD") {
		t.Error("root body does not contain a generated tavern name")
	}
	if !strings.Contains(body, "2026.07.19.1") {
		t.Error("root body does not report the word list version")
	}
}

func TestNameReturnsJSON(t *testing.T) {
	rec := get(t, testServer(t), "/name")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}

	var got struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}
	if got.Name != "The Rusty Tankard" {
		t.Errorf("name = %q, want %q", got.Name, "The Rusty Tankard")
	}
}

func TestHealthReportsCodeAndDataVersionsSeparately(t *testing.T) {
	start := time.Date(2026, 7, 19, 8, 0, 0, 0, time.UTC)
	elapsed := 0 * time.Second
	h := testServer(t, WithClock(func() time.Time { return start.Add(elapsed) }))

	elapsed = 90 * time.Second
	rec := get(t, h, "/health")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	var got Health
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}

	if got.Code != version.Code {
		t.Errorf("code_version = %q, want %q", got.Code, version.Code)
	}
	// Code and data versions move independently; conflating them would hide a
	// data-only update entirely.
	if got.DataVersion != "2026.07.19.1" {
		t.Errorf("data_version = %q, want %q", got.DataVersion, "2026.07.19.1")
	}
	if got.Combinations != 1 {
		t.Errorf("combinations = %d, want 1", got.Combinations)
	}
	if got.UptimeSec != 90 {
		t.Errorf("uptime_seconds = %d, want 90", got.UptimeSec)
	}
	if got.PID == 0 {
		t.Error("pid = 0, want the running process id")
	}
}

// The rollback path trusts this endpoint, so it must stay trivial: plain text,
// no JSON encoding, no word lists, no update state.
func TestHealthzIsDependencyFree(t *testing.T) {
	rec := get(t, testServer(t), "/healthz")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Body.String(); got != "ok\n" {
		t.Errorf("body = %q, want %q", got, "ok\n")
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
}

func TestUnknownPathIsNotFound(t *testing.T) {
	if rec := get(t, testServer(t), "/no-such-route"); rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
}

func TestNonGETIsRejected(t *testing.T) {
	h := testServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/name", nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

func TestSignBoxPadsShortNamesToASignWidth(t *testing.T) {
	lines := signBox("THE RUSTY TANKARD")
	if len(lines) != 3 {
		t.Fatalf("signBox returned %d lines, want 3", len(lines))
	}
	// All three borders must be the same rune width or the sign looks broken.
	widths := make([]int, 3)
	for i, l := range lines {
		widths[i] = len([]rune(l))
	}
	if widths[0] != widths[1] || widths[1] != widths[2] {
		t.Errorf("signBox line widths differ: %v", widths)
	}
}
