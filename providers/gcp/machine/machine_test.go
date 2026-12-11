// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

func TestTypePrice(t *testing.T) {
	od, spot := TypePrice("us-central1", "n2d-standard-2")
	c, err := Candidates(labels.Spec{MachineType: "n2d-standard-2"}, "us-central1")
	if err != nil || od == 0 || spot == 0 || od != c[0].Price || spot != c[0].SpotPrice || spot >= od {
		t.Errorf("n2d-standard-2: %v %v, candidate %+v %v", od, spot, c, err)
	}
	for _, in := range [][2]string{{"mars-north1", "n2d-standard-2"}, {"us-central1", "zz-standard-2"}, {"us-central1", "n2d-custom"}} {
		if od, spot := TypePrice(in[0], in[1]); od != 0 || spot != 0 {
			t.Errorf("%v: %v %v", in, od, spot)
		}
	}
}

func TestResolve(t *testing.T) {
	tests := []struct {
		label, mt, disk string
	}{
		{"jobvm", "c4d-standard-2", "hyperdisk-balanced"},      // c4d is the cheapest per unit of work at 2 vCPU
		{"jobvm/cpu=8/ram=64", "c3d-highmem-8", "pd-balanced"}, // family fallback: c3d spot is the cheapest
		{"jobvm/cpu=8/ram=64/family=n2d", "n2d-highmem-8", "pd-balanced"},
		{"jobvm/cpu=8/ram=8", "n2d-highcpu-8", "pd-balanced"},
		{"jobvm/cpu=8/ram=20", "n2d-custom-8-20480", "pd-balanced"},
		{"jobvm/family=c4/cpu=8", "c4-standard-8", "hyperdisk-balanced"},
		{"jobvm/arch=arm64/cpu=4", "n4a-standard-4", "hyperdisk-balanced"}, // n4a is the cheapest per unit of work
		{"jobvm/arch=arm64/cpu=4/family=c4a", "c4a-standard-4", "hyperdisk-balanced"},
		{"jobvm/type=c3-standard-22", "c3-standard-22", "pd-balanced"},
		{"jobvm/type=c4-standard-8/disk-type=hyperdisk-extreme", "c4-standard-8", "hyperdisk-extreme"},
	}
	for _, tc := range tests {
		s, err := labels.Parse([]string{tc.label})
		if err != nil {
			t.Fatal(err)
		}
		mt, disk, err := Resolve(s)
		if err != nil {
			t.Errorf("%s: %v", tc.label, err)
			continue
		}
		if mt != tc.mt || disk != tc.disk {
			t.Errorf("%s: got %s %s, want %s %s", tc.label, mt, disk, tc.mt, tc.disk)
		}
	}
}

func TestResolveErrors(t *testing.T) {
	for _, l := range []string{"jobvm/cpu=3", "jobvm/family=zz9", "jobvm/family=c4a/arch=x64", "jobvm/family=c3/cpu=6", "jobvm/family=t2d/cpu=8/ram=64",
		"jobvm/cpu=6/ram=20/family=n2d", // n2d custom types have 2, 4, 8, 16 or a multiple of 16 vCPUs
		"jobvm/extras=nested-virt/family=n2d", "jobvm/extras=local-ssd/family=e2", "jobvm/family=c4a+t2a",
		"jobvm/gpu=l4/arch=arm64", "jobvm/gpu=l4:3", "jobvm/gpu=t4:3", "jobvm/gpu=l4/extras=local-ssd",
		"jobvm/type=c3-standard-8/extras=local-ssd", "jobvm/type=e2-standard-8/extras=local-ssd",
		"jobvm/type=n2d-standard-8/extras=nested-virt", "jobvm/type=n2-standard-8/gpu=t4", "jobvm/type=g2-standard-4/gpu=a100"} {
		s, err := labels.Parse([]string{l})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := Resolve(s); err == nil {
			t.Errorf("%s: want error", l)
		}
	}
}

func cands(t *testing.T, label, region string) []Candidate {
	t.Helper()
	s, err := labels.Parse([]string{label})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Candidates(s, region)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	return c
}

func types(cs []Candidate) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.MachineType)
	}
	return strings.Join(out, " ")
}

