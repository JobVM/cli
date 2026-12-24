// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

// disks returns "type:boot-disk:local-SSDs:attach" for each candidate.
func disks(cs []Candidate) string {
	var out []string
	for _, c := range cs {
		d := fmt.Sprintf("%s:%s:%d:%d", c.MachineType, c.DiskType, c.LocalSSDs, c.AttachSSDs)
		if c.DiskIOPS > 0 || c.DiskMBps > 0 {
			d += fmt.Sprintf(":%d/%d", c.DiskIOPS, c.DiskMBps)
		}
		out = append(out, d)
	}
	return strings.Join(out, " ")
}

func TestDiskClassCandidates(t *testing.T) {
	for _, tc := range []struct{ label, want string }{
		// fast: the -lssd type of a bundle family.
		{"jobvm/cpu=4/disk=fast/family=c3", "c3-standard-4-lssd:pd-balanced:1:0"},
		// fast: attached local SSD on n2d (the smallest count).
		{"jobvm/cpu=4/disk=fast/family=n2d", "n2d-standard-4:pd-balanced:1:1"},
		// fast: c3d has no 4 vCPU -lssd type, so pd-ssd.
		{"jobvm/cpu=4/disk=fast/family=c3d", "c3d-standard-4:pd-ssd:0:0"},
		// fast: a family without local SSD (t2d) gets pd-ssd.
		{"jobvm/cpu=4/disk=fast/family=t2d", "t2d-standard-4:pd-ssd:0:0"},
		// fast with a family list: when a family has a local SSD shape,
		// the pd-ssd shapes drop out.
		{"jobvm/cpu=4/disk=fast/family=c3d+n2d", "n2d-standard-4:pd-balanced:1:1"},
		// fast: c4d has an -lssd type at 8 vCPUs (Hyperdisk boot disk).
		{"jobvm/cpu=8/disk=fast/family=c4d", "c4d-standard-8-lssd:hyperdisk-balanced:1:0"},
		// ssd: pd-ssd.
		{"jobvm/cpu=4/disk=ssd/family=c3d", "c3d-standard-4:pd-ssd:0:0"},
		// ssd: the Hyperdisk families drop out of a list.
		{"jobvm/cpu=4/disk=ssd/family=c3d+c4d", "c3d-standard-4:pd-ssd:0:0"},
		// standard: pd-balanced, or the family default on Hyperdisk families.
		{"jobvm/cpu=4/disk=standard/family=c3d", "c3d-standard-4:pd-balanced:0:0"},
		{"jobvm/cpu=4/disk=standard/family=c4d", "c4d-standard-4:hyperdisk-balanced:0:0"},
		// Explicit types.
		{"jobvm/type=c3d-standard-4/disk=fast", "c3d-standard-4:pd-ssd:0:0"},
		{"jobvm/type=n2d-standard-4/disk=fast", "n2d-standard-4:pd-balanced:1:1"},
		{"jobvm/type=c3-standard-8-lssd/disk=fast", "c3-standard-8-lssd:pd-balanced:2:0"},
		// An -lssd type always has its local SSD, also without a label:
		// the launcher then mounts it (it is in the price).
		{"jobvm/type=c3-standard-8-lssd", "c3-standard-8-lssd:pd-balanced:2:0"},
		// GPU: no local SSD for a GPU shape; pd-ssd.
		{"jobvm/gpu=l4/cpu=8/disk=fast", "g2-standard-8:pd-ssd:0:0 g2-standard-12:pd-ssd:0:0 g2-standard-16:pd-ssd:0:0 g2-standard-32:pd-ssd:0:0"},
	} {
		if got := disks(cands(t, tc.label, "us-central1")); got != tc.want {
			t.Errorf("%s:\n got  %s\n want %s", tc.label, got, tc.want)
		}
	}
	for _, tc := range []struct{ label, want string }{
		{"jobvm/cpu=4/disk=ssd/family=c4d", "Hyperdisk"},
		{"jobvm/type=c4d-standard-8/disk=ssd", "Hyperdisk"},
	} {
		s, err := labels.Parse([]string{tc.label})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Candidates(s, "us-central1"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", tc.label, err, tc.want)
		}
	}
	// The local SSD is in the price: fast costs more than ssd, ssd more
	// than standard.
	f := cands(t, "jobvm/cpu=4/disk=fast/family=n2d", "us-central1")[0]
	s := cands(t, "jobvm/cpu=4/disk=ssd/family=n2d", "us-central1")[0]
	b := cands(t, "jobvm/cpu=4/disk=standard/family=n2d", "us-central1")[0]
	if f.SpotPrice <= s.SpotPrice || s.DiskGBHour <= b.DiskGBHour {
		t.Errorf("prices fast %v ssd %v/%v standard %v", f.SpotPrice, s.SpotPrice, s.DiskGBHour, b.DiskGBHour)
	}
}

