// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import "testing"

func TestInstallID(t *testing.T) {
	for in, want := range map[string]string{
		"":                           "jobvm",
		"jobvm":                      "jobvm",
		"JobVM-BYO":                  "jobvm-byo",
		" team_a ":                   "team-a",
		"---":                        "jobvm",
		"9lives":                     "j9lives",
		"a-very-long-install-name-x": "a-very-long-install",
	} {
		if got := InstallID(in); got != want {
			t.Errorf("InstallID(%q) = %q, want %q", in, got, want)
		}
		if got := InstallID(in); len(got) > InstallMaxLen {
			t.Errorf("InstallID(%q) = %q is too long", in, got)
		}
	}
}

// The upgrade rule: a resource without the label belongs to "jobvm".
func TestSameInstall(t *testing.T) {
	unlabeled := map[string]string{"jobvm": "runner"}
	byo := map[string]string{"jobvm": "runner", LabelInstall: "jobvm-byo"}
	def := map[string]string{"jobvm": "runner", LabelInstall: "jobvm"}
	for _, c := range []struct {
		labels  map[string]string
		install string
		want    bool
	}{
		{unlabeled, "jobvm", true},
		{unlabeled, "", true},
		{unlabeled, "jobvm-byo", false},
		{nil, "jobvm", true},
		{byo, "jobvm-byo", true},
		{byo, "jobvm", false},
		{byo, "", false},
		{def, "jobvm", true},
		{def, "jobvm-byo", false},
	} {
		if got := SameInstall(c.labels, c.install); got != c.want {
			t.Errorf("SameInstall(%v, %q) = %v", c.labels, c.install, got)
		}
	}
}
