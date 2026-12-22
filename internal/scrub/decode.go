// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"html"
	"unicode"
	"unicode/utf8"
)

// A log holds a secret in many encodings: JSON in JSON, a URL parameter,
// HTML, a terminal color before or inside the value. The rules know only
// plain text. So Text also runs them on two decoded views of the text. A
// view knows the place of each of its bytes in the text. A match in a view
// thus removes the encoded value, and the other text stays as it is.

// maxLevels is the limit of nested encodings. Without a limit, the time for
// "%25252525..." grows with the square of the length.
const maxLevels = 10

// view is a decoded text. Byte i of b comes from the bytes from[i] to
// to[i] of the original text.
type view struct {
	b        []byte
	from, to []int
}

func (v *view) add(s string, from, to int) {
	for i := range len(s) {
		v.b = append(v.b, s[i])
		v.from = append(v.from, from)
		v.to = append(v.to, to)
	}
}

func newView(n int) *view {
	return &view{b: make([]byte, 0, n), from: make([]int, 0, n), to: make([]int, 0, n)}
}

// encoded tells if s can have an encoding or an invisible character.
// Most texts have none, and Text then needs no view.
func encoded(s string) bool {
	for i := range len(s) {
		switch c := s[i]; {
		case c == '\\' || c == '%' || c == '&' || c == '[' || c == 0x7f || c >= 0x80,
			c < 0x20 && c != '\n' && c != '\r' && c != '\t':
			return true
		}
	}
	return false
}

// views returns the decoded views of s: with nothing in the place of a
// terminal sequence (it can be inside a token), and with a space (it can
// be between a word and a token). A text with no encoding has no view.
func views(s string) []*view {
	if !encoded(s) {
		return nil
	}
	v := newView(len(s))
	for i := range len(s) {
		v.b, v.from, v.to = append(v.b, s[i]), append(v.from, i), append(v.to, i+1)
	}
	decoded := false
	for range maxLevels {
		next, changed := v.decode()
		if !changed {
			break
		}
		v, decoded = next, true
	}
	joined, cut := v.strip("")
	if !cut && !decoded {
		return nil // the view is the text
	}
	if !cut {
		return []*view{joined}
	}
	split, _ := v.strip(" ")
	return []*view{joined, split}
}

// decode removes one level of each encoding.
func (v *view) decode() (*view, bool) {
	out, changed := newView(len(v.b)), false
	for i := 0; i < len(v.b); {
		s, n := "", 0
		switch v.b[i] {
		case '\\':
			s, n = unescape(v.b[i:])
		case '%':
			if c, ok := hexNum(v.b, i+1, 2); ok {
				s, n = string([]byte{byte(c)}), 3
			}
		case '&':
			s, n = entity(v.b[i:])
		}
		if n == 0 {
			out.b = append(out.b, v.b[i])
			out.from = append(out.from, v.from[i])
			out.to = append(out.to, v.to[i])
			i++
			continue
		}
		changed = true
		out.add(s, v.from[i], v.to[i+n-1])
		i += n
	}
	return out, changed
}

