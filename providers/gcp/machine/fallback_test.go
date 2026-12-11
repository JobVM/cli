// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

// familyOrder returns the families of the candidates in order, without repeats.
func familyOrder(cs []Candidate) string {
	var out []string
	for _, c := range cs {
		if !slices.Contains(out, c.Family) {
			out = append(out, c.Family)
		}
	}
	return strings.Join(out, " ")
}

func sized(t *testing.T, z Sizer, label string) []Candidate {
	t.Helper()
	s, err := labels.Parse([]string{label})
	if err != nil {
		t.Fatal(err)
	}
	c, err := z.Candidates(s, "us-central1")
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	return c
}

// An unrestricted job gets candidates from all default families, the
// cheapest per unit of work first (WorkPrice).
func TestFallbackUnrestricted(t *testing.T) {
	for _, tc := range []struct{ label, want string }{
		{"jobvm/cpu=8", "c3d c4d c3 t2d n2d n2"},
		{"jobvm/cpu=8/spot=false", "c4d t2d c3d n2d n2 c3"},
		{"jobvm/cpu=2", "c4d t2d n2d n2"}, // c3 and c3d have no 2 vCPU shape
		{"jobvm/cpu=4/arch=arm64", "n4a c4a t2a"},
		{"jobvm/cpu=4/extras=local-ssd", "c3 n2d n2"},      // t2d has no local SSD; c3d has no 4 vCPU -lssd type
		{"jobvm/cpu=4/disk-type=pd-ssd/arch=arm64", "t2a"}, // n4a and c4a need Hyperdisk
	} {
		if got := familyOrder(sized(t, Sizer{}, tc.label)); got != tc.want {
			t.Errorf("%s: families %q, want %q", tc.label, got, tc.want)
		}
	}
}

// A family= list is the full allowed set: the job never leaves it.
func TestFallbackFamilyListIsClosed(t *testing.T) {
	for _, label := range []string{"jobvm/cpu=8/family=n2d", "jobvm/cpu=8/family=n2d+n2", "jobvm/cpu=8/family=c4*"} {
		s, _ := labels.Parse([]string{label})
		for _, c := range sized(t, Sizer{}, label) {
			if !slices.ContainsFunc(s.Families(), func(p string) bool { return match(p, c.Family) }) {
				t.Errorf("%s: candidate %s is not in the family list", label, c.MachineType)
			}
		}
	}
}

// type=, gpu= and nested-virt never fall back to other families.
func TestFallbackRestricted(t *testing.T) {
	for _, tc := range []struct{ label, want string }{
		{"jobvm/type=n2d-standard-8", "n2d-standard-8"},
		{"jobvm/type=c3-standard-8/spot=false", "c3-standard-8"},
	} {
		if got := types(sized(t, Sizer{}, tc.label)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.label, got, tc.want)
		}
	}
	if got := familyOrder(sized(t, Sizer{}, "jobvm/gpu=l4/cpu=4")); got != "g2" {
		t.Errorf("gpu: families %q, want g2", got)
	}
	if got := familyOrder(sized(t, Sizer{}, "jobvm/cpu=8/extras=nested-virt")); got != "n2" {
		t.Errorf("nested-virt: families %q, want n2", got)
	}
	for _, l := range []string{"jobvm/type=n2d-standard-8", "jobvm/family=n2d", "jobvm/gpu=l4", "jobvm/extras=nested-virt"} {
		s, _ := labels.Parse([]string{l})
		if !Restricted(s) {
			t.Errorf("%s: want restricted", l)
		}
	}
	for _, l := range []string{"jobvm", "jobvm/cpu=8/ram=32/arch=arm64", "jobvm/extras=local-ssd/spot=false"} {
		s, _ := labels.Parse([]string{l})
		if Restricted(s) {
			t.Errorf("%s: want unrestricted", l)
		}
	}
}

// Fallback off keeps one family: the first of the default list that has
// the shape.
func TestFallbackOff(t *testing.T) {
	off := Sizer{Fallback: FallbackOff}
	for _, l := range []string{"jobvm/cpu=2", "jobvm/cpu=4", "jobvm/cpu=8", "jobvm/cpu=8/spot=false"} {
		if got := familyOrder(sized(t, off, l)); got != "c4d" {
			t.Errorf("off %s: families %q, want c4d", l, got)
		}
	}
	// c3d has no 2 vCPU shape: a list with c3d first gives the next
	// family that has the shape.
	c3dFirst := Sizer{Fallback: FallbackOff, FamiliesX64: []string{"c3d", "c4d", "n2d"}}
	for _, tc := range []struct{ label, want string }{
		{"jobvm/cpu=2", "c4d"},
		{"jobvm/cpu=4", "c3d"},
		{"jobvm/cpu=8", "c3d"},
	} {
		if got := familyOrder(sized(t, c3dFirst, tc.label)); got != tc.want {
			t.Errorf("off, c3d first, %s: families %q, want %s", tc.label, got, tc.want)
		}
	}
	// No family of the list has the shape: the error of the first family.
	if _, err := (Sizer{Fallback: FallbackOff, FamiliesX64: []string{"c3d"}}).Candidates(mustParse(t, "jobvm/cpu=2"), "us-central1"); err == nil {
		t.Error("off, c3d only, cpu=2: no error")
	}
	if got := familyOrder(sized(t, off, "jobvm/cpu=8/arch=arm64")); got != "n4a" {
		t.Errorf("off arm64: families %q, want n4a", got)
	}
	z := Sizer{FamiliesX64: []string{"n2", "e2"}}
	if got := familyOrder(sized(t, z, "jobvm/cpu=8/spot=false")); got != "e2 n2" {
		t.Errorf("custom list: families %q, want e2 n2", got)
	}
	z.Fallback = FallbackOff
	if got := familyOrder(sized(t, z, "jobvm/cpu=8")); got != "n2" {
		t.Errorf("custom list off: families %q, want n2", got)
	}
}

func TestCheckFamilies(t *testing.T) {
	if err := CheckFamilies("x64", DefaultFamiliesX64); err != nil {
		t.Error(err)
	}
	if err := CheckFamilies("arm64", DefaultFamiliesArm64); err != nil {
		t.Error(err)
	}
	for _, bad := range [][]string{nil, {"zz"}, {"c4a"}} {
		if CheckFamilies("x64", bad) == nil {
			t.Errorf("%v: want error", bad)
		}
	}
	for _, v := range []string{"", "auto", "off"} {
		if _, err := ParseFallback(v); err != nil {
			t.Error(err)
		}
	}
	if _, err := ParseFallback("maybe"); err == nil {
		t.Error("maybe: want error")
	}
}

// Each default family supports spot and the 4 GB per vCPU shape.
func TestDefaultFamiliesSupportSpot(t *testing.T) {
	for _, n := range slices.Concat(DefaultFamiliesX64, DefaultFamiliesArm64) {
		f := families[n]
		if !f.Spot {
			t.Errorf("%s: no spot", n)
		}
		if _, ok := f.Ratios["standard"]; !ok {
			t.Errorf("%s: no standard shape", n)
		}
	}
}

// The candidates keep at most MaxPerFamily types of one family.
func TestMaxPerFamily(t *testing.T) {
	per := map[string]int{}
	for _, c := range sized(t, Sizer{}, "jobvm/cpu=2+/ram=8+/family=n2d") {
		per[c.Family]++
	}
	if per["n2d"] != MaxPerFamily {
		t.Errorf("n2d candidates %d, want %d", per["n2d"], MaxPerFamily)
	}
}
