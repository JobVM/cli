// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"strings"
	"testing"
)

func TestScrubAWSKeyWithUnderscoreSuffix(t *testing.T) {
	key := "AKIAIOSFODNN7EXAMPLE"
	got := Text("val=" + key + "_suffix")
	if strings.Contains(got, key) {
		t.Fatalf("AWS key leaked in %q", got)
	}
}

func TestScrubJSONPrefixedAuthKey(t *testing.T) {
	val := "dXNlcjpwYXNz"
	raw := []byte(`{"basic_auth":"` + val + `","registry_auth":"` + val + `"}`)
	got, err := JSON(raw)
	if err != nil {
		t.Fatalf("JSON: %v", err)
	}
	if strings.Contains(string(got), val) {
		t.Fatalf("prefixed auth value leaked in %s", got)
	}
}
