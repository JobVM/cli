// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package textcut

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBytes(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"abc", 0, ""},
		{"abc", -1, ""},
		{"aé", 2, "a"},   // é is 2 bytes
		{"a€", 3, "a"},   // € is 3 bytes
		{"a😀", 4, "a"},   // 😀 is 4 bytes
		{"a😀b", 5, "a😀"}, // the cut is after the rune
		{"\xff\xffa", 2, "\xff\xff"},
	} {
		if got := Bytes(c.s, c.n); got != c.want {
			t.Errorf("Bytes(%q, %d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
	// Each cut of a valid string is valid.
	s := strings.Repeat("aé€😀", 20)
	for n := range len(s) + 2 {
		got := Bytes(s, n)
		if !utf8.ValidString(got) || len(got) > max(n, 0) || len(got) < n-3 {
			t.Fatalf("Bytes(s, %d) = %q", n, got)
		}
	}
}

func TestRunes(t *testing.T) {
	for _, c := range []struct {
		s, suffix string
		n         int
		want      string
	}{
		{"héllo", "...", 5, "héllo"},
		{"héllo wörld", "...", 8, "héllo..."},
		{"héllo wörld", "", 4, "héll"},
		{"héllo wörld", "…", 4, "hél…"},
		{"héllo wörld", "...", 2, "..."},
		{"héllo", "", 0, ""},
		{"héllo", "", -1, ""},
	} {
		if got := Runes(c.s, c.n, c.suffix); got != c.want {
			t.Errorf("Runes(%q, %d, %q) = %q, want %q", c.s, c.n, c.suffix, got, c.want)
		}
	}
}

func TestPrintable(t *testing.T) {
	if got := Printable("aé€ \x1b[2J\n\u202eb\u009b"); got != "aé€  [2J  b " {
		t.Errorf("%q", got)
	}
}

func TestWords(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want string
	}{
		{"one two", 7, "one two"},
		{"one two three", 10, "one two..."},
		{"one two three", 12, "one two..."},
		{"one two three", 8, "one..."},
		{"été été été", 10, "été été..."},
		{"abcdefghij", 6, "abc..."},
	} {
		if got := Words(c.s, c.n, "..."); got != c.want {
			t.Errorf("Words(%q, %d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
}
