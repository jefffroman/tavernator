package updater

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jefffroman/tavernator/internal/clock"
	"github.com/jefffroman/tavernator/internal/config"
	"github.com/jefffroman/tavernator/internal/install"
	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/verify"
	"github.com/jefffroman/tavernator/internal/version"
	"github.com/jefffroman/tavernator/internal/wordlist"
)

// Backoff bounds for a failing release feed. The floor keeps a transient blip
// from costing an entire poll interval; the ceiling keeps a prolonged outage
// from turning into a busy loop against someone else's server.
const (
	minBackoff = 30 * time.Second
	maxBackoff = 30 * time.Minute
)

// Result classifies the outcome of one poll, for /health.
const (
	ResultOK          = "ok"
	ResultNotModified = "not_modified"
	ResultNoRelease   = "no_release"
	ResultError       = "error"
)

// Status is the update subsystem's state, as reported on /health. When a client
// in the field is stuck on an old version, this is what makes it possible to
// find out why without shell access.
type Status struct {
	Enabled bool   `json:"enabled"`
	Source  string `json:"source"`

	LastCheckAt     string `json:"last_check_at,omitempty"`
	LastCheckResult string `json:"last_check_result,omitempty"`
	LastCheckError  string `json:"last_check_error,omitempty"`
	Checks          int    `json:"checks"`

	ServerTime string `json:"server_time,omitempty"`

	LatestSeenVersion string `json:"latest_seen_version,omitempty"`
	LatestSeenData    string `json:"latest_seen_data_version,omitempty"`

	// Decision is the outcome of the last evaluation in plain words: what will
	// happen, or why nothing will.
	Decision string `json:"decision,omitempty"`

	LastUpdateError string `json:"last_update_error,omitempty"`
}

// Options configures an Updater.
type Options struct {
	Config   config.Config
	Source   release.Source
	Verifier verify.Verifier
	Clock    clock.Clock
	Logger   *slog.Logger

	// Versions reports what this client is currently running. It is a function
	// rather than a value because the data version changes underneath us when
	// word lists are hot-reloaded.
	Versions func() (code, data release.Version)

	// DataSchemaMin and DataSchemaMax bound the word list schemas this binary
	// can parse.
	DataSchemaMin int
	DataSchemaMax int

	// Blacklist reports versions that have already failed to start, and how
	// often. Populated from probation state in Phase 7.
	Blacklist func() map[string]int

	// Rand seeds poll jitter. Nil seeds randomly, which is what production
	// wants: the entire point is that clients do not agree on when to poll.
	Rand *rand.Rand

	// Installer performs the filesystem swap. Nil makes the updater
	// report-only, which is what happens when the install directory is not
	// writable — the client still says what it *would* install on /health.
	Installer *install.Installer

	// Restarter replaces the process after a code update. Nil means the new
	// version takes effect at next launch instead.
	Restarter Restarter

	// Store, if set, receives hot-reloaded word lists.
	Store *wordlist.Store
}

// Updater polls the release feed and decides what to do about what it finds.
type Updater struct {
	cfg      config.Config
	src      release.Source
	verifier verify.Verifier
	clock    clock.Clock
	log      *slog.Logger
	versions func() (code, data release.Version)
	dataMin  int
	dataMax  int
	blocked  func() map[string]int

	installer *install.Installer
	restarter Restarter
	store     *wordlist.Store

	// applying is the in-process single-flight guard for Apply.
	applying atomic.Bool

	// rnd is only ever touched from the polling goroutine.
	rnd     *rand.Rand
	backoff time.Duration

	mu     sync.Mutex
	status Status
	etag   string
	// cachedRaw and cachedSig are the manifest the ETag refers to, retained so a
	// 304 can be re-evaluated against a fresh server time.
	cachedRaw []byte
	cachedSig []byte
}

