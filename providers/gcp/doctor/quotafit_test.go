// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/machine"
)

// newProjectFake answers with the quotas of a new project, measured in
// a new test project on 2026-11-26 (docs/research/fresh-install-2026-11-26.md).
func newProjectFake() *fakeAPI {
	f := newFake()
	f.set("GET", computeAPI+"projects/p1/regions/us-central1", map[string]any{"status": "UP", "quotas": []any{
		map[string]any{"metric": "CPUS", "limit": 200, "usage": 0},
		map[string]any{"metric": "N2D_CPUS", "limit": 16, "usage": 0},
		map[string]any{"metric": "N2_CPUS", "limit": 200, "usage": 0},
		map[string]any{"metric": "C3_CPUS", "limit": 24, "usage": 0},
		map[string]any{"metric": "T2D_CPUS", "limit": 24, "usage": 0},
		map[string]any{"metric": "T2A_CPUS", "limit": 96, "usage": 0},
		map[string]any{"metric": "PREEMPTIBLE_CPUS", "limit": 0, "usage": 0},
		map[string]any{"metric": "INSTANCES", "limit": 24, "usage": 0},
		map[string]any{"metric": "IN_USE_ADDRESSES", "limit": 8, "usage": 0},
		map[string]any{"metric": "STATIC_ADDRESSES", "limit": 8, "usage": 0},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 500, "usage": 0},
		map[string]any{"metric": "DISKS_TOTAL_GB", "limit": 4096, "usage": 0},
	}})
	f.set("GET", computeAPI+"projects/p1", map[string]any{"quotas": []any{
		map[string]any{"metric": "CPUS_ALL_REGIONS", "limit": 32, "usage": 0},
		map[string]any{"metric": "GPUS_ALL_REGIONS", "limit": 0, "usage": 0},
	}})
	info := quotasAPI + "projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/"
	f.set("GET", info+"CPUS-PER-VM-FAMILY-per-project-region", map[string]any{"dimensionsInfos": []any{
		map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C3D"}, "details": map[string]any{"value": "24"}},
		map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C4A"}, "details": map[string]any{"value": "24"}},
		map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "N4A"}, "details": map[string]any{"value": "24"}},
	}})
	f.set("GET", info+"HDB-TOTAL-GB-per-project-region", map[string]any{"dimensionsInfos": []any{
		map[string]any{"dimensions": map[string]any{"region": "us-central1"}, "details": map[string]any{"value": "500"}}}})
	f.set("GET", quotasAPI+"projects/p1/locations/global/quotaPreferences", map[string]any{})
	return f
}

