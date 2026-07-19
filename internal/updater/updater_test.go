package updater

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/clock"
	"github.com/jefffroman/tavernator/internal/config"
	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/release/faketransport"
	"github.com/jefffroman/tavernator/internal/release/github"
	"github.com/jefffroman/tavernator/internal/verify"
	"github.com/jefffroman/tavernator/internal/version"
)

// harness wires the *production* github.Source to a fake release host, so these
// tests exercise the real client rather than a stub of the Source interface.
type harness struct {
	server  *faketransport.Server
	updater *Updater
	fake    *clock.Fake
}

func newHarness(t *testing.T, mutate ...func(*config.Config)) *harness {
	t.Helper()

	server := faketransport.New()
	t.Cleanup(server.Close)

	cfg := config.Default()
	cfg.APIBaseURL = server.URL()
	cfg.CheckInterval = config.Duration(time.Hour)
	cfg.CheckJitter = config.Duration(10 * time.Minute)
	for _, m := range mutate {
		m(&cfg)
	}

	src, err := github.New(github.Options{BaseURL: cfg.APIBaseURL, Repo: cfg.Repo})
	if err != nil {
		t.Fatal(err)
	}
	v, err := verify.NewEd25519Verifier(testPub)
	if err != nil {
		t.Fatal(err)
	}

	fake := clock.NewFake(time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC))
	u, err := New(Options{
		Config:        cfg,
		Source:        src,
		Verifier:      v,
		Clock:         fake,
		Versions:      func() (release.Version, release.Version) { return running, runningData },
		DataSchemaMin: 1,
		DataSchemaMax: 1,
		Rand:          rand.New(rand.NewPCG(1, 2)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &harness{server: server, updater: u, fake: fake}
}

var (
	running     = release.MustParseVersion("2026.07.18.1")
	runningData = release.MustParseVersion("2026.07.12.1")
)

// publish puts a signed release on the fake host, targeting the current
// platform so the platform gate passes wherever the tests run.
func (h *harness) publish(t *testing.T, mutate func(*release.Manifest)) []byte {
	t.Helper()

	m := &release.Manifest{
		Schema:      release.ManifestSchema,
		CodeVersion: "2026.07.19.1",
		DataVersion: "2026.07.12.1",
		ReleasedAt:  time.Date(2026, 7, 19, 9, 0, 0, 0, time.UTC),
		BuiltAt:     time.Date(2026, 7, 19, 8, 0, 0, 0, time.UTC),
		DataSchema:  1,
		Code: map[string]release.Artifact{
			version.Platform(): {
				Name:   "tavernator",
				URL:    h.server.AssetURL("tavernator"),
				SHA256: strings.Repeat("ab", 32),
				Size:   1024,
			},
		},
		Data: release.Artifact{
			Name:   "wordlists.json",
			URL:    h.server.AssetURL("wordlists.json"),
			SHA256: strings.Repeat("cd", 32),
			Size:   512,
		},
	}
	if mutate != nil {
		mutate(m)
	}

	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	h.server.SetRelease("v"+m.CodeVersion, raw, []byte(verify.EncodeSignature(ed25519.Sign(testPriv, raw))))
	return raw
}

// manifestFetches counts logical manifest downloads. Each one is two requests —
// the manifest and its detached signature — so count the signatures, which are
// one to one with fetches.
func (h *harness) manifestFetches() int { return h.server.Requests(".json.sig") }

// manifestFor builds one signed release without publishing it, so a test can
// place several on the server at once and control their order.
func (h *harness) manifestFor(t *testing.T, codeVersion string, releasedAt time.Time, mutate func(*release.Manifest)) faketransport.Release {
	t.Helper()

	m := &release.Manifest{
		Schema:      release.ManifestSchema,
		CodeVersion: codeVersion,
		DataVersion: "2026.07.12.1",
		ReleasedAt:  releasedAt,
		BuiltAt:     releasedAt.Add(-24 * time.Hour),
		DataSchema:  1,
		Code: map[string]release.Artifact{
			version.Platform(): {
				Name:   "tavernator",
				URL:    h.server.AssetURL("tavernator"),
				SHA256: strings.Repeat("ab", 32),
				Size:   1024,
			},
		},
		Data: release.Artifact{
			Name:   "wordlists.json",
			URL:    h.server.AssetURL("wordlists.json"),
			SHA256: strings.Repeat("cd", 32),
			Size:   512,
		},
	}
	if mutate != nil {
		mutate(m)
	}

	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return faketransport.Release{
		Tag:       "v" + codeVersion,
		Manifest:  raw,
		Signature: []byte(verify.EncodeSignature(ed25519.Sign(testPriv, raw))),
	}
}

func TestCheckNowFindsAnUpdate(t *testing.T) {
	h := newHarness(t)
	h.publish(t, nil)

	plan, err := h.updater.CheckNow(context.Background())
	if err != nil {
		t.Fatalf("CheckNow() = %v, want nil", err)
	}
	if !plan.Code {
		t.Errorf("Code = false, want true (reason: %s)", plan.Reason)
	}

	st := h.updater.Status()
	if st.LatestSeenVersion != "2026.07.19.1" {
		t.Errorf("LatestSeenVersion = %q, want 2026.07.19.1", st.LatestSeenVersion)
	}
	if st.LastCheckResult != ResultOK {
		t.Errorf("LastCheckResult = %q, want %q", st.LastCheckResult, ResultOK)
	}
	if st.Source == "" {
		t.Error("Source is empty; /health could not say where updates come from")
	}
}

// Conditional requests are what keep a fleet inside GitHub's 60-per-hour
// unauthenticated limit, so the second poll must not re-download the manifest.
func TestConditionalRequestsAvoidRefetching(t *testing.T) {
	h := newHarness(t)
	h.publish(t, nil)
	ctx := context.Background()

	if _, err := h.updater.CheckNow(ctx); err != nil {
		t.Fatal(err)
	}
	afterFirst := h.manifestFetches()

	if _, err := h.updater.CheckNow(ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.manifestFetches(); got != afterFirst {
		t.Errorf("manifest was fetched again on an unchanged feed (%d -> %d); "+
			"the ETag is not being sent or not being honoured", afterFirst, got)
	}
	st := h.updater.Status()
	if st.LastCheckResult != ResultNotModified {
		t.Errorf("LastCheckResult = %q, want %q", st.LastCheckResult, ResultNotModified)
	}
	// The feed was unchanged, but the decision must still be reported: it is
	// re-derived on every check so an embargo expiring is noticed.
	if st.Decision == "" {
		t.Error("Decision is empty after a 304; the cached manifest was not re-evaluated")
	}
}

// An embargoed release must cost nothing but a string parse.
//
// Its tag carries its date, which is all that is needed to know it is not due,
// so its manifest is never downloaded. And when the date arrives the feed has
// not changed — so a 304 must still re-select, or a staged release would wait
// for an unrelated publish that may never come.
func TestStagedReleaseIsNotFetchedUntilItsDate(t *testing.T) {
	h := newHarness(t)
	h.publish(t, func(m *release.Manifest) {
		m.CodeVersion = "2026.08.01.1"
		m.ReleasedAt = time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	})
	ctx := context.Background()

	// Before its date: not due, and not even looked at.
	h.server.SetNow(time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC))
	plan, err := h.updater.CheckNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Code {
		t.Fatalf("staged release was planned early: %s", plan.Reason)
	}
	if got := h.manifestFetches(); got != 0 {
		t.Errorf("embargoed release's manifest was downloaded %d times; "+
			"the tag date alone should have ruled it out", got)
	}

	// Its date arrives. Nothing about the feed changes, so this is a 304.
	h.server.SetNow(time.Date(2026, 8, 1, 6, 0, 0, 0, time.UTC))
	plan, err = h.updater.CheckNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Code {
		t.Errorf("staged release was not applied once its date arrived: %s", plan.Reason)
	}
	if got := h.manifestFetches(); got != 1 {
		t.Errorf("manifest fetched %d times, want exactly 1 once the release came due", got)
	}
}

// GitHub's "latest" is the most recently created release, not the highest
// version — so a hotfix published after a staged release hides it. Listing all
// releases and applying our own ordering is what keeps both discoverable.
func TestStagedReleaseSurvivesAHotfixPublishedAfterIt(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	staged := h.manifestFor(t, "2026.08.01.1", time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), nil)
	hotfix := h.manifestFor(t, "2026.07.19.1", time.Date(2026, 7, 19, 0, 0, 0, 0, time.UTC), nil)

	// Published in the order that breaks /releases/latest: staged first, then
	// the hotfix.
	h.server.SetReleases(staged, hotfix)
	h.server.SetNow(time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC))

	plan, err := h.updater.CheckNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if plan.CodeVersion.String() != "2026.07.19.1" {
		t.Fatalf("chose %s, want the hotfix 2026.07.19.1 while the other is embargoed", plan.CodeVersion)
	}

	// The staged release is still there, and becomes eligible on its date.
	h.server.SetNow(time.Date(2026, 8, 1, 6, 0, 0, 0, time.UTC))
	plan, err = h.updater.CheckNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if plan.CodeVersion.String() != "2026.08.01.1" {
		t.Errorf("chose %s on the staged release's date; it was hidden behind the hotfix", plan.CodeVersion)
	}
}

