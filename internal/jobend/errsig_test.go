// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"strings"
	"testing"
)

// TestParseErrSig: the guest attribute jobvm/errsig. A bad sig gives no
// signature. The shape is cleaned again: a word that is not in the
// allowed list becomes "<w>", whatever the guest sent.
func TestParseErrSig(t *testing.T) {
	for _, c := range []struct {
		in   string
		want ErrSig
	}{
		{"sig=0123456789abcdef lines=3 shape=error: cannot find module <s>",
			ErrSig{Sig: "0123456789abcdef", Lines: 3, Shape: "error: cannot find module <s>"}},
		{"sig=0123456789abcdef lines=1 shape=--- FAIL: <w> (<dur>)",
			ErrSig{Sig: "0123456789abcdef", Lines: 1, Shape: "--- FAIL: <w> (<dur>)"}},
		// A guest that sends a name, a number and a token in the shape.
		{"sig=0123456789abcdef lines=2 shape=Error: user alice key ghp_abcdefghijklmnopqrstuvwxyz0123 at 42",
			ErrSig{Sig: "0123456789abcdef", Lines: 2, Shape: "Error: <w> key <w> at <n>"}},
		{"sig=0123456789ABCDEF lines=1 shape=x", ErrSig{}},
		{"sig=0123 shape=error", ErrSig{}},
		{"lines=4 shape=error", ErrSig{}},
		{"", ErrSig{}},
		{"sig=0123456789abcdef lines=-5", ErrSig{Sig: "0123456789abcdef"}},
		{"sig=0123456789abcdef lines=999999999 shape=", ErrSig{Sig: "0123456789abcdef", Lines: maxErrLines}},
	} {
		if got := ParseErrSig(c.in); got != c.want {
			t.Errorf("ParseErrSig(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
	g := ParseGuest(map[string]string{AttrErrSig: "sig=00000000000000ff lines=1 shape=npm ERR! code <w>"})
	if g.Err.Sig != "00000000000000ff" || g.Err.Shape != "npm ERR! code <w>" || g.Err.Lines != 1 {
		t.Errorf("ParseGuest: %+v", g.Err)
	}
}

// TestCleanShape: case forms, type names, placeholders, the length
// limit, and characters that a shape drops.
func TestCleanShape(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"ERROR Error error eRRor", "ERROR Error error <w>"},
		{"ModuleNotFoundError: No module named <s>", "ModuleNotFoundError: No module named <s>"},
		{"AcmeBillingError: bad", "<w>: bad"},
		{"<n> <path> <bogus> <secret>", "<n> <path> <<w>> <secret>"},
		{"error\x00\x1b[31m é", "error[<n><w>"},
		{"one two three four", "one <w>"},
		{strings.Repeat("error ", 40), strings.TrimSpace(strings.Repeat("error ", 20))},
	} {
		if got := CleanShape(c.in); got != c.want {
			t.Errorf("CleanShape(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := CleanShape(strings.Repeat("x", 500)); got != "<w>" {
		t.Errorf("long word: %q", got)
	}
}
