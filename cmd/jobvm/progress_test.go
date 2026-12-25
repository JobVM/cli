// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"strings"
	"testing"
)

// The progress line is for a person at a terminal: never with --json, and
// not for a command with its own steps.
func TestWantsProgress(t *testing.T) {
	for args, want := range map[string]bool{
		"usage --project p":              true,
		"events --project p --list 5":    true,
		"usage --project p --json=false": true,
		"usage --project p --json":       false,
		"usage -json --project p":        false,
		"usage --json=true --project p":  false,
		"install --project p":            true,
		"install --project p --json":     false,
		"mcp --project p":                false,
		"":                               false,
	} {
		if got := wantsProgress(strings.Fields(args)); got != want {
			t.Errorf("%q: %v", args, got)
		}
	}
}

// A pipe, a file and /dev/null get no progress line.
func TestNoProgressInPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	for _, f := range []*os.File{w, null} {
		if l := startProgress([]string{"usage"}, f, f); l != nil {
			l.Stop()
			t.Errorf("a line on %s", f.Name())
		}
	}
}
