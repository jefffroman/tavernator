package wordlist

import (
	"errors"
	"strings"
	"testing"
)

func valid() *Lists {
	return &Lists{
		Schema:     SchemaMin,
		Version:    "2026.07.19.1",
		Adjectives: []string{"Rusty"},
		Nouns:      []string{"Tankard"},
	}
}

func TestValidateAcceptsWellFormedLists(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}
}

func TestValidateRejectsMalformedLists(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Lists)
		wantErr string
	}{
		{"schema too low", func(l *Lists) { l.Schema = 0 }, "unsupported word list schema"},
		{"schema too high", func(l *Lists) { l.Schema = SchemaMax + 1 }, "unsupported word list schema"},
		{"missing version", func(l *Lists) { l.Version = "" }, "version is required"},
		{"blank version", func(l *Lists) { l.Version = "   " }, "version is required"},
		{"no adjectives", func(l *Lists) { l.Adjectives = nil }, "adjectives is empty"},
		{"no nouns", func(l *Lists) { l.Nouns = []string{} }, "nouns is empty"},
		{"blank adjective", func(l *Lists) { l.Adjectives = []string{"Rusty", "  "} }, "adjectives[1] is blank"},
		{"blank noun", func(l *Lists) { l.Nouns = []string{""} }, "nouns[0] is blank"},
		{"invalid utf8", func(l *Lists) { l.Nouns = []string{"\xff\xfe"} }, "not valid UTF-8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := valid()
			tt.mutate(l)
			err := l.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Validate() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

// The updater distinguishes "this data is for a newer binary" (skip quietly)
// from "this data is broken" (reject and report), so the schema error must stay
// identifiable through wrapping.
func TestUnsupportedSchemaIsIdentifiable(t *testing.T) {
	l := valid()
	l.Schema = SchemaMax + 1
	if err := l.Validate(); !errors.Is(err, ErrUnsupportedSchema) {
		t.Errorf("Validate() = %v, want errors.Is(err, ErrUnsupportedSchema)", err)
	}
}

func TestParseRejectsInvalidJSON(t *testing.T) {
	if _, err := Parse([]byte("{not json")); err == nil {
		t.Error("Parse() = nil error for malformed JSON, want an error")
	}
}

// Adding an optional field should not require a schema bump: one data release
// has to serve a fleet running mixed code versions.
func TestParseToleratesUnknownFields(t *testing.T) {
	in := []byte(`{
		"schema": 1,
		"version": "2026.07.19.1",
		"adjectives": ["Rusty"],
		"nouns": ["Tankard"],
		"future_field": {"added": "by a later release"}
	}`)
	l, err := Parse(in)
	if err != nil {
		t.Fatalf("Parse() = %v, want nil", err)
	}
	if l.Version != "2026.07.19.1" {
		t.Errorf("Version = %q, want %q", l.Version, "2026.07.19.1")
	}
}

func TestCombinations(t *testing.T) {
	l := &Lists{Adjectives: []string{"a", "b", "c"}, Nouns: []string{"x", "y"}}
	if got, want := l.Combinations(), 6; got != want {
		t.Errorf("Combinations() = %d, want %d", got, want)
	}
}

// The embedded lists are the last-resort fallback: if they are broken, a client
// whose data file is corrupt has nothing left to fall back to. This test is the
// only thing standing between a typo and that outcome.
func TestEmbeddedDefaultsAreValid(t *testing.T) {
	l, err := Defaults()
	if err != nil {
		t.Fatalf("Defaults() = %v, want nil", err)
	}
	if l.Combinations() < 100 {
		t.Errorf("embedded lists yield only %d combinations, want a memorable variety", l.Combinations())
	}
}

func TestStoreSwapReturnsPrevious(t *testing.T) {
	first := valid()
	s := NewStore(first)
	if s.Load() != first {
		t.Error("Load() did not return the lists the Store was built with")
	}

	second := valid()
	second.Version = "2026.08.01.1"
	if prev := s.Swap(second); prev != first {
		t.Error("Swap() did not return the previous lists")
	}
	if s.Load() != second {
		t.Error("Load() did not return the swapped-in lists")
	}
}
