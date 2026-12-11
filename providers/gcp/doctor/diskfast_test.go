// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/machine"
)

const quotaInfoURL = quotasAPI + "projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/"

// hdbInfos sets the four Hyperdisk performance quota infos. The values
// have the form of the Cloud Quotas API (read in a dev project on
// 2026-11-29: region -1, zone 6000000 IOPS and 2000000 MiB/s).
func hdbInfos(f *fakeAPI, regionIOPS, zoneIOPS, regionMBps, zoneMBps string) {
	for id, v := range map[string]string{
		"HDB-TOTAL-IOPS-per-project-region": regionIOPS, "HDB-TOTAL-IOPS-per-project-zone": zoneIOPS,
		"HDB-TOTAL-THROUGHPUT-per-project-region": regionMBps, "HDB-TOTAL-THROUGHPUT-per-project-zone": zoneMBps,
	} {
		locs := []string{"us-central1", "us-east1"}
		if strings.HasSuffix(id, "-zone") {
			locs = []string{"us-central1-a", "us-central1-b", "us-central1-c", "us-east1-b"}
		}
		f.set("GET", quotaInfoURL+id, map[string]any{"quotaId": id, "dimensionsInfos": []any{
			map[string]any{"applicableLocations": locs, "details": map[string]any{"value": v}}}})
	}
}

func diskFastFacts(env, params map[string]string) *Facts {
	return &Facts{Name: "jobvm", Project: proj, Region: reg, Env: env, Params: params}
}

func TestDiskFastQuotaPass(t *testing.T) {
	f := newFake()
	hdbInfos(f, "-1", "6000000", "-1", "2000000")
	r := DiskFastQuota(context.Background(), f, diskFastFacts(nil, nil))
	want(t, r, provider.Pass, "hold 10 disk=fast jobs")
	want(t, r, provider.Pass, "HDB-TOTAL-IOPS us-central1: need 150000 IOPS (1 VM: 15000), no limit")
	want(t, r, provider.Pass, "HDB-TOTAL-IOPS us-central1-a: need 150000 IOPS (1 VM: 15000), limit 6000000")
	want(t, r, provider.Pass, "HDB-TOTAL-THROUGHPUT us-central1-a: need 4000 MiB/s (1 VM: 400), limit 2000000")
	if len(f.calls) != 4 {
		t.Errorf("calls %v; want 4 quota info reads", f.calls)
	}
}

func TestDiskFastQuotaWarn(t *testing.T) {
	f := newFake()
	hdbInfos(f, "-1", "6000000", "-1", "2000000")
	// 500 jobs x 15000 IOPS = 7,500,000 > 6,000,000 in one zone.
	r := DiskFastQuota(context.Background(), f, diskFastFacts(map[string]string{"JOBVM_DISK_DEFAULT": "fast"}, map[string]string{"max-vms": "500"}))
	want(t, r, provider.Warn, "disk=fast for jobs without disk=: disk_default = fast")
	want(t, r, provider.Warn, "below the peak of 500 disk=fast jobs: HDB-TOTAL-IOPS us-central1-a")
	want(t, r, provider.Warn, "fits 400 of 500 jobs")
	want(t, r, provider.Warn, "--quota-id=HDB-TOTAL-IOPS-per-project-zone --preferred-value=7500000 --dimensions=zone=us-central1-a --preference-id=jobvm-hdb-total-iops-us-central1-a")
	if strings.Contains(r.Reason, "THROUGHPUT") {
		t.Errorf("reason %q: throughput fits (500 x 400 = 200000)", r.Reason)
	}
}

func TestDiskFastQuotaFail(t *testing.T) {
	f := newFake()
	// A regional IOPS limit below one VM; the settings of the install.
	hdbInfos(f, "20000", "-1", "-1", "-1")
	r := DiskFastQuota(context.Background(), f, diskFastFacts(map[string]string{"JOBVM_DISK_FAST_IOPS": "30000", "JOBVM_DISK_FAST_MBPS": "500", "JOBVM_DISK_DEFAULT": "fast"}, nil))
	want(t, r, provider.Fail, "no disk=fast VM on a Hyperdisk shape fits: HDB-TOTAL-IOPS us-central1")
	want(t, r, provider.Fail, "30000 IOPS, 500 MiB/s per VM")
}

