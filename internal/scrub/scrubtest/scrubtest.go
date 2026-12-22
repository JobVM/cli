// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package scrubtest makes false tokens and the encodings of a log for the
// tests of the secret scrub. It makes each token at run time: a secret
// scanner of a Git host must not find one in the repository. Only tests
// use it.
package scrubtest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"math/rand"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Token is a text that holds a secret.
type Token struct {
	Name string
	Text string // the token, or the smallest text that shows what it is
	core string // the random part, or its base64 form in Text
}

// Encoding changes a text as a program or a log does.
type Encoding struct {
	Name string
	F    func(string) string
}

const (
	alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	upper = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	digit = "0123456789"
)

// Tokens returns one token of each known form.
func Tokens(r *rand.Rand) []Token {
	rnd := func(set string, n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = set[r.Intn(len(set))]
		}
		return string(b)
	}
	var out []Token
	add := func(name, head, body, tail string) { out = append(out, Token{name, head + body + tail, body}) }
	simple := func(set string, n int, prefixes ...string) {
		for _, p := range prefixes {
			add(p, p, rnd(set, n), "")
		}
	}
	simple(alnum, 36, "gh"+"p_", "gh"+"o_", "gh"+"u_", "gh"+"s_", "gh"+"r_", "np"+"m_")
	add("GitHub installation JWT", "gh"+"s_12345_ey"+"J"+rnd(alnum, 20)+".ey"+"J"+rnd(alnum, 30)+".", rnd(alnum, 43), "")
	add("GitHub fine-grained", "github"+"_pat_"+rnd(alnum, 22)+"_", rnd(alnum, 59), "")
	for _, p := range []string{"pat", "oas", "dt", "rt", "rtr", "cbt", "jsrt", "ptt", "ft", "imt", "agent", "wt", "soat", "ffct", "hcat"} {
		simple(alnum, 20, "gl"+p+"-")
	}
	add("GitLab job token with a partition", "gl"+"cbt-64_", rnd(alnum, 20), "")
	add("GitLab runner token with a type", "gl"+"rt-t1_", rnd(alnum, 20), "")
	add("GitLab registration token", "GR"+"1348941", rnd(alnum, 20), "")
	add("GitLab session cookie", "_gitlab_"+"session=", rnd("0123456789abcdef", 32), "")
	simple(upper, 16, "AK"+"IA", "AS"+"IA")
	simple(alnum, 35, "AI"+"za")
	simple(alnum, 28, "GOC"+"SPX-")
	simple(alnum, 100, "ya"+"29.")
	simple(alnum, 60, "1/"+"/0")
	add("Slack bot", "xo"+"xb-"+rnd(digit, 12)+"-"+rnd(digit, 13)+"-", rnd(alnum, 24), "")
	add("Slack app", "xa"+"pp-1-A"+rnd(digit, 10)+"-"+rnd(digit, 13)+"-", rnd("0123456789abcdef", 64), "")
	add("Slack webhook", "https://hooks."+"slack.com/services/T0AB1CD2E/B0AB1CD2E/", rnd(alnum, 24), "")
	simple(alnum, 24, "sk"+"_live_", "rk"+"_live_", "sk"+"_test_")
	simple(alnum, 32, "whs"+"ec_")
	simple(alnum, 27, "dckr"+"_pat_", "dckr"+"_oat_")
	add("JWT", "ey"+"J"+rnd(alnum, 20)+".ey"+"J"+rnd(alnum, 30)+".", rnd(alnum, 43), "")
	add("private key", "-----BEGIN RSA "+"PRIVATE KEY-----\n", rnd(alnum, 64), "\n-----END RSA "+"PRIVATE KEY-----")
	add("URL password", "https://user:", rnd(alnum, 20), "@host/x")
	add("bearer", "Authorization: Bearer ", rnd(alnum, 24), "")
	docker := base64.StdEncoding.EncodeToString([]byte("user:" + rnd(alnum, 28)))
	add("Docker config", `{"auths":{"registry.example.com":{"auth":"`, docker, `"}}}`)
	docker = base64.StdEncoding.EncodeToString([]byte("user:" + rnd(alnum, 28)))
	add("npm config", "//registry.example.com/:_auth=", docker, "")
	return out
}

