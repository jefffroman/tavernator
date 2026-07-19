// Package updater decides whether to update and carries it out.
//
// The decision is separated from the doing on purpose. Evaluate is a pure
// function over explicit inputs — no clock, no network, no filesystem — so
// every security gate can be tested exhaustively without a fixture. Everything
// that can fail in an interesting way lives here; apply.go only executes an
// already-made decision.
package updater

import (
	"fmt"
	"time"

	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/verify"
)

// Inputs is everything Evaluate needs to reach a decision.
type Inputs struct {
	// Raw is the exact manifest bytes as served, and Sig the detached
	// signature over them. Raw is kept unparsed until the signature checks out.
	Raw []byte
	Sig []byte

	// ServerTime comes from the release server's HTTP Date header, never the
	// local clock. A client whose clock is wrong — dead CMOS battery, a laptop
	// restored from an image, a deliberately skewed VM — would otherwise either
	// install a release before its embargo lifts or refuse every release
	// forever. The server's clock is the one both sides can agree on.
	ServerTime time.Time

	RunningCode release.Version
	RunningData release.Version

	// RunningBuiltAt is when the running binary was built. Zero means unknown,
	// which disables the build-regression gate rather than failing it.
	RunningBuiltAt time.Time

	// Platform is version.Platform(), the "GOOS/GOARCH" manifest key.
	Platform string

	// DataSchemaMin and DataSchemaMax bound the word list schemas this binary
	// can parse.
	DataSchemaMin int
	DataSchemaMax int

	// Blacklist maps a version string to how many times it has failed to start.
	// MaxAttempts is the threshold past which a version is never retried.
	Blacklist   map[string]int
	MaxAttempts int
}

// Plan is the decision.
//
// A Plan with neither Code nor Data set is the normal, expected outcome: it
// means there is nothing to do, and Reason says why. Rejections that matter for
// operator attention — a refused downgrade, a blacklisted version — are also
// Plans, not errors, because they are policy working as intended.
type Plan struct {
	Code bool
	Data bool

	Manifest *release.Manifest

	CodeVersion  release.Version
	DataVersion  release.Version
	CodeArtifact release.Artifact
	DataArtifact release.Artifact

	// Reason is human-readable and surfaces on /health.
	Reason string
}

// Any reports whether the plan calls for any action.
func (p Plan) Any() bool { return p.Code || p.Data }

