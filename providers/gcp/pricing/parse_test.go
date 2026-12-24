// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

// The fixtures are real Catalog API SKUs of 2026-11-22, trimmed to
// us-central1, europe-west1 and global, and to the fields of SKU.
func fixtureBook(t *testing.T) *Book {
	t.Helper()
	ce, err := ReadFiles("testdata/ce.0.json")
	if err != nil {
		t.Fatal(err)
	}
	rn, err := ReadFiles("testdata/run.0.json")
	if err != nil {
		t.Fatal(err)
	}
	b := Parse(append(ce, rn...), GPUTypes())
	b.Date, b.Source = "2026-11-22", "fixture"
	return b
}

func approx(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9+1e-6*math.Abs(want) {
		t.Errorf("%s = %.10g, want %.10g", what, got, want)
	}
}

func TestParseFamilies(t *testing.T) {
	b := fixtureBook(t)
	uc := b.Families["us-central1"]
	approx(t, "n2d cpu", uc["n2d"].CPU, 0.027502)
	approx(t, "n2d gb", uc["n2d"].GB, 0.003686)
	approx(t, "n2d spot cpu", uc["n2d"].SpotCPU, 0.0139)
	approx(t, "n2d spot gb", uc["n2d"].SpotGB, 0.001862)
	approx(t, "n1 cpu", uc["n1"].CPU, 0.031611)
	approx(t, "c4a cpu", uc["c4a"].CPU, 0.03086)
	approx(t, "t2d gb", uc["t2d"].GB, 0.003686)
	// C4D memory is per GB (GBy.h) in the catalog; the book has GiB.
	approx(t, "c4d gb", uc["c4d"].GB, 0.003495578*GiBPerGB)
	for _, f := range []string{"e2", "n1", "n2", "n2d", "n4", "c3", "c3d", "c4", "c4a", "c4d", "t2a", "t2d"} {
		r, ok := uc[f]
		if !ok || r.CPU <= 0 || r.GB <= 0 || r.SpotCPU <= 0 || r.SpotGB <= 0 {
			t.Errorf("us-central1 %s: %+v", f, r)
		}
	}
	if _, ok := b.Families["europe-west1"]["n2d"]; !ok {
		t.Error("europe-west1 n2d missing")
	}
	// Commitment premiums, DWS, sole tenancy and memory-optimized SKUs are
	// not families.
	for r, m := range b.Families {
		for f := range m {
			if strings.ContainsAny(f, " ") || strings.Contains(f, "optimized") || f == "sole" {
				t.Errorf("%s: unexpected family %q", r, f)
			}
		}
	}
}

// The N4D and N4A SKUs of the fixture are real Catalog API SKUs of
// 2026-11-28 (us-central1 only). Their descriptions have no maker word:
// "N4D Instance Core", not "N4D AMD Instance Core"; "N4A Instance Ram",
// not "N4A Arm Instance Ram".
func TestParseN4DN4A(t *testing.T) {
	b := fixtureBook(t)
	uc := b.Families["us-central1"]
	approx(t, "n4d cpu", uc["n4d"].CPU, 0.02911)
	approx(t, "n4d gb", uc["n4d"].GB, 0.00331)
	approx(t, "n4d spot cpu", uc["n4d"].SpotCPU, 0.01741)
	approx(t, "n4d spot gb", uc["n4d"].SpotGB, 0.001981)
	approx(t, "n4a cpu", uc["n4a"].CPU, 0.02646)
	approx(t, "n4a gb", uc["n4a"].GB, 0.00301)
	approx(t, "n4a spot cpu", uc["n4a"].SpotCPU, 0.00859)
	approx(t, "n4a spot gb", uc["n4a"].SpotGB, 0.000978)
	n4d := b.Custom["us-central1"]["n4d"]
	approx(t, "n4d custom cpu", n4d.CPU, 0.030566)
	approx(t, "n4d custom gb", n4d.GB, 0.003476)
	approx(t, "n4d ext gb", n4d.ExtGB, 0.00745)
	approx(t, "n4d spot custom cpu", n4d.SpotCPU, 0.01828)
	n4a := b.Custom["us-central1"]["n4a"]
	approx(t, "n4a custom cpu", n4a.CPU, 0.027783)
	approx(t, "n4a ext gb", n4a.ExtGB, 0.00677)
	approx(t, "n4a spot custom gb", n4a.SpotGB, 0.001027)
	// "N4A Sole Tenancy Instance Core" is not a family.
	for f := range uc {
		if strings.Contains(f, "sole") || strings.Contains(f, "tenancy") {
			t.Errorf("unexpected family %q", f)
		}
	}
}