func TestCandidates(t *testing.T) {
	tests := []struct{ label, want string }{
		// Spot prices, us-central1, 2026-11-21: c3d is the cheapest spot family.
		{"jobvm/cpu=8/family=c3d+n2d+c4", "c3d-standard-8 n2d-standard-8 c4-standard-8"},
		// On-demand, per unit of work (WorkPrice): c3d < n2d < c4. By the
		// price per hour only, n2d is cheaper than c3d.
		{"jobvm/cpu=8/family=c3d+n2d+c4/spot=false", "c3d-standard-8 n2d-standard-8 c4-standard-8"},
		// A range takes the smallest machine first.
		{"jobvm/cpu=4+8/family=c4", "c4-standard-4 c4-standard-8"},
		{"jobvm/cpu=2/ram=16+/family=n2d/spot=false", "n2d-highmem-2"},
		{"jobvm/cpu=2+16/ram=16/family=n2d/spot=false", "n2d-highmem-2 n2d-standard-4 n2d-highcpu-16"},
		// Wildcards: c4* is c4, c4a, c4d; c4a is arm64 and drops out.
		{"jobvm/cpu=8/family=c4*/spot=false", "c4d-standard-8 c4-standard-8"},
		{"jobvm/cpu=4/extras=local-ssd/family=c3+n2d/spot=false", "n2d-standard-4 c3-standard-4-lssd"},
		{"jobvm/cpu=4/extras=nested-virt", "n2-standard-4"},
		// c4-standard-4 has 15 GiB (not 16): its price per unit of work is below n2.
		{"jobvm/cpu=4/extras=nested-virt/family=n2*+c4*/spot=false", "c4-standard-4 n2-standard-4"},
		{"jobvm/gpu=l4", "g2-standard-4 g2-standard-8 g2-standard-12 g2-standard-16"},
		{"jobvm/gpu=l4:2", "g2-standard-24"},
		{"jobvm/gpu=l4/cpu=16", "g2-standard-16 g2-standard-32"},
		{"jobvm/gpu=a100-80gb:2", "a2-ultragpu-2g"},
		{"jobvm/gpu=t4/cpu=4/spot=false", "n1-highcpu-4 n1-standard-4 n1-highmem-4 n1-highcpu-8"},
		{"jobvm/type=c3-standard-8-lssd/extras=local-ssd", "c3-standard-8-lssd"},
	}
	for _, tc := range tests {
		if got := types(cands(t, tc.label, "us-central1")); got != tc.want {
			t.Errorf("%s:\n got  %s\n want %s", tc.label, got, tc.want)
		}
	}
}

func TestCandidateDetails(t *testing.T) {
	c := cands(t, "jobvm/cpu=32/extras=local-ssd/family=n2d", "")[0]
	if c.MachineType != "n2d-standard-32" || c.AttachSSDs != 2 || c.LocalSSDs != 2 {
		t.Errorf("n2d local ssd %+v", c)
	}
	c = cands(t, "jobvm/cpu=8/extras=local-ssd/family=c4", "")[0]
	if c.MachineType != "c4-standard-8-lssd" || c.AttachSSDs != 0 || c.LocalSSDs != 1 || c.DiskType != "hyperdisk-balanced" {
		t.Errorf("c4 lssd %+v", c)
	}
	c = cands(t, "jobvm/gpu=t4:2/cpu=8/spot=false", "")[0]
	if c.GPUType != "nvidia-tesla-t4" || c.GPUCount != 2 {
		t.Errorf("t4 %+v", c)
	}
	c = cands(t, "jobvm/cpu=8/extras=nested-virt", "")[0]
	if !c.NestedVirt {
		t.Errorf("nested %+v", c)
	}
	c = cands(t, "jobvm/cpu=8", "europe-west4")[0]
	if c.Price <= 0 || c.SpotPrice <= 0 || c.SpotPrice >= c.Price {
		t.Errorf("prices %+v", c)
	}
	// An unknown region uses the us-central1 table.
	u := cands(t, "jobvm/cpu=8", "mars-north1")[0]
	if u.Price != cands(t, "jobvm/cpu=8", "us-central1")[0].Price {
		t.Errorf("unknown region price %v", u.Price)
	}
	// Measured page price for n2d-standard-8 in us-central1 is $0.337968 per hour.
	if d := cands(t, "jobvm/cpu=8/family=n2d/spot=false", "us-central1")[0].Price - 0.337968; d > 0.0001 || d < -0.0001 {
		t.Errorf("n2d-standard-8 price off by %v", d)
	}
}

