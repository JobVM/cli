// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// The scrub rules of v1.1.0, a copy of scrub.go at that tag. Do not
// change them: TestTextNotWeakerThanV110 runs them.
type ruleV110 struct {
	re   *regexp.Regexp
	repl string
}

var rulesV110 = []ruleV110{
	{regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`), redacted},
	{regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})`), redacted},
	// GitLab tokens: runner (glrt-), personal, project and group access (glpat-).
	{regexp.MustCompile(`\bgl(rt|pat)-[A-Za-z0-9_.-]{16,}`), redacted},
	{regexp.MustCompile(`\bya29\.[0-9A-Za-z_\-.]+`), redacted},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), redacted},
	{regexp.MustCompile(`(?i)\b(bearer|basic|token)(\s+)[A-Za-z0-9._~+/=-]{8,}`), "${1}${2}" + redacted},
	{regexp.MustCompile(`(://)[^/\s:@"]+:[^/\s@"]+@`), "${1}" + redacted + "@"},
	{regexp.MustCompile(`(?i)([?&](?:x-goog-signature|x-goog-credential|x-amz-signature|x-amz-credential|x-amz-security-token|signature|sig|token|access_token|key)=)[^&\s"']+`), "${1}" + redacted},
	// key=value and "key": "value" pairs whose key names a secret.
	{regexp.MustCompile(`(?i)("?[a-z0-9_.-]*(?:secret|token|password|passwd|jit_?config|private_?key|api_?key|access_?key|credential)[a-z0-9_.-]*"?\s*[:=]\s*"?)([^\s",}&'\]]{4,})`), "${1}" + redacted},
	// Long base64 or hex blobs: a JIT config, a key, a token.
	{regexp.MustCompile(`[A-Za-z0-9+/_-]{160,}={0,2}`), redacted},
}

// textV110 is Text of v1.1.0.
func textV110(s string) string {
	for _, r := range rulesV110 {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

// The scrub must remove each value that v1.1.0 removed. The only
// exceptions are the plain words of scrub.go. The test runs both rule sets
// on the same inputs.
func TestTextNotWeakerThanV110(t *testing.T) {
	long := strings.Repeat("Ab1/", 45)
	for _, c := range []struct{ in, secret string }{
		// The regression after v1.1.0: a value that looks like a word.
		{"password: hunterpass", "hunterpass"},
		{"password: abcd", "abcd"},
		{"Password: Hunterpass", "Hunterpass"},
		{"db_password: correcthorse", "correcthorse"},
		{"passwd:hunterpass", "hunterpass"},
		{"client_secret: hunterpass", "hunterpass"},
		{"secret: open", "open"},
		{"api_key: scopes", "scopes"},
		{"gh_token: open", "open"},
		{"token: hunterpass", "hunterpass"},
		{"token=open", "open"},
		{"credential: hunterpass", "hunterpass"},
		{"Authorization: Bearer abcdefghijkl", "abcdefghijkl"},
		{"authorization: basic abcdefgh", "abcdefgh"},
		{"Authorization: token abcdefghijkl", "abcdefghijkl"},
		{"Bearer rotation-abcd", "rotation-abcd"},
		{"Bearer credential=", "credential="},
		// The other rules.
		{"password: hunterpass1", "hunterpass1"},
		{"password=hunterpass", "hunterpass"},
		{`"password": "hunterpass"`, "hunterpass"},
		{"token abc123def", "abc123def"},
		{"ghp_abcdefghijklmnopqrstuvwxyz0123", "abcdefghijklmnop"},
		{"github_pat_abcdefghijklmnopqrstuvwxyz", "abcdefghijklmnop"},
		{"glrt-abcdefghijklmnopqrst", "abcdefghijklmnop"},
		{"ya29.a0AfH6SMBxyz", "a0AfH6SMBxyz"},
		{"eyJhbGciOiJI.eyJzdWIiOiIx.SflKxwRJSMeK", "SflKxwRJSMeK"},
		{"https://user:pw@host/x", "user:pw"},
		{"https://h/o?X-Goog-Signature=abcdef", "abcdef"},
		{"-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----", "AAAA"},
		{"blob " + long, long},
	} {
		if old := textV110(c.in); strings.Contains(old, c.secret) {
			t.Errorf("v1.1.0 keeps %q in %q: the case shows nothing", c.secret, old)
		}
		if out := Text(c.in); strings.Contains(out, c.secret) || !strings.Contains(out, Redacted) {
			t.Errorf("Text(%q) = %q: v1.1.0 removed %q", c.in, out, c.secret)
		}
	}
	// The reverse: v1.1.0 changed these product texts, and Text keeps them.
	for _, in := range []string{
		"a token credential: gh.auth checks the token scopes",
		"the GitHub OIDC token exchanges; 0.50 USD/GiB",
		"token exchanges.",
		"fine-grained token: scopes not shown",
		"with no console token: open it in a browser",
		"The CLI sends a token variable only to a host that you set",
		"Basic authentication is off",
		"the bearer Authorization header",
	} {
		if textV110(in) == in {
			t.Errorf("v1.1.0 does not change %q: the case shows nothing", in)
		}
		if got := Text(in); got != in {
			t.Errorf("Text(%q) = %q: changed a plain line", in, got)
		}
	}
	// Each kept word, in each context: v1.1.0 and now differ only here.
	for w := range plainAfterToken {
		if in := "token " + w; Text(in) != in || textV110(in) == in {
			t.Errorf("%q: Text %q, v1.1.0 %q", in, Text(in), textV110(in))
		}
		if in := "password: " + w; strings.Contains(Text(in), w) {
			t.Errorf("Text(%q) = %q", in, Text(in))
		}
	}
}

// The JSON scrub removes each value that the text scrub of v1.1.0
// removed from the encoded document.
func TestJSONNotWeakerThanV110(t *testing.T) {
	raw := []byte(`{"password":12345678,"n":{"api_key":98765},"ghp_abcdefghijklmnopqrstuvwxyz0123":1,"detail":["password: hunterpass"],"secret":"two words","count":4321}`)
	old := textV110(string(raw))
	b, err := JSON(raw)
	if err != nil || !json.Valid(b) {
		t.Fatalf("%v: %s", err, b)
	}
	out := string(b)
	for _, s := range []string{"12345678", "98765", "ghp_abcdef", "hunterpass"} {
		if strings.Contains(old, s) {
			t.Errorf("v1.1.0 keeps %q: %s", s, old)
		}
		if strings.Contains(out, s) {
			t.Errorf("JSON keeps %q: %s", s, out)
		}
	}
	// v1.1.0 removed only the first word.
	if !strings.Contains(old, "words") || strings.Contains(out, "words") || !strings.Contains(out, "4321") {
		t.Errorf("v1.1.0 %s\nnow %s", old, out)
	}
}
