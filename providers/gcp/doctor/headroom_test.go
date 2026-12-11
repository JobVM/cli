// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/provider"
)

func TestVMUses(t *testing.T) {
	sum := func(us []quotaforecast.Usage) map[string]float64 { return quotaforecast.Sum(us) }
	// The launcher metadata gives the family, the vCPUs, the disk and the region.
	in := provider.Instance{Name: "jobvm-1", Zone: "us-central1-b", MachineType: "n2d-standard-4",
		Metadata: map[string]string{"jobvm-family": "n2d", "jobvm-vcpu": "4", "jobvm-disk-gb": "75", "jobvm-region": "us-central1"}}
	got := sum(VMUses(in, true))
	want := map[string]float64{"us-central1/N2D_CPUS": 4, "us-central1/INSTANCES": 1, "us-central1/SSD_TOTAL_GB": 75, "us-central1/IN_USE_ADDRESSES": 1}
	if len(got) != len(want) {
		t.Errorf("uses %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v (all %v)", k, got[k], v, got)
		}
	}
	// No metadata: the machine type and the zone. C4A has a vm_family
	// quota and a Hyperdisk boot disk. No external IP.
	got = sum(VMUses(provider.Instance{Zone: "europe-west4-a", MachineType: "c4a-standard-8"}, false))
	if got["europe-west4/C4A_CPUS"] != 8 || got["europe-west4/INSTANCES"] != 1 || got["europe-west4/IN_USE_ADDRESSES"] != 0 {
		t.Errorf("c4a %v", got)
	}
	if _, ok := got["europe-west4/HDB_TOTAL_GB"]; ok {
		t.Errorf("a disk of 0 GB (no metadata) adds no use: %v", got)
	}
	got = sum(VMUses(provider.Instance{Zone: "us-east1-c", MachineType: "e2-standard-2", Metadata: map[string]string{"jobvm-disk-gb": "50"}}, false))
	if got["us-east1/CPUS"] != 2 || got["us-east1/SSD_TOTAL_GB"] != 50 {
		t.Errorf("e2 %v", got)
	}
}

func TestHeadroomMetric(t *testing.T) {
	for k, want := range map[QuotaKey]string{
		{ID: "N2D-CPUS-per-project-region", Region: "r"}:                                                  "N2D_CPUS",
		{ID: "CPUS-per-project-region", Region: "r"}:                                                      "CPUS",
		{ID: "CPUS-PER-VM-FAMILY-per-project-region", Region: "r", DimName: "vm_family", DimValue: "C4A"}: "C4A_CPUS",
		{ID: "HDB-TOTAL-GB-per-project-region", Region: "r"}:                                              "HDB_TOTAL_GB",
		{ID: "IN-USE-ADDRESSES-per-project-region", Region: "r"}:                                          "IN_USE_ADDRESSES",
		{ID: "PREEMPTIBLE-CPUS-per-project-region", Region: "r"}:                                          "",
		{ID: "CPUS-ALL-REGIONS-per-project"}:                                                              "",
		{ID: "NVIDIA-T4-GPUS-per-project-region", Region: "r"}:                                            "",
	} {
		if got := HeadroomMetric(k); got != want {
			t.Errorf("%v: %q, want %q", k, got, want)
		}
	}
}

func TestHeadroomSourceLimits(t *testing.T) {
	f := quotaFake()
	fx := Discover(context.Background(), f, provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg,
		Params: map[string]string{"families": "n2d,c4a"}})
	src := &HeadroomSource{API: f, F: fx}
	ls, err := src.Limits(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]quotaforecast.Limit{}
	for _, l := range ls {
		got[l.Metric] = l
		if l.Region != reg {
			t.Errorf("region %+v", l)
		}
	}
	if l := got["N2D_CPUS"]; l.Limit != 16 || l.Usage != 16 || !l.HasUsage {
		t.Errorf("n2d %+v (all %+v)", l, ls)
	}
	if l := got["C4A_CPUS"]; l.Limit != 24 || l.HasUsage {
		t.Errorf("c4a %+v (all %+v)", l, ls)
	}
	if l := got["INSTANCES"]; l.Limit != 24 || l.Usage != 8 {
		t.Errorf("instances %+v", l)
	}
	if _, ok := got["PREEMPTIBLE_CPUS"]; ok {
		t.Errorf("preemptible quota in the forecast: %+v", ls)
	}
}

func TestQuotaHeadroomCheck(t *testing.T) {
	_, c := poolChecker(t)
	want(t, runCheck(t, c, "gcp.quota-headroom"), provider.Warn, "no JOBVM_STATE_BUCKET")

	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	want(t, runCheck(t, c, "gcp.quota-headroom"), provider.Skip, "no quota forecast yet")

	snap := quotaforecast.Snapshot{Read: now.Add(-20 * time.Minute), Threshold: 0.8, Window: "168h0m0s", Lines: []quotaforecast.Line{
		{Region: reg, Metric: "N2D_CPUS", Limit: 64, Peak: 40, PeakDay: "2026-11-20", Forecast: 40, Headroom: 0.375},
		{Region: reg, Metric: "INSTANCES", Limit: 100, Peak: 10, Forecast: 10, Headroom: 0.9},
	}}
	set := func() {
		b, _ := json.Marshal(snap)
		f.set("GET", stateURL(quotaforecast.StateKey("production")), string(b))
	}
	set()
	r := runCheck(t, c, "gcp.quota-headroom")
	want(t, r, provider.Pass, "lowest headroom 38%")
	want(t, r, provider.Pass, "limits read 20m")
	snap.Lines[0] = quotaforecast.Line{Region: reg, Metric: "N2D_CPUS", Limit: 16, Peak: 14, Other: 2, Forecast: 16, Headroom: 0, Warn: true}
	set()
	want(t, runCheck(t, c, "gcp.quota-headroom"), provider.Warn, "us-central1 N2D_CPUS (100%)")
}
