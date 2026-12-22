// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"encoding/json"
	"strings"
	"testing"
)

// The "Bearer|Basic|token VALUE" rule redacts token-like values and keeps
// plain words (review finding L1).
func TestTextTokenWord(t *testing.T) {
	for _, in := range []string{
		"Authorization: Bearer abcdefghijklmnop",    // 16 characters
		"Authorization: Bearer abc123def",           // a digit
		"Authorization: Basic dXNlcjpwYXNzd29yZA==", // base64
		"token aBcDeFgHiJ",                          // mixed case
		"Bearer ya29.a0AfH6SMBxyzxyzxyz",
		"token ghp_abcdefghijklmnopqrstuvwxyz0123",
		"token github_pat_abcdefghijklmnopqrstuvwxyz",
		"Bearer eyJhbGciOiJIUzI1.eyJzdWIiOiIxMjM0.SflKxwRJSMeKKF2QT4",
	} {
		out := Text(in)
		if !strings.Contains(out, Redacted) {
			t.Errorf("Text(%q) = %q: nothing redacted", in, out)
		}
		if Leak(out) != "" {
			t.Errorf("Text(%q) = %q: still a leak", in, out)
		}
	}
	for _, keep := range []string{
		"gh.auth: a token credential: gh.auth checks the token scopes",
		"each Google API call of a job and the GitHub OIDC token exchanges; 0.50 USD/GiB",
		"Basic authentication is off",
		"the bearer Authorization header",
		"token exchanges.",
	} {
		if got := Text(keep); got != keep {
			t.Errorf("Text(%q) = %q: changed a plain line", keep, got)
		}
	}
}

// JSON scrubs each string and keeps the document valid (review finding M1).
func TestJSONKeepsEscapes(t *testing.T) {
	doc := map[string]any{
		"reason":  `GET "https://x/a?key=abcdef": 403`,
		"fix":     `set secret=abcd" and retry`,
		"details": []any{"Authorization: Bearer abc123def456", "plain"},
		"api_key": "k-123456",
		"n":       json.Number("3"),
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	// The old way: scrub the encoded text. It breaks the JSON.
	if json.Valid([]byte(Text(string(raw)))) {
		t.Fatal("the text scrub kept this JSON valid; the test does not show the bug")
	}
	out, err := JSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("scrubbed JSON does not parse: %v\n%s", err, out)
	}
	for _, s := range []string{"abcdef", "abcd\\\"", "abc123def456", "k-123456"} {
		if strings.Contains(string(out), s) {
			t.Errorf("scrubbed JSON has %q:\n%s", s, out)
		}
	}
	if back["details"].([]any)[1] != "plain" || back["n"].(float64) != 3 {
		t.Errorf("JSON changed a plain value:\n%s", out)
	}
	if _, err := JSON([]byte("{")); err == nil {
		t.Error("JSON accepted bad input")
	}
}

// A plain "key: value" redacts a token-like value and keeps prose.
func TestTextKeyColon(t *testing.T) {
	for _, in := range []string{"password: hunter22", "client_secret: abcDefGhi", "api_key=abcd", `"token": "abcd"`} {
		if out := Text(in); !strings.Contains(out, Redacted) {
			t.Errorf("Text(%q) = %q: nothing redacted", in, out)
		}
	}
	keep := "a token credential: gh.auth checks"
	if got := Text(keep); got != keep {
		t.Errorf("Text(%q) = %q: changed a plain line", keep, got)
	}
}