// TestDiskFastQuotaLabelOnly: with no default that gives disk=fast, only
// jobs with the label disk=fast use it. A large max_vms is then no WARN
// and a small limit is no FAIL: PASS with an info line.
func TestDiskFastQuotaLabelOnly(t *testing.T) {
	for _, tc := range []struct {
		name               string
		env                map[string]string
		regionIOPS, maxVMs string
		info               string
	}{
		{"large max_vms", map[string]string{"JOBVM_DISK_DEFAULT": "standard"}, "-1", "500", "info: the worst case does not fit"},
		{"no VM fits", map[string]string{"JOBVM_DISK_FAST_IOPS": "30000"}, "20000", "", "info: no disk=fast VM on a Hyperdisk shape fits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			hdbInfos(f, tc.regionIOPS, "6000000", "-1", "2000000")
			r := DiskFastQuota(context.Background(), f, diskFastFacts(tc.env, map[string]string{"max-vms": tc.maxVMs}))
			want(t, r, provider.Pass, "disk=fast is not a default of the install")
			want(t, r, provider.Pass, tc.info)
			want(t, r, provider.Pass, "only jobs with the label disk=fast use it")
			want(t, r, provider.Pass, "gcloud") // the quota request stays in the details
			if r.Fix != "" {
				t.Errorf("fix %q for a PASS", r.Fix)
			}
		})
	}
}

// TestDiskFastQuotaDefaults: each setting that gives disk=fast to jobs
// without disk= keeps the WARN of the worst case.
func TestDiskFastQuotaDefaults(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		line string
	}{
		{map[string]string{"JOBVM_DISK_DEFAULT": "FAST"}, "disk_default = fast"},
		{map[string]string{"JOBVM_OPTIMIZE_DEFAULT": "speed"}, "optimize_default = speed"},
		{map[string]string{"JOBVM_CATALOG": `{"presets":{"big":{"labels":"cpu=8/disk=fast"}}}`}, "preset big with disk=fast"},
		{map[string]string{"JOBVM_CATALOG": `{"presets":{"big":{"labels":"cpu=8/disk=fast"}},"fleets":{"ci":{"runner":"big"}}}`}, "fleet ci with disk=fast"},
		{map[string]string{"JOBVM_CATALOG": `{"fleets":{"fast":{"labels":"cpu=4/disk=150/disk=fast"}}}`}, "fleet fast with disk=fast"},
	} {
		t.Run(tc.line, func(t *testing.T) {
			f := newFake()
			hdbInfos(f, "-1", "6000000", "-1", "2000000")
			r := DiskFastQuota(context.Background(), f, diskFastFacts(tc.env, map[string]string{"max-vms": "500"}))
			want(t, r, provider.Warn, "below the peak of 500 disk=fast jobs")
			want(t, r, provider.Warn, tc.line)
		})
	}
	// A catalog with no disk=fast and other disk classes: no default. A
	// fleet part disk=ssd replaces the disk=fast of its preset, but the
	// preset itself still gives disk=fast.
	f := &Facts{Env: map[string]string{"JOBVM_DISK_DEFAULT": "ssd", "JOBVM_OPTIMIZE_DEFAULT": "cost",
		"JOBVM_CATALOG": `{"presets":{"big":{"labels":"cpu=8/disk=ssd"}}}`}}
	if d := diskFastDefaults(f); len(d) != 0 {
		t.Errorf("defaults %v; want none", d)
	}
	f.Env["JOBVM_CATALOG"] = `{"presets":{"big":{"labels":"cpu=8/disk=fast"}},"fleets":{"ci":{"runner":"big","labels":"disk=ssd"}}}`
	if d := diskFastDefaults(f); !slices.Equal(d, []string{"preset big with disk=fast"}) {
		t.Errorf("defaults %v; want only the preset", d)
	}
	f.Env["JOBVM_CATALOG"] = `{"presets":{"big":{"labels":"cpu=8/disk=ssd"}}}`
	if d := diskFastDefaults(f); len(d) != 0 {
		t.Errorf("defaults %v; want none", d)
	}
}