// TestFastDiskPerFamily checks the disk=fast choice of each family
// (fastdisk.go): local SSD, else provisioned Hyperdisk Balanced on a
// Hyperdisk-only family, else pd-ssd. The suffix ":IOPS/MiBps" marks a
// provisioned boot disk.
func TestFastDiskPerFamily(t *testing.T) {
	hd := fmt.Sprintf(":%d/%d", DefaultFastIOPS, DefaultFastMBps)
	for _, tc := range []struct{ label, want string }{
		// Local SSD: attached disks (n1, n2, n2d).
		{"jobvm/type=n1-standard-4/disk=fast", "n1-standard-4:pd-balanced:1:1"},
		{"jobvm/cpu=4/disk=fast/family=n2", "n2-standard-4:pd-balanced:1:1"},
		{"jobvm/cpu=4/disk=fast/family=n2d", "n2d-standard-4:pd-balanced:1:1"},
		// Local SSD: the -lssd type (c3, c3d at 8, c4, c4a, c4d at 8).
		{"jobvm/cpu=4/disk=fast/family=c3", "c3-standard-4-lssd:pd-balanced:1:0"},
		{"jobvm/cpu=8/disk=fast/family=c3d", "c3d-standard-8-lssd:pd-balanced:1:0"},
		{"jobvm/cpu=4/disk=fast/family=c4", "c4-standard-4-lssd:hyperdisk-balanced:1:0"},
		{"jobvm/cpu=4/disk=fast/family=c4a/arch=arm64", "c4a-standard-4-lssd:hyperdisk-balanced:1:0"},
		{"jobvm/cpu=8/disk=fast/family=c4d", "c4d-standard-8-lssd:hyperdisk-balanced:1:0"},
		// Hyperdisk-only shapes without a local SSD: provisioned Hyperdisk.
		{"jobvm/cpu=2/disk=fast/family=c4", "c4-standard-2:hyperdisk-balanced:0:0" + hd},
		{"jobvm/cpu=2/disk=fast/family=c4d", "c4d-standard-2:hyperdisk-balanced:0:0" + hd},
		{"jobvm/cpu=4/disk=fast/family=c4d", "c4d-standard-4:hyperdisk-balanced:0:0" + hd},
		{"jobvm/cpu=2/disk=fast/family=c4a/arch=arm64", "c4a-standard-2:hyperdisk-balanced:0:0" + hd},
		{"jobvm/cpu=4/disk=fast/family=n4", "n4-standard-4:hyperdisk-balanced:0:0" + hd},
		{"jobvm/type=c4d-standard-8/disk=fast", "c4d-standard-8:hyperdisk-balanced:0:0" + hd},
		// No local SSD and pd-ssd allowed: pd-ssd.
		{"jobvm/cpu=4/disk=fast/family=e2", "e2-standard-4:pd-ssd:0:0"},
		{"jobvm/cpu=4/disk=fast/family=t2d", "t2d-standard-4:pd-ssd:0:0"},
		{"jobvm/cpu=4/disk=fast/family=t2a/arch=arm64", "t2a-standard-4:pd-ssd:0:0"},
		{"jobvm/cpu=4/disk=fast/family=c3d", "c3d-standard-4:pd-ssd:0:0"},
		// A family list: the best tier stays. Hyperdisk beats pd-ssd.
		{"jobvm/cpu=4/disk=fast/family=c3d+c4d", "c4d-standard-4:hyperdisk-balanced:0:0" + hd},
		{"jobvm/cpu=2/disk=fast/arch=arm64", "n4a-standard-2:hyperdisk-balanced:0:0" + hd + " c4a-standard-2:hyperdisk-balanced:0:0" + hd},
		// The default x64 families at cpu=2: n2d and n2 attach a local SSD.
		{"jobvm/cpu=2/disk=fast", "n2d-standard-2:pd-balanced:1:1 n2-standard-2:pd-balanced:1:1"},
		// disk=balanced: the default disk, no provisioned performance.
		{"jobvm/cpu=4/disk=balanced/family=c3d", "c3d-standard-4:pd-balanced:0:0"},
		{"jobvm/cpu=4/disk=balanced/family=c4d", "c4d-standard-4:hyperdisk-balanced:0:0"},
		{"jobvm/cpu=4/disk=balanced/family=n4", "n4-standard-4:hyperdisk-balanced:0:0"},
	} {
		if got := disks(cands(t, tc.label, "us-central1")); got != tc.want {
			t.Errorf("%s:\n got  %s\n want %s", tc.label, got, tc.want)
		}
	}
}

