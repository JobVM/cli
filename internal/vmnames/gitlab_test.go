// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vmnames

import "testing"

func TestNamesGitLab(t *testing.T) {
	n := NamesFor("")
	cases := []struct {
		project, job int64
		attempt      int
		want         string
	}{
		{380, 11, 1, "jobvm-g380-11"},
		{380, 11, 0, "jobvm-g380-11"},
		{380, 11, 2, "jobvm-g380-11-a2"},
	}
	for _, c := range cases {
		got := n.GitLab(c.project, c.job, c.attempt)
		if got != c.want {
			t.Errorf("GitLab(%d, %d, %d) = %q, want %q", c.project, c.job, c.attempt, got, c.want)
		}
		p, j, a, ok := n.ParseGitLab(got)
		if !ok || p != c.project || j != c.job || a != max(c.attempt, 1) {
			t.Errorf("ParseGitLab(%q) = %d %d %d %v", got, p, j, a, ok)
		}
		if !n.Mine(got) {
			t.Errorf("Mine(%q) = false", got)
		}
		// A GitLab name is never a GitHub job name.
		if _, _, ok := n.ParseJob(got); ok {
			t.Errorf("ParseJob(%q) is ok", got)
		}
	}
	for _, bad := range []string{"jobvm-g380", "jobvm-g-11", "jobvm-380-11", "other-g380-11", "jobvm-g380-11-h"} {
		if _, _, _, ok := n.ParseGitLab(bad); ok {
			t.Errorf("ParseGitLab(%q) is ok", bad)
		}
	}
	if _, _, _, ok := NamesFor("jobvm-byo").ParseGitLab("jobvm-g380-11"); ok {
		t.Error("another install parses the name")
	}
}

func TestNamesIsPool(t *testing.T) {
	n := NamesFor("")
	if got := n.Pool("fleet-small"); !n.IsPool(got) || !n.Mine(got) {
		t.Errorf("Pool name %q: IsPool %v Mine %v", got, n.IsPool(got), n.Mine(got))
	}
	for _, bad := range []string{"jobvm-1977", "jobvm-g380-11", "jobvm-p-small-xyz", "jobvm-p-small-12345", "other-p-small-a1b2c3"} {
		if n.IsPool(bad) {
			t.Errorf("IsPool(%q) = true", bad)
		}
	}
	if NamesFor("jobvm-byo").IsPool("jobvm-p-small-a1b2c3") {
		t.Error("another install matches the pool name")
	}
}
