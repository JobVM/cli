// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// F-12 (docs/research/security-review-2026-11-27.md): the install folder
// holds the state and the plan, with the setup token. It has mode 0700,
// also when it existed with a wider mode.
func TestWriteFilesFolderMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	for _, pre := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "jobvm-install")
		if pre {
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := writeFiles(dir, []genFile{{"main.tf", 0o644, "x"}}, false); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if m := st.Mode().Perm(); m != 0o700 {
			t.Errorf("existed %v: mode %o, want 700", pre, m)
		}
	}
}
