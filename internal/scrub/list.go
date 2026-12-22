// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"regexp"
	"strings"
)

// listStart is a key that names a secret and the start of its list.
var listStart = regexp.MustCompile(`(?i)` + secretWord + `[^\s"'\\:=\[\]{},]*\\*["']?\s*(?::=|[:=]>?)\s*\[`)

// lineTime is the time at the start of a line in a log of GitHub.
var lineTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z `)

// lists returns the strings and the numbers of each list whose key names a
// secret. The rules are the ones of JSON. The text around the list can be
// anything, and the end of the list can be missing.
func (h hinted) lists() []span {
	var out []span
	seen := map[int]bool{} // the lists that a walk read: no walk reads them again
	for _, p := range h.parts(pairHints, 1) {
		for _, m := range listStart.FindAllStringIndex(h.s[p.from:p.to], -1) {
			if at := p.from + m[1] - 1; !seen[at] {
				out = walkList(h.s, at, seen, out)
			}
		}
	}
	return out
}

// walkList reads the list at the place i of s. It stops at the end of the
// list, or at the first text that cannot be a part of it.
func walkList(s string, i int, seen map[int]bool, out []span) []span {
	type level struct{ object, secret bool }
	stack := []level{{secret: true}}
	seen[i] = true
	key, start := "", 0       // the last string or word (the key before ":"), and the start of the value
	next, first := true, true // a value can come; this is the first line
	end := 0                  // the end of the last value
	for i++; i < len(s) && len(stack) > 0; {
		top := stack[len(stack)-1]
		from, quoted := i, false
		switch c := s[i]; c {
		case ' ', '\t', '\r':
			i++
			continue
		case '\n':
			i++
			i += len(lineTime.FindString(s[i:min(len(s), i+40)]))
			first = false
			continue
		case ',':
			next = true
			i++
			continue
		case ':':
			if !top.object {
				return out
			}
			next = true
			i++
			continue
		case ']', '}':
			stack = stack[:len(stack)-1]
			next, start = false, -1
			i++
			continue
		case '[', '{':
			if !next {
				return out
			}
			l := level{object: c == '{'}
			if c == '[' {
				seen[i] = true
				l.secret = top.secret || top.object && secretKey.MatchString(key)
			}
			stack = append(stack, l)
			i++
			continue
		case '"', '\'':
			// Go prints a list with a space and no ",".
			if !next && (i == end || strings.Trim(s[end:i], " ") != "") {
				return out
			}
			from, quoted = i+1, true
			for i++; i < len(s) && s[i] != c && s[i] != '\n'; i++ {
				if s[i] == '\\' && i+1 < len(s) && s[i+1] != '\n' {
					i++
				}
			}
		default:
			for i < len(s) && !strings.ContainsRune(" \t\r\n,[]{}\"'\\", rune(s[i])) && !(top.object && s[i] == ':') {
				i++
			}
			// On a later line, a word that no "," or "]" follows is other text.
			if i == from || !first && !strings.ContainsAny(firstChar(s[i:]), ",]}:") {
				return out
			}
		}
		// A word directly after a value is a part of it: a view has no
		// backslash before a quote in the value.
		if next || quoted || start < 0 {
			start = from
		}
		key, next = s[from:i], false
		if v := s[start:i]; top.secret && len(v) >= 4 && !plainInList[v] && !expression.MatchString(v) {
			out = append(out, span{start, i})
		}
		if quoted && i < len(s) && s[i] == s[from-1] {
			i++ // the closing quote
		}
		end = i
	}
	return out
}

// plainInList are the words of a list that are not a value: JSON has them,
// and Text can run on its own output.
var plainInList = map[string]bool{"true": true, "false": true, "null": true, "REDACTED": true, redacted: true}

// firstChar returns the first character of s that is not a space, or "".
func firstChar(s string) string {
	for i := range len(s) {
		if strings.IndexByte(" \t\r\n", s[i]) < 0 {
			return s[i : i+1]
		}
	}
	return ""
}
