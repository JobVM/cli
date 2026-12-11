// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"strings"
	"testing"
	"time"
)

func TestOptimizeLabels(t *testing.T) {
	for _, tc := range []struct {
		labels   []string
		optimize string
		maxStart time.Duration
		maxCost  float64
		expected time.Duration
	}{
		{[]string{"jobvm/optimize=cost"}, OptimizeCost, 0, 0, 0},
		{[]string{"jobvm/optimize=Speed/max-start=60s"}, OptimizeSpeed, time.Minute, 0, 0},
		{[]string{"jobvm/optimize=availability/expected=15m"}, OptimizeAvailability, 0, 0, 15 * time.Minute},
		{[]string{"jobvm/optimize=balanced/max-cost=0.05"}, OptimizeBalanced, 0, 0.05, 0},
		{[]string{"jobvm/optimize=off"}, OptimizeOff, 0, 0, 0},
		{[]string{"jobvm/optimize=none"}, OptimizeOff, 0, 0, 0},
		{[]string{"jobvm/max-start=90/max-cost=$0.10"}, "", 90 * time.Second, 0.10, 0},
		{[]string{"jobvm", "optimize=cost", "expected=1h"}, OptimizeCost, 0, 0, time.Hour},
		// RunsOn labels pass the JobVM keys through.
		{[]string{"runs-on=1/cpu=2/optimize=speed/max-start=45s"}, OptimizeSpeed, 45 * time.Second, 0, 0},
	} {
		s, err := Parse(tc.labels)
		if err != nil {
			t.Fatalf("%v: %v", tc.labels, err)
		}
		if s.Optimize != tc.optimize || s.MaxStart != tc.maxStart || s.MaxCost != tc.maxCost || s.Expected != tc.expected {
			t.Errorf("%v: got optimize=%q max-start=%s max-cost=%g expected=%s", tc.labels, s.Optimize, s.MaxStart, s.MaxCost, s.Expected)
		}
	}
}

func TestOptimizeLabelErrors(t *testing.T) {
	for _, tc := range []struct{ label, want string }{
		{"jobvm/optimize=fast", "optimize must be one of"},
		{"jobvm/optimize=", "optimize must be one of"},
		{"jobvm/max-start=2s", "max-start must be from"},
		{"jobvm/max-start=2h", "max-start must be from"},
		{"jobvm/max-start=soon", "max-start must be a duration"},
		{"jobvm/max-cost=0", "max-cost must be a USD amount"},
		{"jobvm/max-cost=-1", "max-cost must be a USD amount"},
		{"jobvm/max-cost=cheap", "max-cost must be a USD amount"},
		{"jobvm/expected=1s", "expected must be from"},
		{"jobvm/expected=48h", "expected must be from"},
	} {
		_, err := Parse([]string{tc.label})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.label, err, tc.want)
		}
	}
}

func TestGoal(t *testing.T) {
	parse := func(l ...string) Spec {
		s, err := Parse(l)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, tc := range []struct {
		name string
		spec Spec
		def  string
		want string
	}{
		{"no label, no default", parse("jobvm"), "", ""},
		{"no label, default", parse("jobvm"), OptimizeBalanced, OptimizeBalanced},
		{"default off", parse("jobvm"), OptimizeOff, ""},
		{"label wins", parse("jobvm/optimize=speed"), OptimizeCost, OptimizeSpeed},
		{"label off wins", parse("jobvm/optimize=off"), OptimizeCost, ""},
		{"spot= keeps the strategy", parse("jobvm/spot=price-capacity"), OptimizeCost, ""},
		{"spot=false keeps the strategy", parse("jobvm/spot=false"), OptimizeCost, ""},
		{"fallback=false keeps the strategy", parse("jobvm/fallback=false"), OptimizeCost, ""},
		{"RunsOn pco keeps the strategy", parse("runs-on=1/spot=price-capacity-optimized"), OptimizeCost, ""},
		{"RunsOn lowest-price keeps the strategy", parse("runs-on=1/spot=lowest-price"), OptimizeCost, ""},
		{"label with spot=", parse("jobvm/spot=on-demand/optimize=speed"), "", OptimizeSpeed},
	} {
		if got := tc.spec.Goal(tc.def); got != tc.want {
			t.Errorf("%s: Goal(%q) = %q, want %q", tc.name, tc.def, got, tc.want)
		}
	}
}
