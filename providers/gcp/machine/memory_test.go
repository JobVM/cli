// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"math"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

// The nominal memory of each family and size is the memoryMb of
// "gcloud compute machine-types list" (us-central1-a, 2026-11-28).
func TestNominalMemory(t *testing.T) {
	for mt, gib := range map[string]float64{
		"c4d-standard-2": 7, "c4d-standard-4": 15, "c4d-standard-8": 31, "c4d-standard-16": 62,
		"c4d-standard-8-lssd": 31, "c4d-highcpu-2": 3, "c4d-highmem-2": 15, "c4d-highmem-8": 63,
		"c4-standard-2": 7, "c4-standard-4": 15, "c4-standard-8": 30, "c4-highcpu-4": 8, "c4-highmem-4": 31,
		"c3d-standard-4": 16, "c3d-highcpu-30": 59, "c3-standard-8": 32,
		"n2d-standard-2": 8, "n2d-highmem-4": 32, "n2-standard-4": 16, "n2-highmem-128": 864,
		"t2d-standard-2": 8, "n4-standard-4": 16, "e2-standard-2": 8, "n1-standard-2": 7.5,
		"c4a-standard-2": 8, "c4a-standard-8-lssd": 32, "t2a-standard-4": 16,
		"n2d-custom-2-6144": 6,
	} {
		if got := RAMGB(mt); got != gib {
			t.Errorf("%s: %v GiB, want %v", mt, got, gib)
		}
	}
}

// measuredMiB is the MemTotal in MiB (job.usage mem_total_mb, dev,
// 2026-11-25 to 2026-11-28; the lowest value of each type).
var measuredMiB = map[string]int{
	"c3-standard-4": 15984, "c3-standard-8": 32087, "c3d-standard-4": 15985, "c3d-standard-8": 32088,
	"c3d-standard-16": 64293, "c4-standard-4": 14976, "c4a-standard-2": 7911, "c4a-standard-4": 15947,
	"c4a-standard-8": 32018, "c4d-standard-2": 6926, "c4d-standard-4": 14977, "c4d-standard-8": 31080,
	"c4d-standard-16": 62277, "n2-standard-2": 7934, "n2-standard-4": 15985, "n2-standard-8": 32088,
	"n2d-standard-2": 7933, "n2d-standard-4": 15985, "n2d-standard-8": 32088, "n4-standard-4": 15984,
	"t2a-standard-2": 7911, "t2a-standard-4": 15947, "t2a-standard-8": 32018, "t2d-standard-2": 7933,
	"t2d-standard-4": 15985, "t2d-standard-8": 32088,
}

// The usable memory of a type is not more than the measured MemTotal,
// and not more than 2 % below it.
func TestUsableMatchesMeasured(t *testing.T) {
	for mt, mib := range measuredMiB {
		u := UsableGB(mt) * 1024
		if u > float64(mib) || u < float64(mib)*0.98 {
			t.Errorf("%s: usable %.0f MiB, measured MemTotal %d MiB", mt, u, mib)
		}
	}
	for _, f := range FamilyNames() {
		if r := UsableRatio(f); r < RAMFloor || r > 1 {
			t.Errorf("family %s: usable ratio %v; a full-memory shape must pass the floor %v", f, r, RAMFloor)
		}
	}
}

