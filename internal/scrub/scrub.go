// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package scrub replaces values that look like secrets in text: GitHub
// and GitLab tokens, private keys, bearer tokens, JWTs, signed URL parts,
// passwords in URLs, long base64 blobs, and key=value pairs whose key names a
// secret. The diagnostic archive (jobvm logs --full) and the optimizer
// tool API (internal/optimize) use it.
package scrub

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

type scrubRule struct {
	re   *regexp.Regexp
	repl string
	// keep, when set, gets the submatch indexes of a match. It returns
	// true when the match is not a secret and stays as it is.
	keep func(s string, m []int) bool
}

// Redacted replaces a secret value.
const Redacted = "[REDACTED]"

const redacted = Redacted

var scrubRules = []scrubRule{
	{re: regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`), repl: redacted},
	{re: regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})`), repl: redacted},
	// GitLab tokens: runner (glrt-), personal, project and group access (glpat-).
	{re: regexp.MustCompile(`\bgl(rt|pat)-[A-Za-z0-9_.-]{16,}`), repl: redacted},
	{re: regexp.MustCompile(`\bya29\.[0-9A-Za-z_\-.]+`), repl: redacted},
	{re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), repl: redacted},
	// "Bearer VALUE", "Basic VALUE", "token VALUE". A word of
	// plainAfterToken stays, for example "a token credential".
	{re: regexp.MustCompile(`(?i)\b(bearer|basic|token)(\s+)([A-Za-z0-9._~+/=-]{8,})`), repl: "${1}${2}" + redacted,
		keep: func(s string, m []int) bool { return plainAfterToken[plainWord(s[m[6]:m[7]])] }},
	{re: regexp.MustCompile(`(://)[^/\s:@"]+:[^/\s@"]+@`), repl: "${1}" + redacted + "@"},
	{re: regexp.MustCompile(`(?i)([?&](?:x-goog-signature|x-goog-credential|x-amz-signature|x-amz-credential|x-amz-security-token|signature|sig|token|access_token|key)=)[^&\s"']+`), repl: "${1}" + redacted},
	// key=value and "key": "value" pairs whose key names a secret. A
	// plain "token: value" or "credential: value" without quotes is also
	// prose ("a token credential: gh.auth checks"): there a word of
	// plainAfterColon stays.
	{re: regexp.MustCompile(`(?i)("?[a-z0-9_.-]*(?:secret|token|password|passwd|jit_?config|private_?key|api_?key|access_?key|credential)[a-z0-9_.-]*"?\s*[:=]\s*"?)([^\s",}&'\]]{4,})`), repl: "${1}" + redacted,
		keep: func(s string, m []int) bool {
			return plainKey.MatchString(s[m[2]:m[3]]) && plainAfterColon[plainWord(s[m[4]:m[5]])]
		}},
	// Long base64 or hex blobs: a JIT config, a key, a token.
	{re: regexp.MustCompile(`[A-Za-z0-9+/_-]{160,}={0,2}`), repl: redacted},
}

// Text replaces values that look like secrets.
func Text(s string) string {
	for _, r := range scrubRules {
		if r.keep == nil {
			s = r.re.ReplaceAllString(s, r.repl)
			continue
		}
		s = replaceUnlessKept(s, r)
	}
	return s
}

func replaceUnlessKept(s string, r scrubRule) string {
	var b strings.Builder
	last := 0
	for _, m := range r.re.FindAllStringSubmatchIndex(s, -1) {
		if r.keep(s, m) {
			continue
		}
		b.WriteString(s[last:m[0]])
		b.Write(r.re.ExpandString(nil, r.repl, s, m))
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// The words that the scrub keeps. The lists are closed on purpose: a
// rule about the look of a value (its length, a digit) also keeps a weak
// password or a short token. Add only a word of a real product text. A
// word that is not in the lists is removed, also when it is prose.
var (
	// plainAfterToken: words after "Bearer", "Basic" or "token". The rule
	// starts at 8 characters.
	plainAfterToken = words("authentication authorization challenge credential credentials endpoint " +
		"exchange exchanges rejected replaced rotation variable verification")
	// plainAfterColon: words after "token:" or "credential:".
	plainAfterColon = words("gh.auth open scopes")
	// plainKey is a key that is also a word of a sentence. A key such as
	// "password: " or "gh_token: " is not one.
	plainKey = regexp.MustCompile(`(?i)^(token|credential): $`)
)

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// plainWord returns v in lower case, with no punctuation at its end.
func plainWord(v string) string { return strings.ToLower(strings.TrimRight(v, ".,;:")) }

// JSON replaces values that look like secrets in each string of a JSON
// document. It does not scrub the encoded text: a rule can then remove
// the backslash of an escape, and the JSON becomes invalid. A string or
// a number of 4 characters or more under a key that names a secret
// becomes Redacted. A key is also scrubbed, because it can hold a token. The output is compact JSON with sorted keys.
func JSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(jsonValue(v)); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// secretKey matches an object key that names a secret, as the key=value
// rule of scrubRules does in text.
var secretKey = regexp.MustCompile(`(?i)secret|token|password|passwd|jit_?config|private_?key|api_?key|access_?key|credential`)

func jsonValue(v any) any {
	switch x := v.(type) {
	case string:
		return Text(x)
	case []any:
		for i := range x {
			x[i] = jsonValue(x[i])
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if secretKey.MatchString(k) {
				switch p := e.(type) {
				case string:
					if len(p) >= 4 {
						e = redacted
					}
				case json.Number:
					if len(p) >= 4 {
						e = redacted
					}
				}
			}
			out[Text(k)] = jsonValue(e)
		}
		return out
	}
	return v
}

// leakRules are the strong secret shapes. The archive writer refuses a
// file that still has one after Text.
var leakRules = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})`),
	regexp.MustCompile(`\bgl(rt|pat)-[A-Za-z0-9_.-]{16,}`),
	regexp.MustCompile(`\bya29\.[0-9A-Za-z_\-]{10,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
}

// Leak returns the first strong secret shape in s, or "".
func Leak(s string) string {
	for _, re := range leakRules {
		if re.MatchString(s) {
			return re.String()
		}
	}
	return ""
}
