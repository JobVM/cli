// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"slices"
	"testing"
)

// D4: the build record switches are off by default. extras=build-<tool>
// turns one on for a job, extras=no-build-<tool> turns it off, and a
// switch needs the build part of the job profile.
func TestBuildRecords(t *testing.T) {
	withBuild := []string{"tests", "build"}
	for _, c := range []struct {
		label   string
		def     []string
		parts   []string
		want    []string
		refused bool
	}{
		{label: "jobvm", parts: withBuild, want: nil},
		{label: "jobvm/extras=build-go", parts: withBuild, want: []string{"go"}},
		{label: "jobvm/extras=build-turbo+build-gradle", parts: withBuild, want: []string{"gradle", "turbo"}},
		{label: "jobvm", def: []string{"bazel", "go"}, parts: withBuild, want: []string{"bazel", "go"}},
		{label: "jobvm/extras=no-build-go", def: []string{"bazel", "go"}, parts: withBuild, want: []string{"bazel"}},
		{label: "jobvm/extras=build-go+no-build-go", parts: withBuild, want: nil}, // the opt-out wins
		{label: "jobvm/extras=build-go", parts: []string{"tests"}, want: nil},     // no build part
		{label: "jobvm/extras=build-make", refused: true},
	} {
		s, err := Parse([]string{c.label})
		if c.refused {
			if err == nil {
				t.Errorf("%s: accepted", c.label)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if got := s.BuildRecords(c.def, c.parts); !slices.Equal(got, c.want) {
			t.Errorf("%s: BuildRecords = %v, want %v", c.label, got, c.want)
		}
	}
	s, _ := Parse([]string{"jobvm/extras=build-bazel+no-build-turbo"})
	if got := s.Extras.BuildExtras(); !slices.Equal(got, []string{"build-bazel", "no-build-turbo"}) {
		t.Errorf("BuildExtras = %v", got)
	}
}