// unescape reads an escape with one or more backslashes: each level of
// JSON doubles them. It returns the character and the length of the
// escape, or 0 when nothing changes.
func unescape(b []byte) (string, int) {
	n := 1
	for n < len(b) && b[n] == '\\' {
		n++
	}
	if n < len(b) {
		switch c := b[n]; c {
		case 'u':
			if r, ok := hexNum(b, n+1, 4); ok {
				return string(rune(r)), n + 5
			}
		case 'x':
			if r, ok := hexNum(b, n+1, 2); ok {
				return string([]byte{byte(r)}), n + 3
			}
		case 'n':
			return "\n", n + 1
		case 'r':
			return "\r", n + 1
		case 't':
			return "\t", n + 1
		case 'a', 'b', 'f', 'v':
			return "\a", n + 1
		case 'e':
			if n+1 < len(b) && b[n+1] == '[' {
				return "\x1b", n + 1
			}
		case '"', '\'', '/', '`':
			return string([]byte{c}), n + 1
		case '0', '1', '2', '3':
			if n+2 < len(b) && octal(b[n+1]) && octal(b[n+2]) {
				return string([]byte{(c-'0')<<6 | (b[n+1]-'0')<<3 | (b[n+2] - '0')}), n + 3
			}
			if c == '0' {
				return "\x00", n + 1
			}
		}
	}
	if n == 1 {
		return "", 0
	}
	return `\`, n
}

func octal(c byte) bool { return c >= '0' && c <= '7' }

func hexNum(b []byte, at, n int) (int, bool) {
	if at+n > len(b) {
		return 0, false
	}
	v := 0
	for _, c := range b[at : at+n] {
		switch {
		case c >= '0' && c <= '9':
			v = v<<4 | int(c-'0')
		case c|0x20 >= 'a' && c|0x20 <= 'f':
			v = v<<4 | int(c|0x20-'a'+10)
		default:
			return 0, false
		}
	}
	return v, true
}

// entity reads an HTML entity (&quot; &#61; &#x3D;).
func entity(b []byte) (string, int) {
	for i := 1; i < len(b) && i < 12; i++ {
		c := b[i]
		if c == ';' {
			in := string(b[:i+1])
			if s := html.UnescapeString(in); s != in {
				return s, i + 1
			}
			return "", 0
		}
		if c != '#' && !isAlnum(c) {
			return "", 0
		}
	}
	return "", 0
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// strip puts repl in the place of each terminal sequence and of each
// character that nobody sees. It tells if there was one.
func (v *view) strip(repl string) (*view, bool) {
	out, cut := newView(len(v.b)), false
	for i := 0; i < len(v.b); {
		n := invisible(v.b[i:])
		if n == 0 {
			out.b = append(out.b, v.b[i])
			out.from = append(out.from, v.from[i])
			out.to = append(out.to, v.to[i])
			i++
			continue
		}
		cut = true
		out.add(repl, v.from[i], v.to[i+n-1])
		i += n
	}
	return out, cut
}

// invisible returns the length of the terminal sequence or the invisible
// character at the start of b, or 0.
func invisible(b []byte) int {
	esc := 0 // the length of the ESC character in one of its forms
	switch c := b[0]; {
	case c == 0x1b:
		esc = 1
	case c == '^' && len(b) > 2 && b[1] == '[' && b[2] == '[': // cat -v
		esc = 2
	case c == '#' && len(b) > 4 && string(b[:5]) == "#033[": // rsyslog
		esc = 4
	case c == '[': // the ESC is lost
		if n := csi(b); n > 2 && b[n-1] == 'm' {
			return n
		}
		return 0
	case c == '\n' || c == '\r' || c == '\t':
		return 0
	case c < 0x20 || c == 0x7f:
		return 1
	case c >= 0x80:
		r, n := utf8.DecodeRune(b)
		switch {
		case r == 0x9b: // ESC and "[" in one character
			if m := csi(append([]byte{'['}, b[n:min(len(b), n+maxCSI)]...)); m > 0 {
				return n + m - 1
			}
			return n
		case r >= 0x80 && r < 0xa0, unicode.Is(unicode.Cf, r), // for example a space with no width
			r == 0x34f, r >= 0x180b && r <= 0x180f, r >= 0xfe00 && r <= 0xfe0f, r == 0x115f, r == 0x1160, r == 0x3164:
			return n
		}
		return 0
	default:
		return 0
	}
	if len(b) > esc {
		switch b[esc] {
		case '[':
			if n := csi(b[esc:]); n > 0 {
				return esc + n
			}
			return esc + 1
		case '(', ')':
			if len(b) > esc+1 && (b[esc+1] == 'B' || b[esc+1] == '0') {
				return esc + 2
			}
		case '7', '8', '=', '>', ']':
			// The text of "ESC ]" (a title, a link) stays: it can hold
			// a token.
			return esc + 1
		}
	}
	return esc
}

const maxCSI = 64

// csi returns the length of "[32m" or of another sequence that starts with
// "[", or 0. The last letter is one of the usual ones: a "g" after a cut
// sequence can be the start of a token.
func csi(b []byte) int {
	for i := 1; i < len(b) && i < maxCSI; i++ {
		switch c := b[i]; {
		case c >= '0' && c <= '9' || c == ';' || c == '?' || c == ':':
		case c >= 'A' && c <= 'H', c == 'J', c == 'K', c == 'S', c == 'T', c == 'h', c == 'l', c == 'm':
			return i + 1
		default:
			return 0
		}
	}
	return 0
}