// Evaluate applies the release policy gates in order and returns what, if
// anything, should be installed.
//
// An error means the release material is untrustworthy or unusable: a bad
// signature, a malformed manifest, a schema from the future. Those are worth
// reporting loudly. Everything else is a Plan with a Reason.
func Evaluate(v verify.Verifier, in Inputs) (Plan, error) {
	// Gate 1: signature, over the raw bytes, before anything looks at them.
	// Every later gate reads fields from the manifest and is therefore only as
	// trustworthy as this check. Parsing first would mean running a JSON decoder
	// over attacker-controlled input to decide whether to trust that input.
	if err := v.Manifest(in.Raw, in.Sig); err != nil {
		return Plan{Reason: "manifest signature rejected"}, err
	}

	// Gate 2: parse and validate. Only now are these bytes known to be ours.
	m, err := release.ParseManifest(in.Raw)
	if err != nil {
		return Plan{Reason: "manifest could not be parsed"}, err
	}

	codeVer, dataVer, err := m.Versions()
	if err != nil {
		return Plan{Reason: "manifest versions could not be parsed"}, err
	}

	plan := Plan{Manifest: m, CodeVersion: codeVer, DataVersion: dataVer}

	// Gate 3: embargo. A release may be published early and dated forward so it
	// goes live with an announcement; until its day arrives, clients hold it.
	// Compared at day granularity, which is the resolution CalVer expresses.
	serverDay := truncateToDay(in.ServerTime)
	if truncateToDay(m.ReleasedAt).After(serverDay) {
		plan.Reason = fmt.Sprintf("release %s is staged for %s, server date is %s",
			codeVer, m.ReleasedAt.UTC().Format(time.DateOnly), serverDay.Format(time.DateOnly))
		return plan, nil
	}
	// The version string is itself a date, so a manifest whose version is dated
	// beyond its own release date is inconsistent; hold it on the later of the
	// two rather than trusting whichever is more permissive.
	if codeVer.Date().After(serverDay) {
		plan.Reason = fmt.Sprintf("release %s is dated ahead of the server date %s",
			codeVer, serverDay.Format(time.DateOnly))
		return plan, nil
	}

	// Gate 4: blacklist. A version that has already failed to start the maximum
	// number of times is never retried. Without this the client reinstalls the
	// same broken release on every poll, forever.
	if attempts := in.Blacklist[codeVer.String()]; in.MaxAttempts > 0 && attempts >= in.MaxAttempts {
		plan.Reason = fmt.Sprintf("release %s previously failed to start %d times and will not be retried",
			codeVer, attempts)
		return plan, nil
	}

	// Gate 5: build regression. A release staged for a future date is built
	// before it ships, so a hotfix published during the embargo window is
	// lower-versioned but newer-built. Installing the staged release on its date
	// would silently revert the fix, and no version comparison can catch that —
	// by version it really is newer.
	//
	// This is ultimately a release-engineering error, and the remedy is to
	// re-cut the staged release with the fix merged. Detecting it here turns a
	// silent regression into a loud refusal that says so.
	if !in.RunningBuiltAt.IsZero() && m.BuiltAt.Before(in.RunningBuiltAt) {
		plan.Reason = fmt.Sprintf(
			"release %s was built %s, before the running version was built %s; "+
				"it would revert newer code and must be re-cut",
			codeVer, m.BuiltAt.UTC().Format(time.RFC3339), in.RunningBuiltAt.UTC().Format(time.RFC3339))
		return plan, nil
	}

	// Gate 6: downgrade. Refusing older versions stops a replay of an old,
	// validly signed release carrying a known vulnerability. Signatures alone do
	// not help here: the old manifest's signature is genuine.
	switch codeVer.Compare(in.RunningCode) {
	case -1:
		plan.Reason = fmt.Sprintf("refusing downgrade from %s to %s", in.RunningCode, codeVer)
		return plan, nil
	case 0:
		// Same code. Data may still have moved.
	default:
		// Gate 7: platform. A newer release that does not ship a build for this
		// OS/arch is not an error — it may simply not target us yet.
		art, ok := m.CodeFor(in.Platform)
		if !ok {
			plan.Reason = fmt.Sprintf("release %s ships no artifact for %s", codeVer, in.Platform)
		} else {
			plan.Code = true
			plan.CodeArtifact = art
		}
	}

	// Gate 8: data. The word lists are versioned independently of the binary, so
	// a data-only release is applied without a restart.
	if dataVer.After(in.RunningData) {
		switch {
		case m.DataSchema < in.DataSchemaMin:
			plan.Reason = appendReason(plan.Reason, fmt.Sprintf(
				"word list schema %d is older than this binary supports (%d)", m.DataSchema, in.DataSchemaMin))
		case m.DataSchema > in.DataSchemaMax:
			// Data written for a newer binary. Taking it alone would hand this
			// process a file it cannot parse. It is still correct to install
			// alongside the code update, because the new binary reads it at
			// startup — that is the ordering apply.go relies on.
			if plan.Code {
				plan.Data = true
				plan.DataArtifact = m.Data
			} else {
				plan.Reason = appendReason(plan.Reason, fmt.Sprintf(
					"word list schema %d needs a newer binary", m.DataSchema))
			}
		default:
			plan.Data = true
			plan.DataArtifact = m.Data
		}
	}

	if plan.Reason == "" {
		plan.Reason = describe(plan, in)
	}
	return plan, nil
}

func describe(p Plan, in Inputs) string {
	switch {
	case p.Code && p.Data:
		return fmt.Sprintf("update %s -> %s with word lists %s -> %s",
			in.RunningCode, p.CodeVersion, in.RunningData, p.DataVersion)
	case p.Code:
		return fmt.Sprintf("update %s -> %s", in.RunningCode, p.CodeVersion)
	case p.Data:
		return fmt.Sprintf("update word lists %s -> %s", in.RunningData, p.DataVersion)
	default:
		return fmt.Sprintf("up to date at %s with word lists %s", in.RunningCode, in.RunningData)
	}
}

func appendReason(existing, add string) string {
	if existing == "" {
		return add
	}
	return existing + "; " + add
}

// truncateToDay reduces t to UTC midnight. Comparing at day granularity matches
// the resolution CalVer expresses, and avoids an off-by-one where a release
// dated today but timestamped later today would be held until tomorrow.
func truncateToDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
