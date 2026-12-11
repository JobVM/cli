// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"slices"
	"testing"

	"github.com/jobvm/cli/internal/familyspeed"
	"github.com/jobvm/cli/internal/labels"
)

// The n4d and n4a shapes: "gcloud compute machine-types list" in
// us-central1-a, 2026-11-28 (vCPU, GB).
func TestN4DN4AShapes(t *testing.T) {
	want := map[string][]int{
		"n4d": {2, 4, 8, 16, 32, 48, 64, 80, 96},
		"n4a": {1, 2, 4, 8, 16, 32, 48, 64},
	}
	arch := map[string]string{"n4d": "x64", "n4a": "arm64"}
	for name, cpus := range want {
		f, ok := Lookup(name)
		if !ok {
			t.Fatalf("%s: not a known family", name)
		}
		if f.Arch != arch[name] || !slices.Equal(f.CPUs, cpus) {
			t.Errorf("%s: arch %s, cpus %v; want %s, %v", name, f.Arch, f.CPUs, arch[name], cpus)
		}
		if !f.Hyperdisk || !f.Spot || f.LocalSSD != SSDNone || f.NestedVirt || f.Custom {
			t.Errorf("%s: %+v; want Hyperdisk only, spot, no local SSD, no nested virt, no custom", name, f)
		}
		if DefaultDiskType(name) != "hyperdisk-balanced" {
			t.Errorf("%s: default disk %s", name, DefaultDiskType(name))
		}
		for shape, gb := range map[string]float64{"highcpu": 2, "standard": 4, "highmem": 8} {
			if f.Ratios[shape] != gb {
				t.Errorf("%s-%s: %v GB per vCPU, want %v", name, shape, f.Ratios[shape], gb)
			}
		}
	}
	// n4d: not measured, the speed is 1.00, and it is not in a default list.
	if s := familyspeed.Of("n4d"); s != 1.0 {
		t.Errorf("n4d: speed %v, want 1.00 until measured", s)
	}
	if slices.Contains(DefaultFamiliesX64, "n4d") {
		t.Error("n4d: in the x64 default family list")
	}
	// n4a: measured (0.96 x c4a, docs/research/machine-families-2026-11-28.md)
	// and the first arm64 default family (operator decision 2026-11-28).
	if s := familyspeed.Of("n4a"); s != 1.58 {
		t.Errorf("n4a: speed %v, want 1.58", s)
	}
	if len(DefaultFamiliesArm64) == 0 || DefaultFamiliesArm64[0] != "n4a" {
		t.Errorf("arm64 defaults %v, want n4a first", DefaultFamiliesArm64)
	}
	// No n4a MemTotal is measured: the usable ratio is DefaultUsable.
	if f, _ := Lookup("n4a"); f.Usable != DefaultUsable {
		t.Errorf("n4a: usable %v, want DefaultUsable", f.Usable)
	}
	for mt, w := range map[string][2]float64{
		"n4d-standard-96": {96, 384}, "n4d-highmem-96": {96, 768}, "n4d-highcpu-2": {2, 4},
		"n4a-highcpu-1": {1, 2}, "n4a-standard-64": {64, 256}, "n4a-highmem-64": {64, 512},
	} {
		if c, g := CPUs(mt), RAMGB(mt); float64(c) != w[0] || g != w[1] {
			t.Errorf("%s: %d vCPU %v GB, want %v", mt, c, g, w)
		}
	}
}

func TestN4DN4ASelectable(t *testing.T) {
	for _, tc := range []struct{ label, mt string }{
		{"jobvm/family=n4d", "n4d-standard-2"},
		{"jobvm/family=n4d/cpu=4", "n4d-standard-4"},
		{"jobvm/family=n4d/cpu=8/ram=16", "n4d-highcpu-8"},
		{"jobvm/family=n4d/cpu=8/ram=64", "n4d-highmem-8"},
		{"jobvm/family=n4a/arch=arm64/cpu=4", "n4a-standard-4"},
		{"jobvm/family=n4a/arch=arm64/cpu=1", "n4a-standard-1"},
		{"jobvm/type=n4d-standard-4", "n4d-standard-4"},
	} {
		c := cands(t, tc.label, "us-central1")
		if c[0].MachineType != tc.mt || c[0].DiskType != "hyperdisk-balanced" || c[0].Price <= 0 || c[0].SpotPrice <= 0 || c[0].SpotPrice >= c[0].Price {
			t.Errorf("%s: %+v, want %s on hyperdisk-balanced with prices", tc.label, c[0], tc.mt)
		}
	}
	// The default x64 job does not get n4d.
	for _, l := range []string{"jobvm", "jobvm/cpu=4", "jobvm/cpu=16"} {
		for _, c := range cands(t, l, "us-central1") {
			if c.Family == "n4d" {
				t.Errorf("%s: candidate %s from a family outside the defaults", l, c.MachineType)
			}
		}
	}
	// The default arm64 job gets n4a first, on Hyperdisk Balanced.
	if c := cands(t, "jobvm/arch=arm64/cpu=4", "us-central1"); c[0].MachineType != "n4a-standard-4" || c[0].DiskType != "hyperdisk-balanced" {
		t.Errorf("arm64 cpu=4: %+v, want n4a-standard-4 on hyperdisk-balanced", c[0])
	}
}

func TestN4DN4AErrors(t *testing.T) {
	for _, l := range []string{
		"jobvm/family=n4d/arch=arm64", "jobvm/family=n4a/arch=x64",
		"jobvm/family=n4d/cpu=1",                            // no 1 vCPU n4d shape
		"jobvm/family=n4d/disk=ssd",                         // Hyperdisk only
		"jobvm/family=n4a/arch=arm64/disk-type=pd-balanced", // Hyperdisk only
		"jobvm/family=n4d/extras=local-ssd",                 // no local SSD
		"jobvm/family=n4d/extras=nested-virt",
	} {
		s, err := labels.Parse([]string{l})
		if err != nil {
			continue // the label parser refuses it already
		}
		if _, _, err := Resolve(s); err == nil {
			t.Errorf("%s: want error", l)
		}
	}
}
