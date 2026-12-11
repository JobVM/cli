// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"math"
	"slices"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

func mustParse(t *testing.T, label string) labels.Spec {
	t.Helper()
	s, err := labels.Parse([]string{label})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// WorkPrice divides the price by the family speed; a family without a
// measured speed keeps its price.
func TestWorkPrice(t *testing.T) {
	c := Candidate{Family: "c4d", Price: 0.148, SpotPrice: 0.0402}
	if got := WorkPrice(c, true); math.Abs(got-0.0402/1.48) > 1e-12 {
		t.Errorf("spot: %v", got)
	}
	if got := WorkPrice(c, false); math.Abs(got-0.148/1.48) > 1e-12 {
		t.Errorf("on-demand: %v", got)
	}
	e2 := Candidate{Family: "e2", Price: 0.1}
	if got := WorkPrice(e2, true); got != 0.1 {
		t.Errorf("e2 without a spot price: %v, want the on-demand price", got)
	}
}

// The default job sizes with the default lists and the cost-per-work sort
// (docs/research/machine-families-2026-11-28.md, operator decision
// 2026-11-28). The default strategy (spot-first) sorts by the spot price.
func TestWorkPriceDefaultPicks(t *testing.T) {
	for _, tc := range []struct{ label, first, second string }{
		{"jobvm/cpu=2", "c4d-standard-2", "t2d"}, // c3d and c3 have no 2 vCPU shape
		{"jobvm/cpu=4", "c3d-standard-4", "c4d"},
		{"jobvm/cpu=8", "c3d-standard-8", "c4d"},
		// arm64: n4a first (spot 0.025004, 0.050008 and 0.100016 USD/h
		// in docs/prices.csv of 2026-11-28, speed 1.58), c4a second.
		{"jobvm/cpu=2/arch=arm64", "n4a-standard-2", "c4a"},
		{"jobvm/cpu=4/arch=arm64", "n4a-standard-4", "c4a"},
		{"jobvm/cpu=8/arch=arm64", "n4a-standard-8", "c4a"},
		{"jobvm/cpu=8/arch=arm64/spot=false", "n4a-standard-8", "c4a"},
	} {
		cs := sized(t, Sizer{}, tc.label)
		if cs[0].MachineType != tc.first {
			t.Errorf("%s: first %s, want %s (%v)", tc.label, cs[0].MachineType, tc.first, workList(cs))
		}
		// The second family of the sort is the first fallback of a quota
		// or capacity error in the home region.
		fam := familyOrder(cs)
		if got := secondFamily(cs); got != tc.second {
			t.Errorf("%s: second family %s, want %s (%s)", tc.label, got, tc.second, fam)
		}
	}
}

func secondFamily(cs []Candidate) string {
	var seen []string
	for _, c := range cs {
		if !slices.Contains(seen, c.Family) {
			seen = append(seen, c.Family)
		}
	}
	if len(seen) < 2 {
		return ""
	}
	return seen[1]
}

func workList(cs []Candidate) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.MachineType)
	}
	return out
}