// Deleting a release is how a bad one is withdrawn, so a release vanishing from
// the feed must actually stop being installed. That requires replacing the
// cached listing wholesale rather than merging into it.
func TestWithdrawnReleaseIsNotInstalled(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	good := h.manifestFor(t, "2026.07.19.1", time.Date(2026, 7, 19, 0, 0, 0, 0, time.UTC), nil)
	bad := h.manifestFor(t, "2026.07.20.1", time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC), nil)
	h.server.SetReleases(good, bad)
	h.server.SetNow(time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC))

	plan, err := h.updater.CheckNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if plan.CodeVersion.String() != "2026.07.20.1" {
		t.Fatalf("chose %s, want the newest eligible release", plan.CodeVersion)
	}

	// The maintainer pulls it.
	h.server.SetReleases(good)

	plan, err = h.updater.CheckNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if plan.CodeVersion.String() == "2026.07.20.1" {
		t.Error("a withdrawn release is still being installed; the cached listing was merged, not replaced")
	}
	if plan.CodeVersion.String() != "2026.07.19.1" {
		t.Errorf("chose %s after the withdrawal, want the remaining 2026.07.19.1", plan.CodeVersion)
	}
}

// A release staged before a hotfix is built from older code. By version it is
// newer, so nothing in the version ordering can catch that installing it would
// revert the fix — but its build timestamp can.
func TestReleaseBuiltBeforeTheRunningVersionIsRefused(t *testing.T) {
	h := newHarness(t)
	// The running binary was built after the staged release was.
	h.updater.builtAt = time.Date(2026, 7, 25, 0, 0, 0, 0, time.UTC)

	h.publish(t, func(m *release.Manifest) {
		m.CodeVersion = "2026.08.01.1"
		m.ReleasedAt = time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		m.BuiltAt = time.Date(2026, 7, 19, 0, 0, 0, 0, time.UTC) // pre-hotfix
	})
	h.server.SetNow(time.Date(2026, 8, 1, 6, 0, 0, 0, time.UTC))

	plan, err := h.updater.CheckNow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if plan.Code {
		t.Error("installed a release built before the running version; it would revert newer code")
	}
	if !strings.Contains(plan.Reason, "re-cut") {
		t.Errorf("Reason = %q, want it to explain the release must be re-cut", plan.Reason)
	}
}

