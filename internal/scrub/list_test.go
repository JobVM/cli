// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"strings"
	"testing"
)

// A list under a key that names a secret has secrets.
func TestJSONSecretList(t *testing.T) {
	const v = "Zq7Rt2Lm9Xw4"
	for in, want := range map[string]string{
		`{"tokens":["` + v + `",["` + v + `"],12345,true]}`: `{"tokens":["[REDACTED]",["[REDACTED]"],"[REDACTED]",true]}`,
		`{"names":["` + v + `"],"n":[12345]}`:               `{"names":["` + v + `"],"n":[12345]}`,
		`{"tokens":[{"name":"` + v + `"}]}`:                 `{"tokens":[{"name":"` + v + `"}]}`,
	} {
		if got, err := JSON([]byte(in)); err != nil || string(got) != want {
			t.Errorf("%s: got %s, %v", in, got, err)
		}
	}
}

func TestPassphrase(t *testing.T) {
	const v = "Zq7Rt2Lm9Xw4"
	for _, s := range []string{"passphrase=" + v, "GPG_PASSPHRASE: " + v, "gpg --passphrase " + v} {
		if got := Text(s); strings.Contains(got, v) {
			t.Errorf("%q gives %q", s, got)
		}
	}
}

// Text removes the strings and the numbers of a list as JSON does, also
// when the list is a part of a log line, in a string, or cut.
func TestTextSecretList(t *testing.T) {
	const v, r = "Zq7Rt2Lm9Xw4", "[REDACTED]"
	for in, want := range map[string]string{
		`{"passwords":["` + v + `"]}`:                                              `{"passwords":["` + r + `"]}`,
		`12:00 INFO got {"tokens": ["` + v + `", "x\"y ` + v + `"], "n": "ok"}`:    `12:00 INFO got {"tokens": ["` + r + `", "` + r + `"], "n": "ok"}`,
		`{"tokens":[["a",["` + v + `"]],123456,true,null,"` + v + `"],"n":[1234]}`: `{"tokens":[["a",["` + r + `"]],` + r + `,true,null,"` + r + `"],"n":[1234]}`,
		// In an object, the own key of a value decides.
		`{"tokens":[{"name":"main","ids":["abcd"],"password":"` + v + `"},"` + v + `"]}`: `{"tokens":[{"name":"main","ids":["abcd"],"password":"` + r + `"},"` + r + `"]}`,
		`{"tokens":[{"name":"main","keys":{"secrets":["` + v + `"]}}]}`:                  `{"tokens":[{"name":"main","keys":{"secrets":["` + r + `"]}}]}`,
		`{"tokens":[{"msg":"passwords: ['` + v + `']"}]}`:                                `{"tokens":[{"msg":"passwords: ['` + r + `']"}]}`,
		// JSON in a string of JSON.
		`{"msg":"{\"passwords\":[\"` + v + `\",\"a\\\"b ` + v + `\"]}","n":"ok"}`: `{"msg":"{\"passwords\":[\"` + r + `\",\"` + r + `\"]}","n":"ok"}`,
		// A line that is cut in the list.
		`{"passwords":["` + v + `","Zq7Rt2`:             `{"passwords":["` + r + `","` + r,
		`{"passwords":["` + v + `",{"a":["b"],"c`:       `{"passwords":["` + r + `",{"a":["b"],"c`,
		`{"passwords":["` + v + "\n\"next\" stays":      `{"passwords":["` + r + "\n\"next\" stays",
		`{"passwords":["` + v + "\",\nnext line [1234]": `{"passwords":["` + r + "\",\nnext line [1234]",
		// A list on many lines, also with the time of a GitHub log.
		"\"passwords\": [\n  \"" + v + "\",\n  \"" + v + "\"\n],\n\"n\": \"ok\"":                            "\"passwords\": [\n  \"" + r + "\",\n  \"" + r + "\"\n],\n\"n\": \"ok\"",
		"\"passwords\": [\n2026-12-22T09:55:00.1234567Z   \"" + v + "\"\n2026-12-22T09:55:00.1234567Z ] ok": "\"passwords\": [\n2026-12-22T09:55:00.1234567Z   \"" + r + "\"\n2026-12-22T09:55:00.1234567Z ] ok",
		// No comma: the print form of a list in Go.
		`tokens=["` + v + `" "` + v + `"] n="ok"`: `tokens=["` + r + `" "` + r + `"] n="ok"`,
		`{"tokens":[["ab"] word, "` + v + `"]}`:   `{"tokens":[["ab"] ` + r + `, "` + r + `"]}`,
		// Not a secret.
		`{"names":["` + v + `"],"tokens":[]}`:        `{"names":["` + v + `"],"tokens":[]}`,
		`{"tokens":["${{ secrets.GITHUB_TOKEN }}"]}`: `{"tokens":["${{ secrets.GITHUB_TOKEN }}"]}`,
	} {
		got := Text(in)
		if got != want {
			t.Errorf("Text(%q)\n got %q\nwant %q", in, got, want)
		}
		if again := Text(got); again != got {
			t.Errorf("a second run of %q gives %q", got, again)
		}
	}
	for _, in := range []string{"tokens: [" + v + ", 'x " + v + "']", "tokens = [\n  " + v + ",\n  " + v + "\n]"} {
		if got := Text(in); strings.Contains(got, v) {
			t.Errorf("Text(%q) = %q", in, got)
		}
	}
}
