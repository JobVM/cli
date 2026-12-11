// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package version

import (
	"os"
	"strings"
	"testing"
)

func TestParseCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.1.0", "0.1.0", 0},
		{"v0.1.0", "0.1.0", 0},
		{"0.1.0", "0.2.0", -1},
		{"0.10.0", "0.9.9", 1},
		{"1.0.0-rc.1", "1.0.0", -1},
		{"1.0.0", "1.0.0-rc.1", 1},
		{"1.0.0+abc", "1.0.0", 0},
	}
	for _, c := range cases {
		a, err := Parse(c.a)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Parse(c.b)
		if err != nil {
			t.Fatal(err)
		}
		if got := Compare(a, b); got != c.want {
			t.Errorf("Compare(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	for _, bad := range []string{"", "dev", "1.2", "1.2.x", "01.2.3", "1.2.3.4"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q): want an error", bad)
		}
	}
}

func TestSame(t *testing.T) {
	if !Same("v0.1.0", "0.1.0") || Same("0.1.0", "0.1.1") || !Same("dev", "dev") || Same("dev", "0.1.0") {
		t.Fatal("Same is wrong")
	}
}

func TestGet(t *testing.T) {
	old := Version
	defer func() { Version = old }()
	Version = Dev
	if Get("0.1.0") != "0.1.0" || Get("") != Dev {
		t.Fatal("fallback")
	}
	Version = "0.2.0"
	if Get("0.1.0") != "0.2.0" {
		t.Fatal("the ldflags version must win")
	}
}

// TestVersionFileParses checks the release version in the repository root.
func TestVersionFileParses(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../VERSION")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(strings.TrimSpace(string(b))); err != nil {
		t.Fatal(err)
	}
}

// sourceRepo reports a test run in the JobVM source repository. The
// public CLI mirror jobvm/cli (scripts/cli-release.sh) has the Go
// packages only, without the Terraform module, the docs and the VERSION
// file of the source repository.
func sourceRepo() bool {
	_, err := os.Stat("../../../controller/go.mod")
	return err == nil
}

// needSourceRepo skips a test that reads files of the source repository
// when it runs in the CLI mirror. In the source repository a missing
// file still fails the test.
func needSourceRepo(t *testing.T) {
	t.Helper()
	if !sourceRepo() {
		t.Skip("not in the JobVM source repository (the CLI mirror has no Terraform module and docs)")
	}
}

func TestFromModule(t *testing.T) {
	for in, want := range map[string]string{
		"v1.2.3":                               "1.2.3",
		"v0.2.0-rc.1":                          "0.2.0-rc.1",
		"":                                     Dev,
		"(devel)":                              Dev,
		"v0.0.0-20261127101500-0123456789ab":   Dev,
		"v1.2.4-0.20261127101500-0123456789ab": Dev,
		"v1.2.3-rc.1.0.20261127101500-0123456789ab": Dev,
		"v1.2.3+dirty": Dev,
		"v1.2.4-0.20261127101500-0123456789ab+dirty": Dev,
		"1.2.3": Dev,
		"vX":    Dev,
	} {
		if got := FromModule(in); got != want {
			t.Errorf("FromModule(%q) = %q, want %q", in, got, want)
		}
	}
}
