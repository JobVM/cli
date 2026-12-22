// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import "io"

// termWriter removes the control characters of a terminal from the output
// of a command. A log line, a job name or a label is text of a job, and
// many commands print one. An escape sequence can change the text on the
// screen, the title of the window and the clipboard.
//
// A space takes the place of each control character. The line feed, the
// carriage return and the tab stay. JSON output stays valid: its encoder
// writes a character below U+0020 as an escape. It writes U+007F to U+009F
// as they are, so a string value gets a space for them.
type termWriter struct{ w io.Writer }

func (t termWriter) Write(p []byte) (int, error) {
	var out []byte // nil: p has no control character
	for i := 0; i < len(p); i++ {
		n := 0
		switch c := p[i]; {
		case c < 0x20 && c != '\n' && c != '\r' && c != '\t', c == 0x7f:
			n = 1
		case c == 0xc2 && i+1 < len(p) && p[i+1] >= 0x80 && p[i+1] < 0xa0:
			n = 2 // U+0080 to U+009F: a terminal can read U+009B as ESC [
		}
		if n == 0 {
			continue
		}
		if out == nil {
			out = append(out, p...)
		}
		for j := range n {
			out[i+j] = ' '
		}
		i += n - 1
	}
	if out == nil {
		out = p
	}
	return t.w.Write(out)
}