// Separators can be directly before a token in a log.
var Separators = []string{
	"", " ", `"`, "'", "=", ":", "\n", "\t", "\r\n",
	// Terminal colors: raw, and as text of different programs.
	"\x1b[32m", "\x1b[1;38;5;46m", "\x1b(B\x1b[m", "\x1b[0K", "\u009b32m", `\u001b[32m`, `\\u001b[32m`, `\\\\u001B[32m`,
	`\x1b[32m`, `\033[32m`, `\e[32m`, "^[[32m", "#033[32m", "[32m", "%1B%5B32m",
	// Escapes.
	`\n`, `\t`, `\r\n`, `\\n`, `\\\\t`, `\"`, `\\\"`, `\u003d`, `\u0026`, `\\u003d`, `\u0022`, `\/`,
	"%3D", "%3d", "%0A", "%253D", "%25253D", "&quot;", "&#34;", "&#x3D;", "&#61;", "&amp;quot;", "&gt;", `\u0026quot;`,
	// Characters that nobody sees.
	"\x00", "\u200b", "\ufeff", "\x07",
}

// Endings can be directly after a token.
var Endings = []string{"", " end", "\x1b[0m", `\u001b[0m`, `\n`, `"`, `\"`, "&quot;", "%26x=1", ",", "\r\n", `\u0026x=1`}

func jsonText(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

func times(n int, f func(string) string) func(string) string {
	return func(s string) string {
		for range n {
			s = f(s)
		}
		return s
	}
}

// Encodings change the full text.
var Encodings = []Encoding{
	{"plain", func(s string) string { return s }},
	{"JSON", jsonText},
	{"JSON, 2 levels", times(2, jsonText)},
	{"JSON, 3 levels", times(3, jsonText)},
	{"URL", url.QueryEscape},
	{"URL, 2 levels", times(2, url.QueryEscape)},
	{"HTML", html.EscapeString},
	{"HTML in JSON", func(s string) string { return jsonText(html.EscapeString(s)) }},
	{"Go %q", func(s string) string { return fmt.Sprintf("%+q", s) }},
}

// Splits put something inside a token.
var Splits = []Encoding{
	{"whole", func(s string) string { return s }},
	{"color of grep", func(s string) string { return "\x1b[01;31m\x1b[K" + s[:4] + "\x1b[m\x1b[K" + s[4:] }},
	{"color in the middle", func(s string) string { return s[:len(s)-9] + "\x1b[33m" + s[len(s)-9:] }},
	{"UTF-16", func(s string) string {
		var b strings.Builder
		for i := range len(s) {
			b.WriteByte(s[i])
			b.WriteByte(0)
		}
		return b.String()
	}},
	{"each sign as \\u", func(s string) string {
		var b strings.Builder
		for i := range len(s) {
			fmt.Fprintf(&b, `\u%04x`, s[i])
		}
		return b.String()
	}},
	{"each sign as %", func(s string) string {
		var b strings.Builder
		for i := range len(s) {
			fmt.Fprintf(&b, "%%%02X", s[i])
		}
		return b.String()
	}},
}

// Kept tells if out still has 8 or more characters of the secret, also
// when out has them one by one as escapes.
func (t Token) Kept(out string) bool { return t.KeptIn(Flat(out)) }

// KeptIn is Kept for a text that Flat returned.
func (t Token) KeptIn(flat string) bool {
	for i := 0; i+8 <= len(t.core); i++ {
		if strings.Contains(flat, t.core[i:i+8]) {
			return true
		}
	}
	return false
}

var escape = regexp.MustCompile(`\\u00[2-7][0-9a-f]|%[2-7][0-9A-F]`)

// Flat returns out and its text without the escapes of Splits.
func Flat(out string) string {
	plain := out
	for range 4 {
		plain = escape.ReplaceAllStringFunc(plain, func(e string) string {
			n, _ := strconv.ParseUint(e[len(e)-2:], 16, 8)
			return string(rune(n))
		})
	}
	return out + "\n" + strings.NewReplacer("\x00", "", `\u0000`, "").Replace(plain)
}
