// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/scrub/scrubtest"
)

var blobRule = regexp.MustCompile(`([A-Za-z0-9+/_-]{24,})={0,2}`)

// allSecrets is secrets without the hints: each rule reads all of s.
func allSecrets(s string) []span {
	out := keys(s)
	seen := map[int]bool{}
	for _, m := range listStart.FindAllStringIndex(s, -1) {
		if at := m[1] - 1; !seen[at] {
			out = walkList(s, at, seen, out)
		}
	}
	for _, m := range blobRule.FindAllStringSubmatchIndex(s, -1) {
		v, token := s[m[2]:m[3]], false
		for i := range 4 {
			token = token || tokenRule.MatchString(unbase64(v[i:]))
		}
		if len(v) >= 160 || token {
			out = append(out, span{m[0], m[1]})
		}
	}
	for _, r := range scrubRules {
		for _, m := range r.re.FindAllStringSubmatchIndex(s, -1) {
			if r.keep != nil && r.keep(s, m) {
				continue
			}
			for _, g := range r.secret {
				if m[2*g] >= 0 {
					out = append(out, span{m[2*g], m[2*g+1]})
					break
				}
			}
		}
	}
	return out
}

func sorted(sp []span) []span {
	sort.Slice(sp, func(i, j int) bool {
		return sp[i].from < sp[j].from || sp[i].from == sp[j].from && sp[i].to < sp[j].to
	})
	return sp
}

// covered joins the spans that overlap: two rules can find the same text, and
// only the hidden text counts.
func covered(sp []span) (out []span) {
	for _, x := range sorted(sp) {
		if n := len(out); n > 0 && x.from < out[n-1].to {
			out[n-1].to = max(out[n-1].to, x.to)
			continue
		}
		out = append(out, x)
	}
	return out
}

func sameSecrets(t *testing.T, s string) {
	t.Helper()
	got, want := covered(secrets(s, nil)), covered(allSecrets(s))
	if len(got) != len(want) {
		t.Fatalf("%q: with hints %v, without %v", s, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%q: with hints %v, without %v", s, got, want)
		}
	}
}

// The hints change the time of a rule and not its result.
func TestHints(t *testing.T) {
	for i, tok := range scrubtest.Tokens(rand.New(rand.NewSource(11))) {
		for j, sep := range scrubtest.Separators {
			sameSecrets(t, "one\ntwo"+sep+tok.Text+scrubtest.Endings[(i+j)%len(scrubtest.Endings)]+"\nthree")
			sameSecrets(t, strings.ToUpper(tok.Text[:4])+tok.Text[4:])
		}
	}
	for _, form := range hintForms {
		sameSecrets(t, form)
		sameSecrets(t, "a\n\n"+strings.ReplaceAll(form, " ", "\n \n")+"\nb")
		sameSecrets(t, strings.ToUpper(form))
	}
}

var hintForms = []string{
	"password : \"abcd\"", "api_key: >-  abcdef", "accountKey=abcdefgh", "jitconfig = 'abc def'", "--password abcdef x", "Bearer abcdefghijk",
	"_auth : \"dXNlcjpwYXNz\"", "https://a:b@c", "?X-Amz-Credential=abc&sig=def", "pa\u017f\u017fword=abcdef", "to\u212aen=abcdef",
	"hooks.slack.com/triggers/abcdefghijklmnopqrstuvwxyz", "_gitlab_session_x=abcdefghij",
	"password\n:\n[\"abcd\"]", "passwd:[&0000",
}

func FuzzHints(f *testing.F) {
	for _, form := range hintForms {
		f.Add(form, "\n", form)
	}
	for _, form := range secretForms {
		f.Add(form, " \n\t", "token")
	}
	f.Fuzz(func(t *testing.T, a, sep, b string) { sameSecrets(t, a+sep+b) })
}

// A normal log has few lines that a rule must read.
func TestHintsSkipNormalLines(t *testing.T) {
	line := "2026-12-22T05:13:00.1234567Z ok  example.com/pkg/build 0.132s coverage: 81.2% of statements\n"
	s := strings.Repeat(line, 1000) + "password=abcd\n" + strings.Repeat(line, 1000)
	h := newHinted(s)
	for _, r := range scrubRules {
		if len(r.hints) == 0 {
			t.Fatalf("the rule %s has no hint", r.re)
		}
		n := 0
		for _, p := range h.parts(r.hints, r.more) {
			n += p.to - p.from
		}
		if n > 6*len(line) {
			t.Errorf("the rule with the hint %q reads %d of %d bytes", r.hints[0], n, len(s))
		}
	}
}
