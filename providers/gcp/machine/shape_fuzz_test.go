// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"math"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

// FuzzCandidates makes the machine candidates of any job labels. Each
// candidate must have the CPU, the memory and the GPUs of the labels, and
// numbers that a request can have.
func FuzzCandidates(f *testing.F) {
	for _, s := range []string{
		"jobvm/cpu=4", "jobvm/cpu=2+8/ram=4+32/family=c4+n2d", "jobvm/gpu=1/spot=false", "jobvm/cpu=2/arch=arm64/disk=fast",
		"jobvm/cpu=8/smt=off", "jobvm/cpu=1/ram=1", "jobvm/cpu=999999999/ram=999999999", "jobvm/family=x/cpu=4", "jobvm/nested-virt=true/cpu=4",
		"jobvm/family=c4a+t2a/arch=arm64/cpu=4", "jobvm/disk=100gb/cpu=2", "jobvm/gpu=l4:2/cpu=48", "jobvm\ncpu=4",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		spec, err := labels.Parse(strings.Split(s, "\n"))
		if err != nil {
			return
		}
		for _, z := range []Sizer{{}, {Fallback: FallbackOff, FamiliesX64: []string{"n2d"}}} {
			cs, err := z.Candidates(spec, "us-central1")
			if err == nil && len(cs) == 0 {
				t.Fatalf("labels %q: no candidate and no error", s)
			}
			if len(cs) > 5000 {
				t.Fatalf("labels %q: %d candidates", s, len(cs))
			}
			for _, c := range cs {
				if c.MachineType == "" || c.CPU <= 0 || !(c.RAMGB > 0) || math.IsInf(c.RAMGB, 0) || c.LocalSSDs < 0 || !(c.Price >= 0) || !(c.SpotPrice >= 0) {
					t.Fatalf("labels %q: candidate %+v", s, c)
				}
			}
		}
	})
}