// A settled client should not re-download the same manifest on every poll.
func TestSettledClientDoesNotRefetchTheManifest(t *testing.T) {
	h := newHarness(t)
	h.publish(t, nil)
	ctx := context.Background()

	for range 3 {
		if _, err := h.updater.CheckNow(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.manifestFetches(); got != 1 {
		t.Errorf("manifest fetched %d times across three polls, want 1", got)
	}
}

// Publishing a new release must break the cache, or clients would never see it.
func TestNewReleaseInvalidatesTheCachedETag(t *testing.T) {
	h := newHarness(t)
	h.publish(t, nil)
	ctx := context.Background()

	if _, err := h.updater.CheckNow(ctx); err != nil {
		t.Fatal(err)
	}
	h.publish(t, func(m *release.Manifest) {
		m.CodeVersion = "2026.07.20.1"
		m.ReleasedAt = time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC)
	})
	h.server.SetNow(time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC))

	plan, err := h.updater.CheckNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if plan.CodeVersion.String() != "2026.07.20.1" {
		t.Errorf("CodeVersion = %s, want the newly published 2026.07.20.1", plan.CodeVersion)
	}
}

func TestCheckNowReportsNoReleaseAsNormal(t *testing.T) {
	h := newHarness(t)
	h.server.ClearRelease()

	if _, err := h.updater.CheckNow(context.Background()); err != nil {
		t.Errorf("CheckNow() = %v; an unreleased repo is an ordinary state, not a failure", err)
	}
	if st := h.updater.Status(); st.LastCheckResult != ResultNoRelease {
		t.Errorf("LastCheckResult = %q, want %q", st.LastCheckResult, ResultNoRelease)
	}
}