func TestParseCustom(t *testing.T) {
	b := fixtureBook(t)
	n2 := b.Custom["us-central1"]["n2"]
	approx(t, "n2 custom cpu", n2.CPU, 0.03319155)
	approx(t, "n2 custom gb", n2.GB, 0.00444885)
	approx(t, "n2 ext gb", n2.ExtGB, 0.00955)
	approx(t, "n2 spot custom cpu", n2.SpotCPU, 0.01891)
	approx(t, "n2 spot ext gb", n2.SpotExtGB, 0.00573)
	if e2 := b.Custom["us-central1"]["e2"]; e2.CPU <= 0 || e2.SpotCPU <= 0 || e2.ExtGB != 0 {
		t.Errorf("e2 custom %+v (e2 has no extended memory)", e2)
	}
	// "Custom Instance Core" without a family name is N1.
	if n1 := b.Custom["us-central1"]["n1"]; n1.CPU <= 0 || n1.ExtGB <= 0 {
		t.Errorf("n1 custom %+v", n1)
	}
	if n2d := b.Custom["us-central1"]["n2d"]; n2d.ExtGB <= 0 || n2d.SpotExtGB <= 0 {
		t.Errorf("n2d custom %+v", n2d)
	}
	// A custom vCPU costs about 5% more than a predefined vCPU.
	if r := n2.CPU / b.Families["us-central1"]["n2"].CPU; r < 1.04 || r > 1.06 {
		t.Errorf("n2 custom/predefined = %v", r)
	}
	od, spot, ok := b.CustomPrice("us-central1", "n2", 4, 48)
	approx(t, "n2-custom-4-49152", od, 4*n2.CPU+32*n2.GB+16*n2.ExtGB)
	if !ok || spot <= 0 || spot >= od {
		t.Errorf("custom price %v %v %v", od, spot, ok)
	}
	if _, _, ok := b.CustomPrice("us-central1", "e2", 4, 48); ok {
		t.Error("e2 has no extended memory")
	}
	if _, _, ok := b.CustomPrice("us-central1", "n4", 4, 4); ok {
		t.Error("n4 custom needs at least 2 GB per vCPU")
	}
	if _, _, ok := b.CustomPrice("us-central1", "n2d", 6, 24); ok {
		t.Error("n2d custom has no 6 vCPU shape")
	}
}

func TestParseOther(t *testing.T) {
	b := fixtureBook(t)
	approx(t, "pd-balanced", b.Disks["us-central1"]["pd-balanced"], 0.000136986)
	approx(t, "pd-ssd", b.Disks["us-central1"]["pd-ssd"], 0.000232877)
	approx(t, "pd-standard", b.Disks["us-central1"]["pd-standard"], 0.000054795)
	approx(t, "hyperdisk-balanced", b.Disks["us-central1"]["hyperdisk-balanced"], 0.000109589)
	approx(t, "local SSD", b.LocalSSD["us-central1"][""].OnDemand, 0.000109589)
	approx(t, "local SSD spot", b.LocalSSD["us-central1"][""].Spot, round9(0.0478/HoursPerMonth))
	approx(t, "c4 local SSD", b.LocalSSD["us-central1"]["c4"].OnDemand, round9(0.16/HoursPerMonth))
	approx(t, "windows", b.WindowsVCPUHour, 0.046)
	g := b.Types["us-central1"]["g2-standard-4"]
	approx(t, "g2-standard-4", g.OnDemand, 4*0.024988212+16*0.002927448+0.560040239)
	approx(t, "g2-standard-4 spot", g.Spot, 4*0.01495+16*0.001751+0.3352)
	if a := b.Types["us-central1"]["a2-highgpu-1g"]; a.OnDemand < 3 || a.Spot <= 0 || a.Spot >= a.OnDemand {
		t.Errorf("a2-highgpu-1g %+v", a)
	}
	rr := b.Run["us-central1"]
	if rr.Tier != 1 {
		t.Errorf("tier %d", rr.Tier)
	}
	approx(t, "run request cpu", rr.RequestCPU, 0.000024)
	approx(t, "run request gb", rr.RequestGB, 0.0000025)
	approx(t, "run instance cpu", rr.InstanceCPU, 0.000018)
	approx(t, "run job cpu", rr.JobCPU, 0.000018)
	approx(t, "run job gb", rr.JobGB, 0.000002)
	approx(t, "run delayed job cpu", rr.DelayedJobCPU, 0.0000126)
	approx(t, "run request", b.RunRequest, 0.0000004)
	approx(t, "run free requests", b.RunFreeRequests, 2000000)
	if len(b.Notes) != 0 {
		t.Errorf("notes %v", b.Notes)
	}
}