// New returns an Updater.
func New(opts Options) (*Updater, error) {
	if opts.Source == nil {
		return nil, errors.New("updater: a release source is required")
	}
	if opts.Verifier == nil {
		return nil, errors.New("updater: a verifier is required")
	}
	if opts.Versions == nil {
		return nil, errors.New("updater: a versions function is required")
	}
	if opts.Clock == nil {
		opts.Clock = clock.Real{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Rand == nil {
		opts.Rand = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	}
	if opts.Blacklist == nil {
		opts.Blacklist = func() map[string]int { return nil }
	}

	return &Updater{
		cfg:      opts.Config,
		src:      opts.Source,
		verifier: opts.Verifier,
		clock:    opts.Clock,
		log:      opts.Logger,
		versions: opts.Versions,
		dataMin:  opts.DataSchemaMin,
		dataMax:  opts.DataSchemaMax,
		blocked:  opts.Blacklist,

		installer: opts.Installer,
		restarter: opts.Restarter,
		store:     opts.Store,

		rnd: opts.Rand,
		status: Status{
			Enabled: opts.Config.UpdatesEnabled,
			Source:  opts.Source.String(),
		},
	}, nil
}

// Status returns a snapshot of the update state.
func (u *Updater) Status() Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.status
}

// Run polls until ctx is cancelled.
//
// The first check is deliberately soon after start rather than a full interval
// away: a client that has just been updated should discover a follow-up fix
// quickly, and a freshly installed one should not sit on a stale version for an
// hour.
func (u *Updater) Run(ctx context.Context) {
	if !u.cfg.UpdatesEnabled {
		u.log.Info("self-update is disabled by config")
		return
	}

	delay := u.initialDelay()
	for {
		if err := u.clock.Sleep(ctx, delay); err != nil {
			return
		}
		if ctx.Err() != nil {
			return
		}

		plan, err := u.CheckNow(ctx)
		if err != nil {
			// Only a failed *check* backs off. The feed being unreachable is
			// transient and worth retrying sooner than a full interval.
			delay = u.nextBackoff()
			u.log.Warn("update check failed", "error", err, "retry_in", delay)
			continue
		}

		u.backoff = 0
		delay = u.intervalDelay()

		if !plan.Any() {
			continue
		}
		if err := u.Apply(ctx, plan); err != nil {
			// Deliberately no backoff here. A rejected artifact, a failed
			// self-check, or a read-only install directory will not resolve
			// itself in thirty seconds, and retrying hard would hammer the
			// release host to no purpose. Repeatedly bad releases are handled by
			// the blacklist rather than by retry timing.
			u.log.Warn("update could not be applied", "error", err, "version", plan.CodeVersion)
		}
	}
}

// CheckAndApply polls and, if the plan calls for it, installs.
//
// On a successful code update this does not return: the process has been
// replaced.
func (u *Updater) CheckAndApply(ctx context.Context) (Plan, error) {
	plan, err := u.CheckNow(ctx)
	if err != nil || !plan.Any() {
		return plan, err
	}
	return plan, u.Apply(ctx, plan)
}

// CheckNow performs a single poll and evaluation, returning the resulting plan.
//
// It is exported so the admin endpoint and the integration tests can force a
// check instead of waiting out a poll interval — which is what keeps the
// end-to-end update test deterministic rather than timing-dependent.
func (u *Updater) CheckNow(ctx context.Context) (Plan, error) {
	u.mu.Lock()
	etag := u.etag
	u.mu.Unlock()

	snap, err := u.src.Latest(ctx, release.Query{ETag: etag})
	now := u.clock.Now()

	switch {
	case errors.Is(err, release.ErrNoRelease):
		u.record(func(s *Status) {
			s.LastCheckAt = format(now)
			s.LastCheckResult = ResultNoRelease
			s.LastCheckError = ""
			s.Checks++
			s.Decision = "no release has been published yet"
		})
		return Plan{Reason: "no release published"}, nil

	case err != nil:
		u.record(func(s *Status) {
			s.LastCheckAt = format(now)
			s.LastCheckResult = ResultError
			s.LastCheckError = err.Error()
			s.Checks++
		})
		return Plan{}, err
	}

	if snap.NotModified {
		// An unchanged feed is not the same as an unchanged decision.
		//
		// A release held under embargo becomes eligible purely because time
		// passed — the feed does not change when its date arrives. Returning
		// early here would leave a staged release unapplied until some
		// *unrelated* release happened to be published, which could be never.
		// So re-evaluate the cached manifest against the new server time. It
		// costs nothing: the bytes are already in hand and their signature is
		// re-checked as part of evaluating them.
		raw, sig := u.cached()
		if raw == nil {
			u.record(func(s *Status) {
				s.LastCheckAt = format(now)
				s.LastCheckResult = ResultNotModified
				s.LastCheckError = ""
				s.ServerTime = format(snap.ServerTime)
				s.Checks++
			})
			return Plan{Reason: "release feed unchanged"}, nil
		}
		snap.Raw, snap.Signature = raw, sig
	}

	code, data := u.versions()
	plan, evalErr := Evaluate(u.verifier, Inputs{
		Raw:           snap.Raw,
		Sig:           snap.Signature,
		ServerTime:    snap.ServerTime,
		RunningCode:   code,
		RunningData:   data,
		Platform:      version.Platform(),
		DataSchemaMin: u.dataMin,
		DataSchemaMax: u.dataMax,
		Blacklist:     u.blocked(),
		MaxAttempts:   u.cfg.MaxUpdateAttempts,
	})

	u.record(func(s *Status) {
		s.LastCheckAt = format(now)
		s.Checks++
		s.ServerTime = format(snap.ServerTime)
		if evalErr != nil {
			s.LastCheckResult = ResultError
			s.LastCheckError = evalErr.Error()
			s.Decision = plan.Reason
			return
		}
		// Report what the *feed* did, not what the evaluation concluded: an
		// operator diagnosing polling needs to know whether requests are
		// actually costing a download. The decision is reported separately, and
		// is kept fresh even on a 304.
		s.LastCheckResult = ResultOK
		if snap.NotModified {
			s.LastCheckResult = ResultNotModified
		}
		s.LastCheckError = ""
		s.Decision = plan.Reason
		if plan.Manifest != nil {
			s.LatestSeenVersion = plan.CodeVersion.String()
			s.LatestSeenData = plan.DataVersion.String()
		}
	})

	if evalErr != nil {
		// A rejected release is not a transport failure: the feed answered, and
		// the answer was refused. Remember the ETag anyway so a hostile or
		// broken release is not re-downloaded on every single poll.
		u.remember(snap.ETag, snap.Raw, snap.Signature)
		u.log.Warn("release rejected", "error", evalErr, "tag", snap.Tag)
		return plan, evalErr
	}

	u.remember(snap.ETag, snap.Raw, snap.Signature)
	u.log.Info("release evaluated",
		"tag", snap.Tag,
		"code_version", plan.CodeVersion,
		"data_version", plan.DataVersion,
		"decision", plan.Reason,
	)
	return plan, nil
}

// remember stores the ETag and the manifest bytes it refers to, so a later 304
// can be re-evaluated without refetching.
func (u *Updater) remember(etag string, raw, sig []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.etag = etag
	u.cachedRaw, u.cachedSig = raw, sig
}

func (u *Updater) cached() (raw, sig []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.cachedRaw, u.cachedSig
}

func (u *Updater) record(mutate func(*Status)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	mutate(&u.status)
}

// There are two distinct kinds of jitter here, and conflating them produces
// nonsense — a ±10m spread applied to a 5s delay, or to a 30s retry.
//
//   - Fleet spread (CheckJitter) is absolute and user-configurable. It exists so
//     clients deployed together do not converge on the same poll schedule and
//     hit the release host in the same second.
//   - Proportional jitter is a fraction of a short delay, used where the
//     magnitude of the delay is what matters and the spread only needs to break
//     up synchronisation.

// initialDelay is the wait before the first check. It is short on purpose: a
// client that has just been installed or restarted should not sit on a stale
// version for a whole interval. The spread is capped so "shortly after start"
// stays true no matter how large CheckJitter is configured.
func (u *Updater) initialDelay() time.Duration {
	const base = 5 * time.Second
	const maxInitialSpread = time.Minute

	spread := min(u.cfg.CheckJitter.Duration(), maxInitialSpread)
	if spread <= 0 {
		return base
	}
	return base + time.Duration(u.rnd.Int64N(int64(spread)))
}

// intervalDelay is the normal poll period, spread across the fleet.
func (u *Updater) intervalDelay() time.Duration {
	base := u.cfg.CheckInterval.Duration()
	spread := u.cfg.CheckJitter.Duration()
	if spread <= 0 {
		return base
	}
	// Uniform in [-spread, +spread]. Config validation guarantees
	// spread < base, so this stays positive.
	return base + time.Duration(u.rnd.Int64N(int64(2*spread))) - spread
}

// nextBackoff grows the retry delay after a failure, jittered by a quarter so a
// release host coming back up is not hit by the whole fleet at once.
func (u *Updater) nextBackoff() time.Duration {
	if u.backoff == 0 {
		u.backoff = minBackoff
	} else {
		u.backoff = min(u.backoff*2, maxBackoff)
	}
	quarter := u.backoff / 4
	return u.backoff - quarter + time.Duration(u.rnd.Int64N(int64(2*quarter)+1))
}

func format(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
