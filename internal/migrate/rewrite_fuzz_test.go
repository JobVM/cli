// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package migrate

import (
	"slices"
	"strings"
	"testing"
)

// FuzzRewrite rewrites any workflow file. Only the lines of a runs-on
// value can change, and a second rewrite must change nothing.
func FuzzRewrite(f *testing.F) {
	for _, s := range []string{
		"jobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - run: |\n          runs-on: ubuntu-latest\n",
		"jobs:\r\n  a:\r\n    runs-on: [self-hosted, 'linux'] # c\r\n",
		"  runs-on:\n    - buildjet-4vcpu-ubuntu-2204\n    # c\n  x: y", "runs-on:\n  group: x\n  labels: [a]\n", "runs-on: ${{ matrix.os }}",
		"runs-on: \"ubuntu-24.04-arm\"\nruns-on: '", "runs-on:\n-\n- \n", "\truns-on: blacksmith-4vcpu-ubuntu-2404", "runs-on: runs-on,cpu=4\n",
	} {
		f.Add(s, uint8(1))
	}
	f.Fuzz(func(t *testing.T, s string, opt uint8) {
		o := Options{StandardCPU: int(opt % 5), FullImage: opt&8 != 0}
		r := Rewrite("w.yml", []byte(s), o)
		if r.Changed() != (string(r.New) != s) {
			t.Fatalf("Changed %v, the text changed %v", r.Changed(), string(r.New) != s)
		}
		// The new text without the lines of the changes.
		left := strings.SplitAfter(string(r.New), "\n")
		for _, l := range strings.SplitAfter(s, "\n") {
			if i := slices.Index(left, l); i >= 0 {
				left = slices.Delete(left, i, i+1)
			}
		}
		for _, l := range left {
			if !strings.Contains(l, "jobvm") {
				t.Fatalf("the rewrite wrote the line %q", l)
			}
		}
		if len(left) > len(r.Changes) {
			t.Fatalf("%d changes, %d new lines", len(r.Changes), len(left))
		}
		_ = r.Diff()
		if r2 := Rewrite("w.yml", r.New, o); r2.Changed() {
			t.Fatalf("a second rewrite changes %q to %q", r.New, r2.New)
		}
	})
}