func TestParseSharedCore(t *testing.T) {
	b := fixtureBook(t)
	ty := b.Types["us-central1"]
	approx(t, "f1-micro", ty["f1-micro"].OnDemand, 0.0076)
	approx(t, "f1-micro spot", ty["f1-micro"].Spot, 0.000684)
	approx(t, "g1-small", ty["g1-small"].OnDemand, 0.0257)
	// e2 shared-core: the e2 rates for 12.5 %, 25 % and 50 % of 2 vCPUs.
	// The pricing page gives 0.008376, 0.016753 and 0.033506 USD/h.
	approx(t, "e2-micro", ty["e2-micro"].OnDemand, 0.25*0.02181159+1*0.00292353)
	approx(t, "e2-small", ty["e2-small"].OnDemand, 0.5*0.02181159+2*0.00292353)
	approx(t, "e2-medium", ty["e2-medium"].OnDemand, 1*0.02181159+4*0.00292353)
	if s := ty["e2-medium"].Spot; s <= 0 || s >= ty["e2-medium"].OnDemand {
		t.Errorf("e2-medium spot %v", s)
	}
	if _, ok := b.Types["europe-west1"]["e2-micro"]; !ok {
		t.Error("europe-west1 e2-micro missing")
	}
}

func TestFillFromAndCompare(t *testing.T) {
	b := fixtureBook(t)
	old := Old{
		Rates: map[string]map[string][4]float64{
			"us-central1": {"n2d": {0.027502, 0.003686, 0.0139, 0.001862}, "t2d": {0.042246, 0, 0.0300, 0}},
			"mars-north1": {"n2d": {1, 1, 1, 1}},
		},
		Types: map[string]map[string][2]float64{"us-central1": {"a9-highgpu-1g": {9, 9}}},
	}
	diffs, same := Compare(b, old, []string{"n2d", "t2d"}, 0.005)
	if same != 5 { // n2d: 4 values; t2d: vCPU+4GiB on-demand
		t.Errorf("same = %d, diffs %+v", same, diffs)
	}
	if len(diffs) != 3 { // t2d spot, mars n2d, a9 type
		t.Errorf("diffs %+v", diffs)
	}
	b.FillFrom(old, []string{"n2d", "t2d"})
	if b.Families["mars-north1"]["n2d"].CPU != 1 || b.Types["us-central1"]["a9-highgpu-1g"].OnDemand != 9 {
		t.Error("FillFrom did not keep the old values")
	}
	if len(b.Notes) != 2 {
		t.Errorf("notes %v", b.Notes)
	}
}

func TestWriteGo(t *testing.T) {
	b := fixtureBook(t)
	var buf bytes.Buffer
	if err := WriteGo(&buf, b, []string{"n2d", "n2", "e2"}); err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	for _, want := range []string{"DO NOT EDIT", `const PriceDate = "2026-11-22"`, "const WindowsVCPUHour = 0.046",
		`"n2d": {0.027502, 0.003686, 0.0139, 0.001862},`, "var customRates", "var localSSDRates", "var diskRates",
		`"pd-balanced":        0.000136986,`, `"g2-standard-4":`} {
		if !strings.Contains(s, want) {
			t.Errorf("prices_data.go has no %q", want)
		}
	}
	if strings.Contains(s, `"c4":`) && strings.Contains(s, "familyRates") && strings.Contains(s, `"c4":  {`) {
		t.Error("prices_data.go has a family that is not in fams")
	}
}

