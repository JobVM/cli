// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"encoding/base64"
	"math/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/scrub/scrubtest"
)

// failures prints the first lines only: the table has many rows.
type failures struct {
	t *testing.T
	n int
}

func (f *failures) add(format string, args ...any) {
	f.t.Helper()
	if f.n++; f.n <= 25 {
		f.t.Errorf(format, args...)
	}
}

func (f *failures) done() {
	if f.n > 25 {
		f.t.Errorf("%d failures in all", f.n)
	}
}

// Each token form goes, after each separator and in each encoding. The
// check (Leak) finds each of them in the text before the scrub, without
// the help of the scrub, and finds nothing after it.
func TestTextEncodedTokens(t *testing.T) {
	// The token forms run at the same time: with -race on one CPU the table
	// takes more than 1 minute.
	var n atomic.Int64
	t.Cleanup(func() { t.Logf("%d cases", n.Load()) })
	for i, tok := range scrubtest.Tokens(rand.New(rand.NewSource(1))) {
		t.Run(tok.Name, func(t *testing.T) {
			t.Parallel()
			f := &failures{t: t}
			defer f.done()
			for j, sep := range scrubtest.Separators {
				for k, enc := range scrubtest.Encodings {
					n.Add(1)
					in := enc.F("a line" + sep + tok.Text + scrubtest.Endings[(i+j+k)%len(scrubtest.Endings)])
					if !tok.Kept(in) {
						t.Fatalf("%s, %s: the test does not see the secret in %q", tok.Name, enc.Name, in)
					}
					out := Text(in)
					if tok.Kept(out) || !strings.Contains(out, Redacted) {
						f.add("%s after %q, %s: Text(%q) = %q", tok.Name, sep, enc.Name, in, out)
					}
					if checked(tok) && Leak(in) == "" {
						f.add("%s after %q, %s: Leak does not find %q", tok.Name, sep, enc.Name, in)
					}
					if l := Leak(out); l != "" {
						f.add("%s after %q, %s: Leak(%q) = %s", tok.Name, sep, enc.Name, out, l)
					}
				}
			}
		})
	}
}

// checked tells if Leak knows the form. It does not look for a password.
func checked(tok scrubtest.Token) bool {
	return tok.Name != "bearer" && tok.Name != "URL password" && !strings.Contains(tok.Name, "cookie")
}

// A color or an escape inside a token does not save a part of it.
func TestTextSplitTokens(t *testing.T) {
	f := &failures{t: t}
	defer f.done()
	for _, tok := range scrubtest.Tokens(rand.New(rand.NewSource(2))) {
		for _, sp := range scrubtest.Splits {
			for _, enc := range scrubtest.Encodings {
				in := enc.F("a line " + sp.F(tok.Text) + " end")
				out := Text(in)
				if tok.Kept(out) || !strings.Contains(out, Redacted) {
					f.add("%s, %s, %s: Text(%q) = %q", tok.Name, sp.Name, enc.Name, in, out)
				}
				if checked(tok) && Leak(in) == "" {
					f.add("%s, %s, %s: Leak does not find %q", tok.Name, sp.Name, enc.Name, in)
				}
			}
		}
	}
}

// A token in a base64 text, as a Kubernetes secret has it.
func TestTextBase64Token(t *testing.T) {
	for _, tok := range scrubtest.Tokens(rand.New(rand.NewSource(3))) {
		if strings.HasPrefix(tok.Text, "gh") || strings.HasPrefix(tok.Text, "gl") {
			b := base64.StdEncoding.EncodeToString([]byte("x:" + tok.Text))
			if out := Text("data: " + b + " end"); out != "data: "+Redacted+" end" {
				t.Errorf("%s: %q", tok.Name, out)
			}
		}
	}
}

// Passwords after an encoded sign.
func TestTextEncodedPairs(t *testing.T) {
	for _, in := range []string{
		"password%3Dhunter22", `password\u003dhunter22`, "&quot;password&quot;:&quot;hunter22&quot;",
		"\x1b[33mpassword\x1b[0m=\x1b[31mhunter22\x1b[0m", `\u001b[33mpassword\u001b[0m: \u001b[31mhunter22\u001b[0m`,
		`\nBearer hunter22x`, "password=abcd%20hunter22", "https%3A%2F%2Fuser%3Ahunter22%40host",
	} {
		if out := Text(in); strings.Contains(out, "hunter22") {
			t.Errorf("Text(%q) = %q", in, out)
		}
	}
}

