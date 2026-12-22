// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"encoding/base64"
	"math/rand"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/scrub/scrubtest"
)

// The ways of a shell, of YAML and of Python to write a value.
func TestTextShellAndYAMLValues(t *testing.T) {
	for _, in := range []string{
		`password='it'\''s hunter22'`, `password='long it'\''s hunter22'`, `password='long it'"'"'s hunter22'`,
		`+ bash -c 'password='\''hunter22'\'''`,
		`password = """hunter22"""`, `password = '''hunter22'''`, `password := "hunter22"`,
		"password: |\n  hunter22", "password: >-\r\n    hunter22", `password: !!str hunter22`,
		"docker login --username u --password hunter22 ghcr.io", "tool --api-key hunter22", `["--password","x"] ["--password", "hunter22"]`,
		"tool --db-password 'hunter22'", "AccountKey=hunter22;",
	} {
		if out := Text(in); strings.Contains(out, "hunter22") {
			t.Errorf("Text(%q) = %q", in, out)
		}
	}
	for _, in := range []string{
		"docker login --password-stdin ghcr.io", "docker build --secret id=npmrc,src=.npmrc .", "tool --secret --verbose", `tool --password "$PASSWORD"`,
		"tool --token-file /run/file", "x := 1 // the key", `password="" next="abcd"`,
	} {
		if out := Text(in); out != in {
			t.Errorf("Text(%q) = %q", in, out)
		}
	}
}

// A line of a GitHub log starts with a time stamp. The last word of the line
// before can name a secret.
func TestTextKeepsTimeStamps(t *testing.T) {
	for _, end := range []string{"a new token", "a new \x1b[36;1mtoken\x1b[0m", "with basic", "  token:", "password =", "tool --password"} {
		in := "2026-12-22T05:13:00.1234567Z " + end + "\n2026-12-22T05:13:00.1234568Z shell: bash\n"
		if out := Text(in); out != in {
			t.Errorf("Text(%q) = %q", in, out)
		}
	}
}

func TestTextInvisibleInToken(t *testing.T) {
	r := rand.New(rand.NewSource(12))
	for _, sign := range []string{"\u2066", "\u180e", "\ufe0f", "\u034f", "\U000e0041", "\u061c", "\u3164", "\u200d",
		"[33m"} { // a color that lost its ESC
		tok := scrubtest.Tokens(r)[0]
		in := tok.Text[:12] + sign + tok.Text[12:]
		if out := Text(in); out != Redacted {
			t.Errorf("%+q: %q", sign, out)
		}
	}
}

// An octal escape gives its own character: before, \033 became \013.
func TestUnescapeOctal(t *testing.T) {
	for in, want := range map[string]string{`\033`: "\x1b", `\160`: "p", `\075`: "=", `\377`: "\xff"} {
		if got, n := unescape([]byte(in)); got != want || n != 4 {
			t.Errorf("unescape(%q) = %q, %d", in, got, n)
		}
	}
	tok := scrubtest.Tokens(rand.New(rand.NewSource(13)))[0]
	if out := Text(`gh\160_` + tok.Text[4:]); out != Redacted {
		t.Errorf("%q", out)
	}
}

// Before, the check took a short JSON list for a class of a regular
// expression and did not read it.
func TestLeakInJSONList(t *testing.T) {
	tok := scrubtest.Tokens(rand.New(rand.NewSource(15)))[0]
	if Leak(`{"a":["`+tok.Text[:4]+"''"+tok.Text[4:]+`","x"]}`) == "" {
		t.Error("the check finds nothing")
	}
}

func TestTextOtherKeyForms(t *testing.T) {
	body := "\n\nKEYLINE1" + strings.Repeat("aB3d", 14) + "\nKEYLINE2==\n"
	for _, k := range [][2]string{
		{"-----BEGIN PGP " + "PRIVATE KEY BLOCK-----", "-----END PGP " + "PRIVATE KEY BLOCK-----"},
		{"---- BEGIN SSH2 ENCRYPTED " + "PRIVATE KEY ----", "---- END SSH2 ENCRYPTED " + "PRIVATE KEY ----"},
	} {
		in := "before " + k[0] + body + k[1] + " after"
		if out := Text(in); out != "before "+Redacted+" after" {
			t.Errorf("%q", out)
		}
		if OpenKey(in, false) || !OpenKey(k[0]+body, false) || OpenKey(body+k[1], true) {
			t.Errorf("%s: OpenKey is wrong", k[0])
		}
	}
}

// A scanner prints the begin line of a key with no key. The log after it
// must not go.
func TestTextKeyWithoutEnd(t *testing.T) {
	begin := "-----BEGIN RSA " + "PRIVATE KEY-----"
	lines := strings.Repeat("KEYLINE\n", MaxKeyLines-1)
	out := Text("rule: " + begin + "\n" + lines + strings.Repeat("the log\n", 100))
	if strings.Contains(out, "KEYLINE") || strings.Count(out, "the log\n") != 100 {
		t.Errorf("%d normal lines stay", strings.Count(out, "the log\n"))
	}
	// A long key with its end line goes as a whole.
	end := "-----END RSA " + "PRIVATE KEY-----"
	if out := Text(begin + "\n" + lines + lines + end + "x"); out != Redacted+"x" {
		t.Errorf("a long key: %d bytes stay", len(out))
	}
}

// The base64 text can come after a part of a path.
func TestTextBase64TokenInPath(t *testing.T) {
	tok := scrubtest.Tokens(rand.New(rand.NewSource(14)))[0]
	for _, before := range []string{"", "a", "ab", "abc", "path/", "a/b/"} {
		in := "." + before + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok.Text))
		if out := Text(in); out != "."+Redacted {
			t.Errorf("%q: %q", before, out)
		}
	}
}
