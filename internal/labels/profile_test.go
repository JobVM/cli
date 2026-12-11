// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"slices"
	"testing"
)

// allParts are the default parts: all parts but ProfileOptIn.
func allParts() map[string]bool {
	m := map[string]bool{}
	for _, p := range ProfileParts {
		if !slices.Contains(ProfileOptIn, p) {
			m[p] = true
		}
	}
	return m
}

// defaultList is allParts as a list in the order of ProfileParts.
func defaultList() []string {
	var out []string
	for _, p := range ProfileParts {
		if !slices.Contains(ProfileOptIn, p) {
			out = append(out, p)
		}
	}
	return out
}

// TestProfileParts: the job profile parts are on by default. The labels
// extras=no-<part> turn a part off; extras=<part> turns it on when the
// install default is off.
func TestProfileParts(t *testing.T) {
	all := defaultList()
	none := map[string]bool{}
	for _, c := range []struct {
		label   string
		def     map[string]bool
		want    []string
		refused bool
	}{
		{label: "jobvm", def: allParts(), want: all},
		{label: "jobvm/extras=no-cpu-profile+no-gpu", def: allParts(),
			want: []string{"offcpu", "exec-trace", "disk-io", "sched", "containers", "packages", "tests", "flows", "inventory", "build", "cache-use"}},
		{label: "jobvm/extras=no-profiling", def: allParts(), want: nil},
		{label: "jobvm/extras=no-profiling+tests", def: allParts(), want: nil}, // the opt-out wins
		{label: "jobvm/extras=no-ebpf", def: allParts(), want: nil},
		{label: "jobvm/extras=no-telemetry", def: allParts(), want: nil},
		{label: "jobvm", def: none, want: nil},
		{label: "jobvm/extras=tests+sched", def: none, want: []string{"sched", "tests"}},
		{label: "jobvm/extras=gpu", refused: true}, // gpu=KIND attaches a GPU
		{label: "jobvm/extras=profiling", def: none, want: all},
		{label: "jobvm/extras=profiling+no-sched", def: none,
			want: []string{"cpu-profile", "offcpu", "exec-trace", "disk-io", "containers", "packages", "tests", "gpu", "flows", "inventory", "build", "cache-use"}},
		{label: "jobvm/extras=no-flows", def: allParts(),
			want: []string{"cpu-profile", "offcpu", "exec-trace", "disk-io", "sched", "containers", "packages", "tests", "gpu", "inventory", "build", "cache-use"}},
		{label: "jobvm/extras=no-inventory", def: allParts(),
			want: []string{"cpu-profile", "offcpu", "exec-trace", "disk-io", "sched", "containers", "packages", "tests", "gpu", "flows", "build", "cache-use"}},
		// The opt-in parts (R8): only their own label turns them on, also
		// with extras=profiling; no-profiling turns them off.
		{label: "jobvm/extras=udp+tls-sni", def: allParts(), want: append(defaultList(), "udp", "tls-sni")},
		{label: "jobvm/extras=profiling+tls-sni", def: none, want: append(defaultList(), "tls-sni")},
		{label: "jobvm/extras=no-profiling+udp", def: allParts(), want: nil},
		{label: "jobvm/os=windows", def: allParts(), want: nil},
		{label: "jobvm/runtime=serverless", def: allParts(), want: nil},
		{label: "jobvm/extras=no-bogus", refused: true},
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
		got := s.ProfileParts(true, c.def)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: ProfileParts = %v, want %v", c.label, got, c.want)
		}
	}
	// The plugin off at install level: no part.
	s, _ := Parse([]string{"jobvm/extras=profiling"})
	if got := s.ProfileParts(false, allParts()); got != nil {
		t.Errorf("plugin off: %v", got)
	}
}

func TestRunsOnProfileExtras(t *testing.T) {
	s, err := Parse([]string{"runs-on=1/runner=2cpu-linux-x64/extras=no-offcpu+no-tests"})
	if err != nil {
		t.Fatal(err)
	}
	got := s.ProfileParts(true, allParts())
	if slices.Contains(got, "offcpu") || slices.Contains(got, "tests") || !slices.Contains(got, "cpu-profile") {
		t.Errorf("parts %v", got)
	}
}