// Normal text of a log stays as it is, with its colors and its escapes.
func TestTextKeepsNormalText(t *testing.T) {
	for _, in := range []string{
		"\x1b[32m✓\x1b[0m 12 tests passed (100%) in 3.2s",
		`{"message":"\u001b[36mINFO\u001b[0m build \"app\" done\n","path":"C:\\new\\table\\bin"}`,
		"GET /v2/token?scope=repository%3Ajobvm%2Fcontroller%3Apull&amp;service=ghcr.io 200",
		`auth: none`, `"auth":"github-app"`, "auth=enabled mode=active", `{"auth":"oauth2"}`, `{"auths":{}}`,
		"highs_and_lows_of_the_run_time", "desk_live_environmentvariables",
		"npm http fetch GET 200 https://registry.npmjs.org/@scope%2fname 45ms (cache hit)",
		"sha256:79af51e87c8322518af49e38ffcd344e972a8abca5259eec1c951cd7459194e5",
		`"glpat-[0-9a-zA-Z_\-]{20}rule", r"eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]*"`,
		"gldt- and glptt- are prefixes", "rate(x[5m]) 50%\r\n\tnext", "-----BEGIN CERTIFICATE-----",
		"/home/runner/work/app/app/node_modules/typescript/lib/tsc.js",
	} {
		if out := Text(in); out != in {
			t.Errorf("Text(%q) = %q", in, out)
		}
		if l := Leak(in); l != "" {
			t.Errorf("Leak(%q) = %q", in, l)
		}
	}
}

// The time grows with the length of a hostile text, not with its square.
func TestEncodedLongInput(t *testing.T) {
	for _, unit := range []string{`\`, "%25", "%", "&", "&amp;", "&#", `\u005c`, `\u005cu005c`, "\x1b", "\x1b[", "\x1b[3", "[1", "^[", "#033[",
		"\x00", "g\x00", `\"auth\":\"`, "auth=QUJD", "eyJ", "eyJaaaaaaaa.", "gh" + "p_", "gl" + "pat-", "AK" + "IA", "-----BEGIN PRIVATE KEY-----", "a%2F", "password%3D", "://a:", "QUJDREVG "} {
		s := strings.Repeat(unit, 1<<16/len(unit))
		start := time.Now()
		Text(s)
		Leak(s)
		t.Logf("%q: %v", unit, time.Since(start))
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("64 KB of %q took %v", unit, d)
		}
	}
}

// FuzzEncoded puts a random token at a random place of a random text, with
// random encodings. It must never stay.
func FuzzEncoded(f *testing.F) {
	for i := range int64(40) {
		f.Add(i, uint8(i), uint8(i*3), uint8(i*5), uint8(i), uint16(i), "a \x1b[1mline\x1b[0m\n", " end\n")
	}
	f.Add(int64(1), uint8(1), uint8(1), uint8(1), uint8(3), uint16(4), `{"a":"%25`, `\"}`)
	f.Fuzz(func(t *testing.T, seed int64, sep, end, encs, split uint8, at uint16, text, after string) {
		r := rand.New(rand.NewSource(seed))
		toks := scrubtest.Tokens(r)
		tok := toks[r.Intn(len(toks))]
		if len(text) > 0 {
			i := int(at) % (len(text) + 1)
			text, after = text[:i], text[i:]+after
		}
		s := scrubtest.Separators[int(sep)%len(scrubtest.Separators)]
		if s == "" {
			s = " " // a letter before a token makes another word
		}
		sp := scrubtest.Splits[int(split)%len(scrubtest.Splits)]
		in := text + " " + s + sp.F(tok.Text) + scrubtest.Endings[int(end)%len(scrubtest.Endings)] + " " + after
		if tok.Kept(text + after) {
			return
		}
		for _, e := range []uint8{encs % 16, encs / 16} {
			in = scrubtest.Encodings[int(e)%len(scrubtest.Encodings)].F(in)
		}
		if out := Text(in); tok.Kept(out) {
			t.Fatalf("%s, %s: Text(%q) = %q", tok.Name, sp.Name, in, out)
		}
	})
}
