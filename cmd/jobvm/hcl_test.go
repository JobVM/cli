// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"slices"
	"testing"
)

// F-13: a value with ${ or %{ stays a literal in HCL, and git ls-remote
// gets the URL after "--".
func TestHCLEscapesTemplates(t *testing.T) {
	for in, want := range map[string]string{
		"plain":        `"plain"`,
		"a${b}":        `"a$${b}"`,
		"%{if x}y":     `"%%{if x}y"`,
		`q"uote`:       `"q\"uote"`,
		"$$${literal}": `"$$$${literal}"`,
	} {
		if got := hcl(in); got != want {
			t.Errorf("hcl(%q) = %s, want %s", in, got, want)
		}
	}
	args := lsRemoteArgs("--upload-pack=touch x", "v1")
	if i := slices.Index(args, "--"); i < 0 || args[i+1] != "--upload-pack=touch x" {
		t.Errorf("args %q", args)
	}
}
