// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package version

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestReleased: each public release of CHANGELOG.md has its date in the build.
func TestReleased(t *testing.T) {
	b, err := os.ReadFile("../../../CHANGELOG.md")
	if os.IsNotExist(err) {
		t.Skip("this copy of the source has no CHANGELOG.md")
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range regexp.MustCompile(`(?m)^## \[([^\]]+)\] - (\S+)`).FindAllStringSubmatch(string(b), -1) {
		if strings.HasSuffix(m[1], "-internal") {
			continue
		}
		n++
		if at := Released("v" + m[1]); at.Format(time.DateOnly) != m[2] {
			t.Errorf("%s: %s, want %s. Run go generate ./cmd/jobvm in controller/", m[1], at.Format(time.DateOnly), m[2])
		}
	}
	if n == 0 || strings.Count(releasedDates, "\n") != n {
		t.Errorf("released.txt has %d lines, want %d", strings.Count(releasedDates, "\n"), n)
	}
	for _, v := range []string{"", "dev", "1.3", "99.0.0", "1.3.1-dev1"} {
		if !Released(v).IsZero() {
			t.Errorf("%q has a release date", v)
		}
	}
}