func TestCheckNowRecordsTransportErrors(t *testing.T) {
	h := newHarness(t)
	h.publish(t, nil)
	h.server.FailNext("/releases", http.StatusInternalServerError)

	if _, err := h.updater.CheckNow(context.Background()); err == nil {
		t.Fatal("CheckNow() = nil for a 500, want an error")
	}
	st := h.updater.Status()
	if st.LastCheckResult != ResultError {
		t.Errorf("LastCheckResult = %q, want %q", st.LastCheckResult, ResultError)
	}
	if st.LastCheckError == "" {
		t.Error("LastCheckError is empty; an operator could not tell why the check failed")
	}
}

// Rate limiting deserves an error that says what to do about it.
func TestRateLimitIsReportedActionably(t *testing.T) {
	h := newHarness(t)
	h.publish(t, nil)
	h.server.FailNext("/releases", http.StatusForbidden)

	_, err := h.updater.CheckNow(context.Background())
	if err == nil {
		t.Fatal("CheckNow() = nil for a 403, want an error")
	}
	if !strings.Contains(err.Error(), "rate limited") {
		t.Errorf("error = %v, want it to name rate limiting", err)
	}
	if !strings.Contains(err.Error(), "check_interval") {
		t.Errorf("error = %v, want it to suggest a remedy", err)
	}
}

// Failing closed on a missing Date header is a deliberate choice: silently
// falling back to the local clock would reintroduce exactly the skew problem
// the server-time design exists to eliminate.
func TestMissingDateHeaderFailsClosed(t *testing.T) {
	h := newHarness(t)
	h.publish(t, nil)
	h.server.SuppressDate(true)

	_, err := h.updater.CheckNow(context.Background())
	if err == nil {
		t.Fatal("CheckNow() = nil with no Date header, want an error")
	}
	if !strings.Contains(err.Error(), "local clock") {
		t.Errorf("error = %v, want it to explain the refusal to use the local clock", err)
	}
}

