// Package displayname is the one rule for an account's display name (ADR
// 0135 decision 2): what a person is called, shown beside the username,
// never unique and never used to find or judge an account. The store applies
// it on every write; the account rules apply it to a connector's profile. It
// imports nothing from this repository.
package displayname

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxRunes is the longest display name, in characters (Unicode code points)
// after the surrounding white space is removed. users.display_name holds the
// same limit as a CHECK.
const MaxRunes = 128

// ErrInvalid: the value is not valid UTF-8, is longer than MaxRunes, or holds
// a control character.
var ErrInvalid = errors.New("a display name is valid UTF-8 of at most 128 characters without control characters")

// Clean is v as it is stored: without surrounding white space, "" for none.
// It refuses invalid UTF-8, more than MaxRunes characters and control
// characters (ErrInvalid). Format characters, such as zero-width joiners and
// direction marks, are kept: combined emoji and the normal spelling of some
// scripts (a Persian name's zero-width non-joiner) need them.
func Clean(v string) (string, error) {
	if !utf8.ValidString(v) {
		return "", ErrInvalid
	}
	v = strings.TrimSpace(v)
	if utf8.RuneCountInString(v) > MaxRunes {
		return "", ErrInvalid
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return "", ErrInvalid
		}
	}
	return v, nil
}
