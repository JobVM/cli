// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"encoding/base64"
	"strings"
)

// The rules are slow: each regular expression reads each character. Most
// lines have no sign of a secret. So a rule names its hints, and the search
// for a fixed text is about 100 times faster than the rule. A rule then
// reads only the lines near a hint. The result is the same as without the
// hints (FuzzHints).

// tokenHints are the prefixes of tokenRule in lower case.
var tokenHints = []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_",
	"glpat-", "gloas-", "gldt-", "glrt-", "glrtr-", "glcbt-", "gljsrt-", "glptt-", "glft-", "glimt-", "glagent-", "glwt-", "glsoat-", "glffct-", "glhcat-", "gr1348941",
	"ya29.", "aiza", "gocspx-", "1//0", "xox", "xapp-", "k_live_", "k_test_", "whsec_", "npm_", "dckr_", "eyj", "akia", "asia"}

// hinted is a text for the search of hints.
type hinted struct {
	s, lower string
	all      bool // the hints cannot help: a rule reads all
}

func newHinted(s string) hinted {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	// A rule that ignores the case also takes these two for "s" and "k".
	return hinted{s, string(b), strings.Contains(s, "\u017f") || strings.Contains(s, "\u212a")}
}

// parts returns the parts of the text that a rule must read: each line with
// a hint, and the next lines up to the one with number more. A line with
// only spaces does not count.
func (h hinted) parts(hints []string, more int) []span {
	if h.all {
		return []span{{0, len(h.s)}}
	}
	next := make([]int, len(hints))
	for i := range hints {
		next[i] = h.index(hints[i], 0)
	}
	var out []span
	for {
		at := len(h.s)
		for _, n := range next {
			at = min(at, n)
		}
		if at == len(h.s) {
			return out
		}
		from, eol := strings.LastIndexByte(h.s[:at], '\n')+1, h.lineEnd(at)
		to := eol
		for n := 0; n < more && to < len(h.s); {
			end := h.lineEnd(to)
			if strings.Trim(h.s[to:end], " \t\r\n\f") != "" {
				n++
			}
			to = end
		}
		if n := len(out); n > 0 && from <= out[n-1].to {
			out[n-1].to = max(out[n-1].to, to)
		} else {
			out = append(out, span{from, to})
		}
		for i, n := range next {
			if n < eol {
				next[i] = h.index(hints[i], eol)
			}
		}
	}
}

// index returns the place of hint at or after from, or the length of the text.
func (h hinted) index(hint string, from int) int {
	if i := strings.Index(h.lower[from:], hint); i >= 0 {
		return from + i
	}
	return len(h.lower)
}

// lineEnd returns the start of the line after the one with the place at.
func (h hinted) lineEnd(at int) int {
	if i := strings.IndexByte(h.s[at:], '\n'); i >= 0 {
		return at + i + 1
	}
	return len(h.s)
}

// blobChar are the characters of standard and URL base64.
var blobChar = func() (t [256]bool) {
	for _, c := range []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/_-") {
		t[c] = true
	}
	return t
}()

// blobs returns the long base64 or hex values of s: a JIT config, a key, a
// token. A value of 24 to 159 characters goes when it has a token in it.
func blobs(s string) []span {
	var out []span
	for i := 0; i < len(s); i++ {
		if !blobChar[s[i]] {
			continue
		}
		from := i
		for i < len(s) && blobChar[s[i]] {
			i++
		}
		if n := i - from; n < 24 || n < 160 && !base64Token(s[from:i]) {
			continue
		}
		to := i
		for to < len(s) && to < i+2 && s[to] == '=' {
			to++
		}
		out = append(out, span{from, to})
	}
	return out
}

// base64Token tells if v has the base64 form of a token. v can have a part
// of a path before the base64 text, so each start of a group counts.
func base64Token(v string) bool {
	for i := range 4 {
		d := newHinted(unbase64(v[i:]))
		for _, p := range d.parts(tokenHints, 0) {
			if tokenRule.MatchString(d.s[p.from:p.to]) {
				return true
			}
		}
	}
	return false
}

// unbase64 decodes standard and URL base64, with or without its end.
func unbase64(v string) string {
	b := []byte(strings.TrimRight(v, "="))
	for i, c := range b {
		switch c {
		case '-':
			b[i] = '+'
		case '_':
			b[i] = '/'
		}
	}
	if len(b)%4 == 1 {
		b = b[:len(b)-1]
	}
	out := make([]byte, len(b))
	n, _ := base64.RawStdEncoding.Decode(out, b)
	return string(out[:n])
}
