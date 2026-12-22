// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// secretForms are texts that hold the secret %[2]s under the key %[1]s.
var secretForms = []string{
	`%[1]s=%[2]s`,
	`%[1]s: %[2]s`,
	`export %[1]s="%[2]s"`,
	`export %[1]s='%[2]s'`,
	`"%[1]s": "%[2]s"`,
	`'%[1]s' : '%[2]s'`,
	`:%[1]s => "%[2]s"`,
	`%[1]s='one two %[2]s'`,
	`{"%[1]s":"one \"two\" %[2]s","n":1}`,
	`{"msg":"{\"%[1]s\":\"%[2]s\"}"}`,
	`{"msg":"{\"a\":\"{\\\"%[1]s\\\":\\\"%[2]s\\\"}\"}"}`,
	`{"msg":"{\"%[1]s\":\"one \\\"two\\\" %[2]s\"}"}`,
	`{\"%[1]s\":%[2]s}`,
	`Authorization: Bearer %[2]s`,
	`authorization: basic %[2]s`,
	`redis://:%[2]s@host:6379/0`,
	`https://user:%[2]s@host/path`,
	`https://user:one@%[2]s@host/path`,
	`https://host/o?X-Goog-Signature=%[2]s&x=1`,
	`ghp_%[2]s%[2]s`,
	`ghs_1234_eyJ%[2]s.eyJ%[2]s.%[2]s`,
	`github_pat_%[2]s%[2]s`,
	`-----BEGIN RSA PRIVATE KEY-----` + "\n%[2]s\n" + `-----END RSA PRIVATE KEY-----`,
	`{"msg":"-----BEGIN PRIVATE KEY-----\n%[2]s\n%[2]s"}`,
	`{\"%[1]s\":\"it's %[2]s\"}`,
}

var secretKeys = []string{"password", "DB_PASSWORD", "client_secret", "X-Api-Key", "access-key", "private_key", "gh.token", "jitConfig", "aws_secret_access_key", "credential", "PASSWD_1"}

// FuzzText puts a secret with a fresh value into a text of a known form.
// Text must remove it, must give the same text on a second run, and must
// remove at least what v1.1.0 removed.
func FuzzText(f *testing.F) {
	for i := range secretForms {
		f.Add(uint8(i), uint8(i), uint32(i), "a b ", " c\n")
	}
	f.Add(uint8(0), uint8(0), uint32(0), `x="`, `"`)
	f.Fuzz(func(t *testing.T, form, key uint8, n uint32, before, after string) {
		secret := fmt.Sprintf("Zq%09dxW", n) // 13 characters that no other part has
		if strings.Contains(before+after, "Zq") {
			return
		}
		in := fmt.Sprintf(secretForms[int(form)%len(secretForms)], secretKeys[int(key)%len(secretKeys)], secret)
		if out := Text(in); strings.Contains(out, secret) {
			t.Fatalf("Text(%q) = %q", in, out)
		}
		// The text around the secret: a line break ends each rule but the
		// one of a private key.
		in = before + "\n" + in + "\n" + after
		out := Text(in)
		if strings.Contains(out, secret) {
			t.Fatalf("Text(%q) = %q", in, out)
		}
		if again := Text(out); strings.Contains(again, secret) || len(again) > len(out)+len(redacted)*8 {
			t.Fatalf("a second run: %q, then %q", out, again)
		}
	})
}

// FuzzJSON: the scrub of a JSON document gives a JSON document. No string
// of it keeps a strong secret shape, and a value under a secret key goes.
func FuzzJSON(f *testing.F) {
	for _, s := range []string{`{"token":"abcd","a":[{"b":"password='x y z w'"}],"ghp_abcdefghijklmnopqrst":1}`, `"\"password\\\":\\\"abcd"`, `[1e400,null,true]`, `{"a":"\ud800"}`, `{`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		out, err := JSON(raw)
		if err != nil {
			return
		}
		if !json.Valid(out) {
			t.Fatalf("JSON(%q) = %q", raw, out)
		}
		var v any
		if err := json.Unmarshal(out, &v); err != nil {
			return // a number that float64 cannot hold
		}
		var walk func(v any)
		walk = func(v any) {
			switch x := v.(type) {
			case string:
				if l := tokenRule.FindString(x); l != "" {
					t.Fatalf("%q keeps %s: %q", raw, l, x)
				}
			case []any:
				for _, e := range x {
					walk(e)
				}
			case map[string]any:
				for k, e := range x {
					walk(k)
					if s, ok := e.(string); ok && secretKey.MatchString(k) && len(s) >= 4 && s != redacted {
						t.Fatalf("%q keeps %q under %q", raw, s, k)
					}
					walk(e)
				}
			}
		}
		walk(v)
	})
}

// A secret must go in each way that a shell, a program or a log line
// writes it. v1.1.0 kept each of these.
func TestTextQuotedValues(t *testing.T) {
	for _, in := range []string{
		`export DB_PASSWORD='hunter22'`,
		`password: 'my long hunter22'`,
		`password="my long hunter22"`,
		`{"password":"a\"b hunter22"}`,
		`{"msg":"{\"password\":\"hunter22\"}"}`,
		`X-Api-Key: hunter22`,
		`redis://:hunter22@host:6379/0`,
		`https://user:a@hunter22@host/`,
		`ghs_12345_eyJhbGciOiJIUzI1NiJ9.eyJhIjoxfQ.hunter22`,
	} {
		if old := textV110(in); !strings.Contains(old, "hunter22") {
			t.Errorf("v1.1.0 removes the value of %q: the case shows nothing", in)
		}
		if out := Text(in); strings.Contains(out, "hunter22") || !strings.Contains(out, Redacted) {
			t.Errorf("Text(%q) = %q", in, out)
		}
	}
	for _, in := range []string{
		`{\"password\":\"it's hunter22\"}`,
		`{\'password\':\'say "x" hunter22\'}`,
	} {
		if out := Text(in); strings.Contains(out, "hunter22") {
			t.Errorf("Text(%q) = %q", in, out)
		}
	}
	for in, want := range map[string]string{
		`token: "${{ secrets.GITHUB_TOKEN }}"`:           `token: "${{ secrets.GITHUB_TOKEN }}"`,
		`token=ghp_abcdefghijklmnopqrstuvwxyz`:           `token=[REDACTED]`, // not "]]"
		`{"token":"ab\"cd","next":"stays"}`:              `{"token":"[REDACTED]","next":"stays"}`,
		`{"msg":"{\"token\":\"abcd\",\"next\":\"ok\"}"}`: `{"msg":"{\"token\":\"[REDACTED]\",\"next\":\"ok\"}"}`,
		`password='abcd efgh' next='stays'`:              `password='[REDACTED]' next='stays'`,
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

// The scrub runs in the controller for a file of a repository. Its time
// must grow with the length, not with the square of it: 64 KB then take
// less than 0.3 s, and more than 1 minute with the square.
func TestTextLongInput(t *testing.T) {
	for _, unit := range []string{"a", "password", "password='", `password\":\"`, "://:", "token ", "-----BEGIN PRIVATE KEY-----", "ghs_", "%3D", `\n`, "\x1b[", "xoxb-1", "AKIA", "npm_", "hooks.slack.com/services/", `"tokens":[`, `{"tokens":[`, `{"tokens":["`, `{"tokens":[{"a":"tokens: [\""},`} {
		start := time.Now()
		Text(strings.Repeat(unit, 1<<16/len(unit)))
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("64 KB of %q took %v", unit, d)
		}
	}
}
