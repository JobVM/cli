// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package setup

import (
	"regexp"
	"strings"
	"testing"
)

// TestAppName checks the GitHub App names: at most 34 characters (the
// GitHub limit), unchanged when short, and unique for long project IDs
// with the same first characters.
func TestAppName(t *testing.T) {
	p30a := "acme-continuous-integration-01" // 30 characters, the GCP maximum
	p30b := "acme-continuous-integration-02"
	reCut := regexp.MustCompile(`^JobVM .*-[0-9a-f]{6}$`)

	cases := []struct {
		base string
		n    int
		want string // "" when the name is cut
	}{
		{"JobVM acme-ci-123", 1, "JobVM acme-ci-123"},
		{"JobVM acme-ci-123", 2, "JobVM acme-ci-123 jobvm-2"},
		{"JobVM " + strings.Repeat("a", 28), 1, "JobVM " + strings.Repeat("a", 28)}, // 34
		{"JobVM " + strings.Repeat("a", 29), 1, ""},
		{"JobVM " + p30a, 1, ""},
		{"JobVM " + p30a, 2, ""},
		{"JobVM prod-runners-1234 " + p30a, 1, ""},
		{"JobVM prod-runners-12345678 " + p30a, 1, ""}, // a space at the cut
	}
	for _, tc := range cases {
		h := &Handler{AppName: tc.base}
		got := h.appName(tc.n)
		if len(got) > AppNameMax {
			t.Errorf("%q n=%d: %q has %d characters", tc.base, tc.n, got, len(got))
		}
		if tc.want != "" && got != tc.want {
			t.Errorf("%q n=%d: got %q, want %q", tc.base, tc.n, got, tc.want)
		}
		if tc.want == "" && !reCut.MatchString(got) {
			t.Errorf("%q n=%d: got %q, want a cut name with a hash", tc.base, tc.n, got)
		}
		if strings.Contains(got, " -") || strings.HasSuffix(got, " ") {
			t.Errorf("%q n=%d: got %q with a space before the hash", tc.base, tc.n, got)
		}
		if got != FitAppName(got) {
			t.Errorf("%q n=%d: FitAppName is not stable on %q", tc.base, tc.n, got)
		}
	}

	// Two long project IDs with the same first characters get two names.
	seen := map[string]string{}
	for _, base := range []string{
		"JobVM " + p30a, "JobVM " + p30b,
		"JobVM prod " + p30a, "JobVM prod " + p30b,
		"JobVM staging " + p30a, "JobVM staging " + p30b,
	} {
		for n := 1; n <= 3; n++ {
			got := (&Handler{AppName: base}).appName(n)
			if prev, ok := seen[got]; ok {
				t.Errorf("%q and %q n=%d: same name %q", prev, base, n, got)
			}
			seen[got] = base
		}
	}
}
