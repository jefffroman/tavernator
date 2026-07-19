package release

import (
	"strings"
	"testing"
	"time"
)

func TestParseVersionAcceptsValid(t *testing.T) {
	v, err := ParseVersion("2026.07.19.3")
	if err != nil {
		t.Fatalf("ParseVersion() = %v, want nil", err)
	}
	want := Version{Year: 2026, Month: 7, Day: 19, Seq: 3}
	if v != want {
		t.Errorf("ParseVersion() = %+v, want %+v", v, want)
	}
	if got := v.String(); got != "2026.07.19.3" {
		t.Errorf("String() = %q, want round trip", got)
	}
}

func TestParseVersionRejectsInvalid(t *testing.T) {
	tests := []struct {
		in, wantErr string
	}{
		{"", "want YYYY.MM.DD.N"},
		{"2026.07.19", "want YYYY.MM.DD.N"},
		{"2026.07.19.1.2", "want YYYY.MM.DD.N"},
		{"v2026.07.19.1", "not a number"},
		{"2026.07.19.x", "not a number"},
		{"2026..19.1", "empty component"},
		{"26.07.19.1", "four digits"},
		{"2026.13.01.1", "month 13 out of range"},
		{"2026.00.01.1", "month 0 out of range"},
		{"2026.07.32.1", "day 32 out of range"},
		{"2026.07.00.1", "day 0 out of range"},
		{"2026.02.30.1", "not a real calendar date"},
		{"2025.02.29.1", "not a real calendar date"},
		{"2026.07.19.0", "sequence must start at 1"},
		{"2026.07.19.-1", "negative"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			_, err := ParseVersion(tt.in)
			if err == nil {
				t.Fatalf("ParseVersion(%q) = nil, want error containing %q", tt.in, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("ParseVersion(%q) = %v, want error containing %q", tt.in, err, tt.wantErr)
			}
		})
	}
}

// 2024 is a leap year, so this date exists and must be accepted; the test above
// asserts the non-leap counterpart is rejected.
func TestParseVersionAcceptsLeapDay(t *testing.T) {
	if _, err := ParseVersion("2024.02.29.1"); err != nil {
		t.Errorf("ParseVersion(2024.02.29.1) = %v, want nil", err)
	}
}

func TestCompareOrdersByDateThenSequence(t *testing.T) {
	ordered := []string{
		"2025.12.31.1",
		"2026.01.01.1",
		"2026.07.18.1",
		"2026.07.19.1",
		"2026.07.19.2",
		"2026.07.19.10", // sequence is numeric, not lexical
		"2026.08.01.1",
		"2027.01.01.1",
	}
	for i := range len(ordered) - 1 {
		a, b := MustParseVersion(ordered[i]), MustParseVersion(ordered[i+1])
		if a.Compare(b) != -1 {
			t.Errorf("%s.Compare(%s) = %d, want -1", a, b, a.Compare(b))
		}
		if b.Compare(a) != 1 {
			t.Errorf("%s.Compare(%s) = %d, want 1", b, a, b.Compare(a))
		}
		if !b.After(a) || !a.Before(b) {
			t.Errorf("After/Before disagree with Compare for %s vs %s", a, b)
		}
	}
}

func TestCompareEqual(t *testing.T) {
	v := MustParseVersion("2026.07.19.1")
	if v.Compare(v) != 0 {
		t.Errorf("Compare(self) = %d, want 0", v.Compare(v))
	}
	if v.After(v) || v.Before(v) {
		t.Error("a version is After or Before itself")
	}
}

func TestDateIsUTCMidnight(t *testing.T) {
	got := MustParseVersion("2026.07.19.4").Date()
	want := time.Date(2026, 7, 19, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Date() = %s, want %s", got, want)
	}
	// Sequence must not leak into the date, or same-day releases would compare
	// as different days in the embargo gate.
	if !MustParseVersion("2026.07.19.1").Date().Equal(got) {
		t.Error("Date() varies with sequence number")
	}
}

func TestIsZero(t *testing.T) {
	if !(Version{}).IsZero() {
		t.Error("zero Version reports IsZero() = false")
	}
	if MustParseVersion("2026.07.19.1").IsZero() {
		t.Error("a real version reports IsZero() = true")
	}
}
