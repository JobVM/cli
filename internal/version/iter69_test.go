// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package version

import "testing"

func TestIter69SemverPreReleaseAndTrailingDash(t *testing.T) {
	if _, err := Parse("1.2.3-"); err == nil {
		t.Fatal("Parse(1.2.3-) succeeded, want error")
	}
	if got := FromModule("v1.2.3-"); got != Dev {
		t.Fatalf("FromModule(v1.2.3-) = %q, want %q", got, Dev)
	}
	a, err := Parse("1.0.0-rc.2")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse("1.0.0-rc.10")
	if err != nil {
		t.Fatal(err)
	}
	if got := Compare(a, b); got != -1 {
		t.Fatalf("Compare(rc.2, rc.10) = %d, want -1", got)
	}
	c, _ := Parse("1.0.0-alpha")
	d, _ := Parse("1.0.0-1")
	if got := Compare(d, c); got != -1 {
		t.Fatalf("Compare(1, alpha) = %d, want -1", got)
	}
}