func TestJSONRoundTrip(t *testing.T) {
	b := fixtureBook(t)
	var buf bytes.Buffer
	if err := WriteJSON(&buf, b); err != nil {
		t.Fatal(err)
	}
	c, err := ReadJSON(&buf)
	if err != nil {
		t.Fatal(err)
	}
	c.Date = "2026-12-01"
	if !SameData(b, c) {
		t.Error("a new date alone must not be a change")
	}
	c.Families["us-central1"]["n2d"] = Rate{CPU: 1}
	if SameData(b, c) {
		t.Error("a price change must be a change")
	}
}

func TestMarkdownAndAdvice(t *testing.T) {
	b := fixtureBook(t)
	var buf bytes.Buffer
	if err := WriteMarkdown(&buf, b, []string{"us-central1", "europe-west1"}, DocOptions{Generated: true}); err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	for _, want := range []string{"DO NOT EDIT", "## Advice", "## us-central1", "### Standard types", "`n2d-standard-4`",
		"### Custom types", "`n2-custom-4-49152`", "### Arm and x64", "### Cloud Run", "## Data coverage",
		"is not in the Catalog API"} {
		if !strings.Contains(s, want) {
			t.Errorf("markdown has no %q", want)
		}
	}
	if adv := b.Advice([]string{"us-central1", "europe-west1"}); len(adv) < 6 {
		t.Errorf("advice %q", adv)
	}
}

func TestJobCost(t *testing.T) {
	// 5 s job: 30 s start + 5 s < 60 s minimum.
	approx(t, "short", JobCost(3.6, 0, 5), 0.06)
	// 5 min job: 330 s.
	approx(t, "5 min", JobCost(3.0, 0.6, 300), 0.33)
}

func TestRunBilledSec(t *testing.T) {
	// Measured overheads (a study).
	approx(t, "request 5 s", RunRequestBilledSec(5), 14.3)
	approx(t, "request 55 s", RunRequestBilledSec(55), 64.3)
	approx(t, "instance 5 s", RunInstanceBilledSec(5), 60)
	approx(t, "job 5 s", RunJobBilledSec(5), 60)
	approx(t, "job 55 s", RunJobBilledSec(55), 62.2)
	b := fixtureBook(t)
	rows, ok := b.RunJobs("us-central1", []float64{5, 55})
	if !ok {
		t.Fatal("no Cloud Run rows")
	}
	rr := b.Run["us-central1"]
	approx(t, "jobs 5 s", rows[0].Job, 60*(rr.JobCPU+2*rr.JobGB))
	approx(t, "request half 5 s", rows[0].RequestHalf, 14.3*(0.5*rr.RequestCPU+rr.RequestGB)+b.RunRequest)
	if rows[0].Job <= rows[0].SpotVM {
		t.Errorf("a 5 s Cloud Run job (%v) must cost more than the spot VM (%v)", rows[0].Job, rows[0].SpotVM)
	}
}

func TestCSV(t *testing.T) {
	b := fixtureBook(t)
	var buf bytes.Buffer
	if err := WriteCSV(&buf, b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "us-central1,n2d-standard-4,n2d,x64,4,16,") {
		t.Errorf("csv: %.300s", buf.String())
	}
}

// TestHyperdiskBootDisk: the boot disk price of a Hyperdisk-only family
// has the default performance above the baseline. A 75 GB disk gets
// 3,450 IOPS and 252.5 MiB/s: 450 x 0.005 + 112.5 x 0.04 = 6.75 USD a
// month. The capacity price of the book does not change.
func TestHyperdiskBootDisk(t *testing.T) {
	b := NewBook()
	b.Families["us-central1"] = map[string]Rate{"c4d": {CPU: 0.03, GB: 0.003}, "c3d": {CPU: 0.03, GB: 0.003}}
	b.Disks["us-central1"] = map[string]float64{"hyperdisk-balanced": 0.0001, "pd-balanced": 0.0002}
	for _, s := range b.Shapes("us-central1", "standard") {
		want := 75 * 0.0002
		if s.Family == "c4d" {
			want = 75*0.0001 + 6.75/730
		}
		if d := s.DiskHour - want; d > 1e-9 || d < -1e-9 {
			t.Errorf("%s: boot disk %v USD/h, want %v", s.Type, s.DiskHour, want)
		}
	}
	if b.Disks["us-central1"]["hyperdisk-balanced"] != 0.0001 {
		t.Error("the capacity price changed")
	}
}
