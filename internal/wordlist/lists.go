// Package wordlist models the data artifact: the adjective and noun tables the
// generator draws from.
//
// Word lists are versioned and released independently of the binary, so a
// vocabulary change ships without a restart. Everything here is therefore
// written to be reloadable at runtime — see Store.
package wordlist

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

// Supported schema range. A binary refuses data whose schema it does not
// understand; the updater consults these bounds before applying a data
// artifact, so an old client left running never loads a file it cannot parse.
//
// Unknown *fields* within a supported schema are tolerated by design: adding
// an optional field should not require a schema bump, and forward compatibility
// is what lets one data release serve a fleet running mixed code versions.
const (
	SchemaMin = 1
	SchemaMax = 1
)

// Lists is the parsed data artifact.
type Lists struct {
	Schema     int      `json:"schema"`
	Version    string   `json:"version"`
	Adjectives []string `json:"adjectives"`
	Nouns      []string `json:"nouns"`
}

// ErrUnsupportedSchema is returned when a data artifact declares a schema
// outside [SchemaMin, SchemaMax]. The updater treats this as "skip", not
// "fail": it is the expected outcome when data outruns code.
var ErrUnsupportedSchema = errors.New("unsupported word list schema")

// Parse decodes and validates a data artifact.
func Parse(b []byte) (*Lists, error) {
	var l Lists
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("decode word lists: %w", err)
	}
	if err := l.Validate(); err != nil {
		return nil, err
	}
	return &l, nil
}

// ParseFile reads and validates a data artifact from disk.
func ParseFile(path string) (*Lists, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read word lists: %w", err)
	}
	return Parse(b)
}

// Validate reports whether the lists are usable. It is deliberately strict:
// these files arrive over the network, and a malformed one that parses but
// generates empty names is worse than one that is rejected outright.
func (l *Lists) Validate() error {
	if l.Schema < SchemaMin || l.Schema > SchemaMax {
		return fmt.Errorf("%w: got %d, supported %d-%d", ErrUnsupportedSchema, l.Schema, SchemaMin, SchemaMax)
	}
	if strings.TrimSpace(l.Version) == "" {
		return errors.New("word lists: version is required")
	}
	if err := validateWords("adjectives", l.Adjectives); err != nil {
		return err
	}
	return validateWords("nouns", l.Nouns)
}

func validateWords(field string, words []string) error {
	if len(words) == 0 {
		return fmt.Errorf("word lists: %s is empty", field)
	}
	for i, w := range words {
		if strings.TrimSpace(w) == "" {
			return fmt.Errorf("word lists: %s[%d] is blank", field, i)
		}
		if !utf8.ValidString(w) {
			return fmt.Errorf("word lists: %s[%d] is not valid UTF-8", field, i)
		}
	}
	return nil
}

// Combinations reports how many distinct names these lists can produce.
func (l *Lists) Combinations() int { return len(l.Adjectives) * len(l.Nouns) }
