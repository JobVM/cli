// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"
	"text/tabwriter"
)

// FuzzTermWriter prints one text, as it is and in a cell of a table. The
// output has no control character of a terminal, also when the table
// writes the text in parts, and one write keeps the length of the text.
func FuzzTermWriter(f *testing.F) {
	f.Add("a\x1b[31mb\x7f\u009b2Jc\r\n\t")
	f.Add("\u009b2J\v\f\xff")
	f.Add("é\u00a0\xc2\xc2\u0085\xc2")
	f.Fuzz(func(t *testing.T, s string) {
		clean := func(out string) {
			t.Helper()
			for _, c := range out {
				if c < 0x20 && !strings.ContainsRune("\n\r\t", c) || c >= 0x7f && c < 0xa0 {
					t.Fatalf("%q gives the control character %U in %q", s, c, out)
				}
			}
		}
		var b bytes.Buffer
		if n, err := (termWriter{&b}).Write([]byte(s)); err != nil || n != len(s) || b.Len() != len(s) {
			t.Fatalf("Write(%q) = %d, %v, %d bytes out", s, n, err, b.Len())
		}
		clean(b.String())
		b.Reset()
		tw := tabwriter.NewWriter(termWriter{&b}, 0, 0, 2, ' ', 0)
		_, _ = tw.Write([]byte("job\t" + s + "\tend\n"))
		if err := tw.Flush(); err != nil {
			t.Fatal(err)
		}
		clean(b.String())
	})
}
