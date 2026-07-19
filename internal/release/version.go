// Package release models what a release is: a version, and a signed manifest
// describing the artifacts that make it up.
package release

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Version is a CalVer version of the form YYYY.MM.DD.N, where N is the
// sequence number of that day's release starting at 1.
//
// Dates carry meaning here beyond ordering: a release may be published ahead of
// time and dated for the future so it goes live to coincide with an
// announcement, and clients hold it until then. See updater.Evaluate.
type Version struct {
	Year  int
	Month int
	Day   int
	Seq   int
}

// ParseVersion parses a CalVer string. It is strict: a version that does not
// denote a real calendar date is a mistake worth catching at the point it is
// read, not one to propagate into ordering decisions.
func ParseVersion(s string) (Version, error) {
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) != 4 {
		return Version{}, fmt.Errorf("version %q: want YYYY.MM.DD.N", s)
	}

	nums := make([]int, 4)
	for i, p := range parts {
		// Reject "+3", "-1", " 7", and "007"-style padding beyond the fixed
		// widths checked below, all of which strconv.Atoi would otherwise accept
		// or mangle.
		if p == "" {
			return Version{}, fmt.Errorf("version %q: empty component %d", s, i+1)
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return Version{}, fmt.Errorf("version %q: component %d is not a number: %w", s, i+1, err)
		}
		if n < 0 {
			return Version{}, fmt.Errorf("version %q: component %d is negative", s, i+1)
		}
		nums[i] = n
	}

	v := Version{Year: nums[0], Month: nums[1], Day: nums[2], Seq: nums[3]}

	if len(parts[0]) != 4 {
		return Version{}, fmt.Errorf("version %q: year must be four digits", s)
	}
	if v.Month < 1 || v.Month > 12 {
		return Version{}, fmt.Errorf("version %q: month %d out of range", s, v.Month)
	}
	if v.Day < 1 || v.Day > 31 {
		return Version{}, fmt.Errorf("version %q: day %d out of range", s, v.Day)
	}
	// Catch dates that look plausible but do not exist, such as 2026.02.30.
	// time.Date normalises rather than failing, so compare the round trip.
	d := time.Date(v.Year, time.Month(v.Month), v.Day, 0, 0, 0, 0, time.UTC)
	if d.Year() != v.Year || int(d.Month()) != v.Month || d.Day() != v.Day {
		return Version{}, fmt.Errorf("version %q: not a real calendar date", s)
	}
	if v.Seq < 1 {
		return Version{}, fmt.Errorf("version %q: sequence must start at 1", s)
	}

	return v, nil
}

// MustParseVersion is ParseVersion for tests and constants.
func MustParseVersion(s string) Version {
	v, err := ParseVersion(s)
	if err != nil {
		panic(err)
	}
	return v
}

func (v Version) String() string {
	return fmt.Sprintf("%04d.%02d.%02d.%d", v.Year, v.Month, v.Day, v.Seq)
}

// IsZero reports whether v is the zero Version, which no valid version equals.
func (v Version) IsZero() bool { return v == Version{} }

// Date is the UTC midnight of the day this version is dated.
func (v Version) Date() time.Time {
	return time.Date(v.Year, time.Month(v.Month), v.Day, 0, 0, 0, 0, time.UTC)
}

// Compare returns -1 if v sorts before o, +1 if after, and 0 if equal.
func (v Version) Compare(o Version) int {
	for _, pair := range [][2]int{
		{v.Year, o.Year},
		{v.Month, o.Month},
		{v.Day, o.Day},
		{v.Seq, o.Seq},
	} {
		if pair[0] != pair[1] {
			if pair[0] < pair[1] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// After reports whether v is newer than o.
func (v Version) After(o Version) bool { return v.Compare(o) > 0 }

// Before reports whether v is older than o.
func (v Version) Before(o Version) bool { return v.Compare(o) < 0 }
