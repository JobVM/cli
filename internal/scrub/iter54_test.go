// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"encoding/base64"
	"testing"
)

func TestIter54LeakShortAuthAndOpenKey(t *testing.T) {
	auth := `"auth":"` + base64.StdEncoding.EncodeToString([]byte("username12:a")) + `"`
	if got := Leak(auth); got != "registry password" {
		t.Fatalf("Leak(%q) = %q, want 'registry password'", auth, got)
	}
	if !OpenKey("-----BEGIN PRIVATE KEY-----\nabc", false) {
		t.Fatal("expected OpenKey true after BEGIN")
	}
	if OpenKey("abc\n-----END PRIVATE KEY-----", true) {
		t.Fatal("expected OpenKey false after END")
	}
	if !OpenKey("-----END PRIVATE KEY-----\n-----BEGIN PRIVATE KEY-----", false) {
		t.Fatal("expected OpenKey true after END then BEGIN")
	}
	out, _ := JSON([]byte(`{"password":"secretvalue123","num":1234,"short":123}`))
	if string(out) == `{"password":"secretvalue123","num":1234,"short":123}` {
		t.Fatalf("JSON did not scrub secret: %s", out)
	}
}
