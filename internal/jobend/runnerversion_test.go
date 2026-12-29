// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"strings"
	"testing"
)

// The runner user can write the runner log, so the value is not trusted.
func TestParseGuestRunnerVersion(t *testing.T) {
	for v, want := range map[string]string{
		"2.339.1":                          "2.339.1",
		"2.339.1.2":                        "2.339.1.2",
		"2":                                "",
		"2.":                               "",
		"":                                 "",
		"2.339.1-beta":                     "",
		"<b>":                              "",
		"2.339." + strings.Repeat("1", 40): "",
	} {
		g := ParseGuest(map[string]string{AttrTimeline: "agent=1795255200000 watch=1 runner_version=" + v + " registered=1795255201000"})
		if g.RunnerVersion != want || !g.JobWatch || g.Registered.IsZero() {
			t.Errorf("runner_version=%s: %q (watch %v), want %q", v, g.RunnerVersion, g.JobWatch, want)
		}
	}
}