func TestFastDiskPrice(t *testing.T) {
	near := func(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
	want := HyperdiskPerfHour(DefaultFastIOPS, DefaultFastMBps)
	// (15000-3000) x 0.005 + (400-140) x 0.04 = 70.4 USD a month.
	if !near(want, 70.4/730) {
		t.Errorf("HyperdiskPerfHour = %v, want %v", want, 70.4/730)
	}
	f := cands(t, "jobvm/cpu=4/disk=fast/family=c4d", "us-central1")[0]
	b := cands(t, "jobvm/cpu=4/disk=balanced/family=c4d", "us-central1")[0]
	if !near(f.SpotPrice-b.SpotPrice, want) || !near(f.Price-b.Price, want) {
		t.Errorf("fast %v/%v - balanced %v/%v, want +%v", f.SpotPrice, f.Price, b.SpotPrice, b.Price, want)
	}
	if HyperdiskPerfHour(0, 0) != 0 || HyperdiskPerfHour(HyperdiskBaseIOPS, HyperdiskBaseMBps) != 0 {
		t.Error("the baseline must cost nothing")
	}
	// A Sizer with its own values.
	s, _ := labels.Parse([]string{"jobvm/cpu=4/disk=fast/family=n4"})
	cs, err := Sizer{FastIOPS: 8000, FastMBps: 250}.Candidates(s, "us-central1")
	if err != nil || len(cs) == 0 || cs[0].DiskIOPS != 8000 || cs[0].DiskMBps != 250 {
		t.Fatalf("Sizer values: %+v %v", cs, err)
	}
	if got := FastDisk(cs[0]); got != "hyperdisk-balanced 8000 IOPS 250 MiB/s" {
		t.Errorf("FastDisk = %q", got)
	}
}

func TestCheckFast(t *testing.T) {
	for _, tc := range []struct {
		iops, mbps int
		ok         bool
	}{
		{0, 0, true}, {15000, 400, true}, {8000, 250, true}, {3000, 140, true},
		{2000, 0, false}, {200000, 0, false}, {0, 100, false}, {0, 3000, false},
		{3000, 1000, false},  // above IOPS / 4
		{160000, 140, false}, // below IOPS / 256
	} {
		if err := CheckFast(tc.iops, tc.mbps); (err == nil) != tc.ok {
			t.Errorf("CheckFast(%d, %d) = %v, want ok %v", tc.iops, tc.mbps, err, tc.ok)
		}
	}
}

// TestDefaultHyperdiskPrice: a Hyperdisk boot disk with no provisioned
// value gets the performance of its size from Google, and Google bills
// the part above 3,000 IOPS and 140 MiB/s. The numbers are the live disks
// of a real install (2026-12-22): 100 GB has 3,600 IOPS and 290 MiB/s,
// 50 GB has 3,300 IOPS and 215 MiB/s.
func TestDefaultHyperdiskPrice(t *testing.T) {
	near := func(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
	c := cands(t, "jobvm/cpu=2/family=c4d", "us-central1")[0]
	capacity := DiskPrice("us-central1", "hyperdisk-balanced")
	for _, d := range []struct{ gb, iops, mbps int }{{100, 3600, 290}, {50, 3300, 215}} {
		want := float64(d.gb)*capacity + HyperdiskPerfHour(d.iops, d.mbps)
		if got := float64(d.gb) * c.DiskGBHour; !near(got, want) {
			t.Errorf("%d GB: %v USD/h, want %v", d.gb, got, want)
		}
		if got := BootDiskHour("us-central1", "hyperdisk-balanced", d.gb, 0, 0); !near(got, want) {
			t.Errorf("BootDiskHour %d GB: %v, want %v", d.gb, got, want)
		}
	}
	if c.DiskIOPS != 0 || c.DiskMBps != 0 {
		t.Errorf("default disk %d/%d, want no provisioned value", c.DiskIOPS, c.DiskMBps)
	}
	// disk=fast has its own price, not the default performance too.
	if f := cands(t, "jobvm/cpu=2/family=c4d/disk=fast", "us-central1")[0]; !near(f.DiskGBHour, capacity) {
		t.Errorf("fast disk %v per GB, want %v", f.DiskGBHour, capacity)
	}
	if got := BootDiskHour("us-central1", "pd-balanced", 100, 0, 0); !near(got, 100*DiskPrice("us-central1", "pd-balanced")) {
		t.Errorf("pd-balanced %v", got)
	}
}

// TestDefaultPerfSetting: disk_default_iops and disk_default_mbps set the
// provisioned values of the default Hyperdisk disk. The baseline costs
// the capacity only. pd-balanced and disk=fast do not change.
func TestDefaultPerfSetting(t *testing.T) {
	near := func(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
	get := func(z Sizer, label string) Candidate {
		t.Helper()
		s, err := labels.Parse([]string{label})
		if err != nil {
			t.Fatal(err)
		}
		cs, err := z.Candidates(s, "us-central1")
		if err != nil || len(cs) == 0 {
			t.Fatalf("%s: %v", label, err)
		}
		return cs[0]
	}
	const c4d = "jobvm/cpu=2/family=c4d"
	capacity := DiskPrice("us-central1", "hyperdisk-balanced")
	plain := get(Sizer{}, c4d)
	base := get(Sizer{DefaultIOPS: 3000, DefaultMBps: 140}, c4d)
	if base.DiskIOPS != 3000 || base.DiskMBps != 140 || !near(base.DiskGBHour, capacity) || !near(base.SpotPrice, plain.SpotPrice) {
		t.Errorf("baseline: %+v", base)
	}
	more := get(Sizer{DefaultIOPS: 6000, DefaultMBps: 300}, c4d)
	if !near(more.SpotPrice-plain.SpotPrice, HyperdiskPerfHour(6000, 300)) || !near(more.DiskGBHour, capacity) {
		t.Errorf("6000/300: %+v", more)
	}
	if c := get(Sizer{DefaultIOPS: 3000}, c4d); c.DiskIOPS != 3000 || c.DiskMBps != 140 {
		t.Errorf("one value: %d/%d, want 3000/140", c.DiskIOPS, c.DiskMBps)
	}
	if c := get(Sizer{DefaultIOPS: 3000, DefaultMBps: 140}, c4d+"/disk=fast"); c.DiskIOPS != DefaultFastIOPS || c.DiskMBps != DefaultFastMBps {
		t.Errorf("disk=fast: %d/%d", c.DiskIOPS, c.DiskMBps)
	}
	if c := get(Sizer{DefaultIOPS: 3000, DefaultMBps: 140}, "jobvm/cpu=4/family=c3d"); c.DiskIOPS != 0 || c.DiskMBps != 0 {
		t.Errorf("pd-balanced: %d/%d", c.DiskIOPS, c.DiskMBps)
	}
	for _, v := range [][2]int{{2999, 140}, {3000, 139}, {3000, 751}, {100000, 200}, {160001, 2400}, {-1, 0}} {
		if CheckDefault(v[0], v[1]) == nil {
			t.Errorf("%v: no error", v)
		}
	}
	for _, v := range [][2]int{{0, 0}, {3000, 140}, {3000, 0}, {0, 200}, {6000, 300}} {
		if err := CheckDefault(v[0], v[1]); err != nil {
			t.Errorf("%v: %v", v, err)
		}
	}
}