func TestCustomRange(t *testing.T) {
	// cpu=6 has no predefined n2d shape; the range allows the n2d-custom-8 shape.
	got := types(cands(t, "jobvm/cpu=6+8/ram=24/family=n2d/spot=false", ""))
	if got != "n2d-custom-8-24576" {
		t.Errorf("got %s", got)
	}
}

func TestCustomAndLocalSSDPrices(t *testing.T) {
	// A custom shape uses the custom SKU rates, not predefined + 5%.
	c := Candidate{MachineType: "n2-custom-4-49152", Family: "n2", CPU: 4, RAMGB: 48}
	od, spot := price("us-central1", c)
	cr := customRates["us-central1"]["n2"]
	want := 4*cr.CPU + 32*cr.GB + 16*cr.ExtGB // 8 GB per vCPU, then extended memory
	if d := od - want; d > 1e-9 || d < -1e-9 || spot <= 0 || spot >= od {
		t.Errorf("n2-custom-4-49152: od %v want %v spot %v", od, want, spot)
	}
	// c4 has its own local SSD SKU; n2d uses the general SKU.
	c4, _ := LocalSSDPrice("us-central1", "c4")
	gen, genSpot := LocalSSDPrice("us-central1", "n2d")
	if c4 <= gen || genSpot <= 0 || genSpot >= gen {
		t.Errorf("local SSD c4 %v general %v spot %v", c4, gen, genSpot)
	}
	if DiskPrice("mars-north1", "pd-balanced") != DiskGBHour["pd-balanced"] || DiskGBHour["pd-balanced"] != 0.000136986 {
		t.Errorf("disk price %v", DiskGBHour["pd-balanced"])
	}
	if WindowsVCPUHour != 0.046 {
		t.Errorf("windows %v", WindowsVCPUHour)
	}
}

// TestSharedCorePrice: shared-core types have no FAMILY-KIND-CPU shape;
// their price comes from typePrices.
func TestSharedCorePrice(t *testing.T) {
	for _, typ := range []string{"e2-micro", "e2-small", "e2-medium", "f1-micro", "g1-small"} {
		c, err := Candidates(labels.Spec{MachineType: typ, Spot: true}, "us-central1")
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if c[0].Price <= 0 || c[0].SpotPrice <= 0 || c[0].SpotPrice >= c[0].Price {
			t.Errorf("%s: price %v spot %v", typ, c[0].Price, c[0].SpotPrice)
		}
	}
}

func TestMaxCandidates(t *testing.T) {
	if n := len(cands(t, "jobvm/cpu=2+/ram=8+/family=n2*+c*", "")); n != MaxCandidates {
		t.Errorf("%d candidates", n)
	}
}

// TestExplicitTypePriceAndArch: an explicit type= has a machine price (not
// only the disk), and an Arm type without arch=arm64 is a label error.
func TestExplicitTypePriceAndArch(t *testing.T) {
	for _, tc := range []struct {
		typ, arch string
		cpu       int
		gb        float64
	}{
		{"n2d-standard-2", "", 2, 8},
		{"t2a-standard-1", "arm64", 1, 4},
		{"c4a-standard-1", "arm64", 1, 4},
		{"n2-custom-4-8192", "", 4, 8},
	} {
		c, err := Candidates(labels.Spec{MachineType: tc.typ, Arch: tc.arch, Spot: true}, "us-central1")
		if err != nil {
			t.Fatalf("%s: %v", tc.typ, err)
		}
		if c[0].CPU != tc.cpu || c[0].RAMGB != tc.gb || c[0].Price <= 0 || c[0].SpotPrice <= 0 {
			t.Errorf("%s: cpu %d ram %v price %v spot %v", tc.typ, c[0].CPU, c[0].RAMGB, c[0].Price, c[0].SpotPrice)
		}
	}
	for _, typ := range []string{"t2a-standard-1", "c4a-standard-2"} {
		if _, err := Candidates(labels.Spec{MachineType: typ}, "us-central1"); err == nil || !strings.Contains(err.Error(), "arch=arm64") {
			t.Errorf("%s without arch: err %v, want an arch=arm64 error", typ, err)
		}
	}
}