// A job with a ram key gets a shape with enough usable memory, per
// family and size. "-" is no shape (an error).
func TestRAMRequestUsable(t *testing.T) {
	for _, tc := range []struct{ label, want string }{
		// 2 vCPU, 8 GB: c4d-standard-2 and c4-standard-2 have 7 GiB.
		{"jobvm/cpu=2/ram=8/family=c4d", "-"},
		{"jobvm/cpu=2/ram=8+/family=c4d", "c4d-highmem-2"},
		{"jobvm/cpu=2/ram=8+16/family=c4d", "c4d-highmem-2"},
		{"jobvm/cpu=2/ram=8/family=c4", "-"},
		{"jobvm/cpu=2/ram=8+/family=c4", "c4-highmem-2"},
		{"jobvm/cpu=2/ram=8/family=n2d", "n2d-standard-2"},
		{"jobvm/cpu=2/ram=8/family=n2", "n2-standard-2"},
		{"jobvm/cpu=2/ram=8/family=t2d", "t2d-standard-2"},
		{"jobvm/cpu=2/ram=8/family=n4", "n4-standard-2"},
		{"jobvm/cpu=2/ram=8/family=e2", "e2-standard-2"},
		{"jobvm/cpu=2/ram=8/arch=arm64/family=c4a", "c4a-standard-2"},
		{"jobvm/cpu=2/ram=8/arch=arm64/family=t2a", "t2a-standard-2"},
		// A request at the nominal memory of c4d-standard-2.
		{"jobvm/cpu=2/ram=7/family=c4d", "c4d-standard-2"},
		// 4 vCPU, 16 GB: c4d and c4 have 15 GiB.
		{"jobvm/cpu=4/ram=16/family=c4d", "-"},
		{"jobvm/cpu=4/ram=16/family=c4", "-"},
		{"jobvm/cpu=4/ram=16/family=c3d", "c3d-standard-4"},
		{"jobvm/cpu=4/ram=16/family=c3", "c3-standard-4"},
		{"jobvm/cpu=4/ram=16/family=n4", "n4-standard-4"},
		{"jobvm/cpu=4/ram=16/arch=arm64/family=c4a", "c4a-standard-4"},
		// 8 and 16 vCPU: c4d has 31 and 62 GiB (usable 30.3 and 60.5 GiB).
		{"jobvm/cpu=8/ram=32/family=c4d", "-"},
		{"jobvm/cpu=16/ram=64/family=c4d", "-"},
		{"jobvm/cpu=8/ram=32/family=c3d", "c3d-standard-8"},
		{"jobvm/cpu=16/ram=64/family=n2d", "n2d-standard-16"},
		// highcpu: c4d-highcpu-4 has 7 GiB, n2d-highcpu-8 has 8 GiB.
		{"jobvm/cpu=4/ram=8/family=c4d", "-"},
		{"jobvm/cpu=8/ram=8/family=n2d", "n2d-highcpu-8"},
		// A custom shape has the requested memory (n2d: 96.8 % usable).
		{"jobvm/cpu=2/ram=6/family=n2d", "n2d-custom-2-6144"},
	} {
		s, err := labels.Parse([]string{tc.label})
		if err != nil {
			t.Fatal(err)
		}
		c, err := Candidates(s, "us-central1")
		got := "-"
		if err == nil {
			got = c[0].MachineType
		} else if !strings.Contains(err.Error(), "usable memory") {
			t.Errorf("%s: the error does not tell the rule: %v", tc.label, err)
		}
		if got != tc.want {
			t.Errorf("%s: got %s, want %s (err %v)", tc.label, got, tc.want, err)
		}
		for _, x := range c {
			if lo := s.RAMGB; float64(lo)*RAMFloor > UsableGB(x.MachineType)+1e-9 {
				t.Errorf("%s: %s has usable %.2f GiB, below %v × %d", tc.label, x.MachineType, UsableGB(x.MachineType), RAMFloor, lo)
			}
		}
	}
}

// A default job with ram=8 gets no c4d shape; without a ram key it gets
// c4d-standard-2 (no change).
func TestRAMRequestDefaults(t *testing.T) {
	c := sized(t, Sizer{}, "jobvm/cpu=2")
	if c[0].MachineType != "c4d-standard-2" || c[0].RAMGB != 7 {
		t.Errorf("cpu=2: %s %v GiB, want c4d-standard-2 7", c[0].MachineType, c[0].RAMGB)
	}
	c = sized(t, Sizer{}, "jobvm/cpu=2/ram=8")
	if got := familyOrder(c); strings.Contains(got, "c4d") || c[0].MachineType != "t2d-standard-2" {
		t.Errorf("cpu=2/ram=8: %s (%s), want t2d-standard-2 first and no c4d", c[0].MachineType, got)
	}
	c = sized(t, Sizer{Fallback: FallbackOff}, "jobvm/cpu=2/ram=8")
	if c[0].MachineType != "n2d-standard-2" {
		t.Errorf("fallback off, cpu=2/ram=8: %s, want n2d-standard-2 (c4d has no shape, c3d has no 2 vCPU)", c[0].MachineType)
	}
	c = sized(t, Sizer{}, "jobvm/cpu=4/ram=16")
	if got := familyOrder(c); strings.Contains(got, "c4d") {
		t.Errorf("cpu=4/ram=16: %s, want no c4d", got)
	}
	c = sized(t, Sizer{}, "jobvm/cpu=2/ram=8/arch=arm64")
	// n4a-standard-2 passes with the inferred DefaultUsable (no n4a
	// MemTotal is measured).
	if c[0].MachineType != "n4a-standard-2" {
		t.Errorf("arm64 cpu=2/ram=8: %s, want n4a-standard-2", c[0].MachineType)
	}
}

// customGB rounds up to 256 MiB and is never below the request.
func TestCustomGB(t *testing.T) {
	s := labels.Spec{CPU: 2, RAMGB: 8}
	if got := customGB(s, Family{Usable: 0.9}, 8); got != 8.75 || math.Mod(got*4, 1) != 0 {
		t.Errorf("usable 0.9: %v, want 8.75", got)
	}
	if got := customGB(s, families["n2d"], 8); got != 8 {
		t.Errorf("n2d: %v, want 8", got)
	}
	if got := customGB(labels.Spec{CPU: 2}, Family{Usable: 0.9}, 8); got != 8 {
		t.Errorf("no ram key: %v, want 8", got)
	}
}
