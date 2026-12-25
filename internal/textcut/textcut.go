// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package textcut cuts strings to a length limit. A cut never splits a
// UTF-8 rune in two, so a valid UTF-8 string stays valid. One helper
// gives one rule for all packages.
package textcut

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bytes returns s cut to at most n bytes. The cut moves back to the
// start of the rune at byte n (3 bytes at most). Bytes before the cut
// stay as they are, also when they are not valid UTF-8. A negative n
// gives "".
func Bytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	n = max(n, 0)
	for i := 0; i < utf8.UTFMax-1 && n > 0 && !utf8.RuneStart(s[n]); i++ {
		n--
	}
	return s[:n]
}

// Runes returns s cut to at most n runes. When it cuts, the result ends
// with suffix, and the result has at most n runes with the suffix. When
// the suffix is longer than n runes, the result is the suffix only.
func Runes(s string, n int, suffix string) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	keep := max(n-utf8.RuneCountInString(suffix), 0)
	i := 0
	for range keep {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i] + suffix
}

// Words is Runes with a cut between two words: the last word is complete.
// A first word longer than n runes is cut in the word.
func Words(s string, n int, suffix string) string {
	cut := Runes(s, n, suffix)
	if cut == s {
		return s
	}
	keep := strings.TrimSuffix(cut, suffix)
	if r, _ := utf8.DecodeRuneInString(s[len(keep):]); !unicode.IsSpace(r) {
		if i := strings.LastIndexFunc(keep, unicode.IsSpace); i > 0 {
			keep = keep[:i]
		}
	}
	return strings.TrimRightFunc(keep, unicode.IsSpace) + suffix
}

// Printable returns s as one line that is safe for a terminal: a space
// takes the place of each character that is not printable (control
// characters, escape codes, the marks that change the text direction).
func Printable(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}
