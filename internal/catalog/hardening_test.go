// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"math"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

func TestRepoLimitsSmallMaxRAMDoesNotDisableMaxCPU(t *testing.T) {
	l := Limits{MaxCPU: 4, MaxRAMGB: 2}
	s := labels.Defaults()
	s.CPU = 2
	s.RAMGB = 0
	if err := l.apply(&s, ".github/jobvm.yml"); err == nil {
		t.Fatal("expected MaxRAMGB=2 without ram= to be rejected")
	}
}

func TestLockedKeysCanonicalAndCaseInsensitive(t *testing.T) {
	c := &Catalog{
		Presets: map[string]*Preset{
			"small": {
				Name:   "small",
				Labels: "cpu=2/ram=8",
				Locked: []string{"RAM", "mem", "machine"},
			},
		},
	}
	for _, lbl := range []string{
		"jobvm/runner=small/ram=16",
		"jobvm/runner=small/mem=16",
		"jobvm/runner=small/type=n2d-standard-4",
	} {
		if _, err := c.ResolveRepo([]string{lbl}, "org/repo", nil); err == nil {
			t.Fatalf("expected override %q to be refused", lbl)
		}
	}
}

func TestCronHugeStepDoesNotOverflow(t *testing.T) {
	c, err := ParseCron("59/9223372036854775807 * * * *")
	if err != nil {
		t.Fatalf("ParseCron: %v", err)
	}
	if c.min != 1<<59 {
		t.Fatalf("cron minutes bitset = %#x, want %#x", c.min, uint64(1<<59))
	}
}

func TestPoolRejectsNaNAndInf(t *testing.T) {
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		p := &Pool{MaxUSDMonth: v}
		if err := p.check(); err == nil {
			t.Fatalf("expected MaxUSDMonth=%v to be rejected", v)
		}
		if _, ok := p.LimitSize(1); ok {
			t.Fatalf("expected LimitSize with MaxUSDMonth=%v to return ok=false", v)
		}
	}
}