func TestRejectedReleaseIsSurfacedOnStatus(t *testing.T) {
	h := newHarness(t)
	raw := h.publish(t, nil)
	// Re-publish the same manifest under a signature from an untrusted key.
	_, rogue, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	h.server.SetRelease("v2026.07.19.1", raw, []byte(verify.EncodeSignature(ed25519.Sign(rogue, raw))))

	if _, err := h.updater.CheckNow(context.Background()); err == nil {
		t.Fatal("CheckNow() = nil for an untrusted signature, want an error")
	}
	st := h.updater.Status()
	if !strings.Contains(st.LastCheckError, "signature") {
		t.Errorf("LastCheckError = %q, want it to name the signature failure", st.LastCheckError)
	}
}

// A rejected release must not be re-downloaded on every poll: a hostile feed
// would otherwise cost bandwidth indefinitely.
func TestRejectedReleaseIsNotRefetched(t *testing.T) {
	h := newHarness(t)
	raw := h.publish(t, nil)
	_, rogue, _ := ed25519.GenerateKey(nil)
	h.server.SetRelease("v2026.07.19.1", raw, []byte(verify.EncodeSignature(ed25519.Sign(rogue, raw))))
	ctx := context.Background()

	_, _ = h.updater.CheckNow(ctx)
	afterFirst := h.manifestFetches()
	_, _ = h.updater.CheckNow(ctx)

	if got := h.manifestFetches(); got != afterFirst {
		t.Errorf("a rejected release was refetched (%d -> %d)", afterFirst, got)
	}
}

func TestRunPollsOnTheConfiguredIntervalWithJitter(t *testing.T) {
	h := newHarness(t)
	h.publish(t, nil)

	// Stop the loop after a handful of cycles.
	const cycles = 5
	ctx, cancel := context.WithCancel(context.Background())
	h.fake.OnWake(func(n int) error {
		if n >= cycles {
			cancel()
		}
		return nil
	})

	h.updater.Run(ctx)

	slept := h.fake.Slept()
	if len(slept) < cycles {
		t.Fatalf("loop slept %d times, want at least %d", len(slept), cycles)
	}

	// The first delay is short so a freshly started client does not sit on a
	// stale version for a full interval.
	if slept[0] > time.Minute {
		t.Errorf("first delay = %s, want a short initial check", slept[0])
	}

	// Subsequent delays are the interval ± jitter, and must actually vary —
	// identical delays across the fleet are the thundering herd this prevents.
	base, spread := time.Hour, 10*time.Minute
	distinct := map[time.Duration]bool{}
	for _, d := range slept[1:] {
		if d < base-spread || d > base+spread {
			t.Errorf("delay %s outside %s ± %s", d, base, spread)
		}
		distinct[d] = true
	}
	if len(distinct) < 2 {
		t.Error("every poll delay was identical; jitter is not being applied")
	}
}

func TestRunBacksOffOnFailure(t *testing.T) {
	h := newHarness(t)
	h.publish(t, nil)
	h.server.Close() // every request now fails

	ctx, cancel := context.WithCancel(context.Background())
	h.fake.OnWake(func(n int) error {
		if n >= 4 {
			cancel()
		}
		return nil
	})
	h.updater.Run(ctx)

	slept := h.fake.Slept()
	if len(slept) < 4 {
		t.Fatalf("loop slept %d times, want at least 4", len(slept))
	}
	// Retries stay well under the normal interval, and grow.
	for i, d := range slept[1:] {
		if d > time.Hour {
			t.Errorf("backoff delay %d = %s, want less than the poll interval", i, d)
		}
	}
	if slept[len(slept)-1] <= slept[1] {
		t.Errorf("backoff did not grow: %s then %s", slept[1], slept[len(slept)-1])
	}
}

func TestRunIsInertWhenUpdatesDisabled(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.UpdatesEnabled = false })
	h.publish(t, nil)

	// Returns immediately rather than polling; a live context would otherwise
	// hang here.
	h.updater.Run(context.Background())

	if h.server.Requests("/releases/latest") != 0 {
		t.Error("the release feed was polled with updates disabled")
	}
	if st := h.updater.Status(); st.Enabled {
		t.Error("Status.Enabled = true with updates disabled")
	}
}