func TestDiskFastQuotaSkip(t *testing.T) {
	r := DiskFastQuota(context.Background(), newFake(), diskFastFacts(nil, nil))
	want(t, r, provider.Skip, "not read")
	if r.Fix == "" {
		t.Error("no fix")
	}
}

func TestZoneLimit(t *testing.T) {
	var qi quotaInfo
	raw := `{"dimensionsInfos":[
		{"dimensions":{"zone":"us-central1-b"},"details":{"value":"1000"}},
		{"dimensions":{"zone":"europe-west4-a"},"details":{"value":"5"}},
		{"applicableLocations":["us-central1-a","us-central1-b","europe-west4-a"],"details":{"value":"6000000"}}]}`
	if err := json.Unmarshal([]byte(raw), &qi); err != nil {
		t.Fatal(err)
	}
	if l, z, ok := qi.zoneLimit("us-central1"); !ok || l != 1000 || z != "us-central1-b" {
		t.Errorf("us-central1: %v %s %v", l, z, ok)
	}
	if _, _, ok := qi.zoneLimit("asia-east1"); ok {
		t.Error("asia-east1: a limit")
	}
	raw = `{"dimensionsInfos":[{"applicableLocations":["us-central1-a","us-central1-c"],"details":{"value":"-1"}}]}`
	qi = quotaInfo{}
	if err := json.Unmarshal([]byte(raw), &qi); err != nil {
		t.Fatal(err)
	}
	if l, _, ok := qi.zoneLimit("us-central1"); !ok || !math.IsInf(l, 1) {
		t.Errorf("-1: %v %v", l, ok)
	}
}

// TestNeedsDiskFast: a fleet with disk=fast on a Hyperdisk shape needs
// the provisioned IOPS and throughput of each VM; the default job does not.
func TestNeedsDiskFast(t *testing.T) {
	cat := `{"fleets":{"fast":{"labels":"cpu=4/family=c4d/disk=fast/spot=false","max_vms":3}}}`
	sz := machine.Sizer{Fallback: machine.FallbackOff, FamiliesX64: []string{"n2d"}, FastIOPS: 20000, FastMBps: 500}
	n, err := Needs(QuotaConfig{Sizer: sz, Region: "us-central1", PeakJobs: 4, NoARM: true, CatalogJSON: cat})
	if err != nil {
		t.Fatal(err)
	}
	if d := demand(t, n, "HDB-TOTAL-IOPS us-central1"); d.Peak != 3*20000 || d.PerJob != 0 || d.Unit != "IOPS" {
		t.Errorf("IOPS: %+v", d)
	}
	if d := demand(t, n, "HDB-TOTAL-THROUGHPUT us-central1"); d.Peak != 3*500 || d.Unit != "MiB/s" {
		t.Errorf("throughput: %+v", d)
	}
	// Without disk=fast: no performance demand.
	n, err = Needs(QuotaConfig{Sizer: sz, Region: "us-central1", PeakJobs: 4, NoARM: true,
		CatalogJSON: `{"fleets":{"std":{"labels":"cpu=4/family=c4d","max_vms":3}}}`})
	if err != nil {
		t.Fatal(err)
	}
	if hasDemand(n, "HDB-TOTAL-IOPS us-central1") || !hasDemand(n, "HDB-TOTAL-GB us-central1") {
		t.Errorf("demands: %+v", n.Demands)
	}
}

// TestQuotaConfigDiskFast: the doctor sizer has the disk=fast settings
// of the install.
func TestQuotaConfigDiskFast(t *testing.T) {
	cfg := QuotaConfigOf(diskFastFacts(map[string]string{"JOBVM_DISK_FAST_IOPS": "20000", "JOBVM_DISK_FAST_MBPS": "500"}, nil))
	sz, ok := cfg.Sizer.(machine.Sizer)
	if !ok || sz.FastIOPS != 20000 || sz.FastMBps != 500 {
		t.Errorf("sizer %+v", cfg.Sizer)
	}
}