func newProjectReport(t *testing.T, cfg QuotaConfig) *QuotaReport {
	t.Helper()
	if cfg.Region == "" {
		cfg.Region = "us-central1"
	}
	cfg.Sizer = machine.Sizer{} // the launcher default: all fallback families
	n, err := Needs(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := (&QuotaReader{API: newProjectFake(), Project: "p1"}).Read(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// withC4D adds a C4D limit to the Cloud Quotas answer of the fake. The
// C4D limit of a new project is not measured (the dev project has 24).
func withC4D(f *fakeAPI, c4d string) *fakeAPI {
	info := quotasAPI + "projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/"
	f.set("GET", info+"CPUS-PER-VM-FAMILY-per-project-region", map[string]any{"dimensionsInfos": []any{
		map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C3D"}, "details": map[string]any{"value": "24"}},
		map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C4A"}, "details": map[string]any{"value": "24"}},
		map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "N4A"}, "details": map[string]any{"value": "24"}},
		map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C4D"}, "details": map[string]any{"value": c4d}},
	}})
	return f
}

func defaultReport(t *testing.T, f *fakeAPI, peak int) *QuotaReport {
	t.Helper()
	n, err := Needs(QuotaConfig{Region: "us-central1", PeakJobs: peak, Sizer: machine.Sizer{}})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := (&QuotaReader{API: f, Project: "p1"}).Read(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// The first default family (c4d at cpu=2) in the home region holds fewer
// than max_vms default jobs: WARN and a request for the peak, also when
// the fallback families hold the rest (operator decision 2026-11-28; it
// replaces finding 15 for the first family). The fallback families get
// no request.
func TestQuotaFirstFamilyBelowPeak(t *testing.T) {
	// C4D 24 vCPU holds 12 jobs with cpu=2; the peak is 20. T2D 24, N2D 16
	// and N2 200 hold the rest.
	rep := defaultReport(t, withC4D(newProjectFake(), "24"), 20)
	c4d := line(t, rep, "CPUS-PER-VM-FAMILY C4D us-central1")
	if len(c4d.Alts) == 0 || c4d.PerJob != 2 {
		t.Fatalf("C4D is not the first default family: %+v", c4d)
	}
	if c4d.Status != provider.Warn || c4d.Ask != 40 || !strings.Contains(c4d.Note, "the first default family fits 12 of 20 jobs; the fallback families hold the rest") {
		t.Errorf("C4D: %s %q ask %v", c4d.Status, c4d.Note, c4d.Ask)
	}
	r := QuotaResult(rep, "p1", "us-central1", now)
	want(t, r, provider.Warn, "CPUS-PER-VM-FAMILY C4D us-central1")
	want(t, r, provider.Warn, "ask for CPUS-PER-VM-FAMILY C4D us-central1 = 40")
	for _, q := range rep.Requests() {
		if q.Unit == unitCPU && q.Key.ID != "CPUS-ALL-REGIONS-per-project" && q.Key.DimValue != "C4D" && q.Key.DimValue != "N4A" {
			t.Errorf("request for a fallback family: %s", q.Key)
		}
	}
	// The peak fits the first family: PASS for C4D.
	rep = defaultReport(t, withC4D(newProjectFake(), "24"), 12)
	if l := line(t, rep, "CPUS-PER-VM-FAMILY C4D us-central1"); l.Status != provider.Pass || l.Ask != 0 {
		t.Errorf("C4D with peak 12: %s %q ask %v", l.Status, l.Note, l.Ask)
	}
	// No C4D quota at all: the launcher falls back (WARN, not FAIL).
	rep = defaultReport(t, withC4D(newProjectFake(), "0"), 10)
	if l := line(t, rep, "CPUS-PER-VM-FAMILY C4D us-central1"); l.Status != provider.Warn || !strings.Contains(l.Note, "falls back") {
		t.Errorf("C4D 0: %s %q", l.Status, l.Note)
	}
}

// The new-project limits: HDB_TOTAL_GB 500 holds 6 default jobs (75 GB;
// the default job gets c4d with a Hyperdisk boot disk).
func TestDefaultJobsFit(t *testing.T) {
	rep := newProjectReport(t, QuotaConfig{PeakJobs: 10, ExternalIP: true})
	n, k, ok := rep.DefaultJobsFit()
	if !ok || n != 6 || k.ID != "HDB-TOTAL-GB-per-project-region" {
		t.Errorf("fit %d %s %v, want 6 HDB-TOTAL-GB", n, k, ok)
	}
	r := QuotaResult(rep, "p1", "us-central1", now)
	want(t, r, provider.Warn, "the current limits hold 6 parallel default jobs (first limit: HDB-TOTAL-GB us-central1)")
	// Finding 16: no gpu= job can start with GPUS_ALL_REGIONS 0.
	want(t, r, provider.Warn, "GPUS-ALL-REGIONS: limit 0: no gpu= job can start")
	want(t, r, provider.Warn, "--quota-id=GPUS-ALL-REGIONS-per-project")

	rep = newProjectReport(t, QuotaConfig{PeakJobs: 4, ExternalIP: true})
	want(t, QuotaResult(rep, "p1", "us-central1", now), provider.Pass, "the current limits hold 6 parallel default jobs")
}

func TestFitProfile(t *testing.T) {
	for _, tc := range []struct {
		peak, disk int
		externalIP bool
		egress     string
		maxVMs     int
		keepEgress bool
	}{
		// IN_USE_ADDRESSES 8 < 10: no external IPs. SSD 500 / 10 = 50 GB.
		{10, 50, true, "nat", 10, false},
		// CPUS_ALL_REGIONS 32 holds 16 jobs with cpu=2: 500 / 16 = 31 -> 30 GB.
		{20, 30, true, "nat", 16, false},
		// Everything fits: no change.
		{4, 0, true, "", 4, false},
		// No external IPs already: only the disk.
		{8, 60, false, "", 8, false},
		// The user keeps external_ip: max_vms is the address limit, 500 / 8 = 62 -> 60 GB.
		{10, 60, true, "", 8, true},
	} {
		rep := newProjectReport(t, QuotaConfig{PeakJobs: tc.peak, ExternalIP: tc.externalIP})
		p := rep.Fit(tc.keepEgress)
		if p.DiskGB != tc.disk || p.Egress != tc.egress || p.MaxVMs != tc.maxVMs {
			t.Errorf("peak %d: disk %d egress %q max_vms %d, want %d %q %d (%v)", tc.peak, p.DiskGB, p.Egress, p.MaxVMs, tc.disk, tc.egress, tc.maxVMs, p.Changes)
		}
		if tc.disk != 0 || tc.egress != "" {
			if len(p.Changes) == 0 {
				t.Errorf("peak %d: no change text", tc.peak)
			}
		}
		// The profile is true: the need with its settings fits.
		if tc.disk == 0 && tc.egress == "" {
			continue
		}
		cfg := QuotaConfig{PeakJobs: p.MaxVMs, DiskGB: p.DiskGB, ExternalIP: tc.externalIP && p.Egress == ""}
		after := newProjectReport(t, cfg)
		if n, k, _ := after.DefaultJobsFit(); n < p.MaxVMs {
			t.Errorf("peak %d: with the profile %d jobs fit (limit %s), want %d", tc.peak, n, k, p.MaxVMs)
		}
	}
}
