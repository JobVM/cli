// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/machine"
)

// demand returns the demand of a quota key, or fails the test.
func demand(t *testing.T, n *QuotaNeed, key string) Demand {
	t.Helper()
	for _, d := range n.Demands {
		if d.Key.String() == key {
			return d
		}
	}
	var keys []string
	for _, d := range n.Demands {
		keys = append(keys, d.Key.String())
	}
	t.Fatalf("no demand %q in %v", key, keys)
	return Demand{}
}

func hasDemand(n *QuotaNeed, key string) bool {
	for _, d := range n.Demands {
		if d.Key.String() == key {
			return true
		}
	}
	return false
}

func TestNeedsDefault(t *testing.T) {
	n, err := Needs(QuotaConfig{Sizer: offSizer, Region: "us-central1", PeakJobs: 10})
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string][2]float64{ // peak, one job
		"N2D-CPUS us-central1":               {20, 2},
		"CPUS-PER-VM-FAMILY N4A us-central1": {20, 0},
		"CPUS-ALL-REGIONS":                   {20, 2},
		"PREEMPTIBLE-CPUS us-central1":       {20, 2},
		"INSTANCES us-central1":              {10, 1},
		"SSD-TOTAL-GB us-central1":           {750, 75},
		"HDB-TOTAL-GB us-central1":           {750, 0},
	} {
		d := demand(t, n, key)
		if d.Peak != want[0] || d.PerJob != want[1] {
			t.Errorf("%s: peak %g, one job %g; want %v", key, d.Peak, d.PerJob, want)
		}
	}
	// The general CPUS quota is for E2 and N1 only; NAT egress uses no address.
	if hasDemand(n, "CPUS us-central1") || hasDemand(n, "IN-USE-ADDRESSES us-central1") {
		t.Errorf("unexpected demand: %+v", n.Demands)
	}
	if d := demand(t, n, "CPUS-PER-VM-FAMILY N4A us-central1"); d.Key.DimsFlag() != "region=us-central1,vm_family=N4A" {
		t.Errorf("dims %q", d.Key.DimsFlag())
	}
}

func TestNeedsConfig(t *testing.T) {
	cat := `{"fleets":{
		"big":{"runner":"16cpu-linux-x64","labels":"spot=false","max_vms":3},
		"gpu":{"labels":"gpu=l4/spot=false","max_vms":2},
		"ssd":{"labels":"cpu=8/family=n2/extras=local-ssd","max_vms":1},
		"warm":{"labels":"cpu=4","pool":{"size":2,"mode":"hot"}}
	}}`
	n, err := Needs(QuotaConfig{Sizer: offSizer, Region: "us-central1", PeakJobs: 4, CPU: 4, NoARM: true, CatalogJSON: cat,
		SpotStrategy: "on-demand", ExternalIP: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range n.Workloads {
		if w.Err != "" {
			t.Errorf("%s: %s", w.Name, w.Err)
		}
	}
	// Shared: 4 jobs x 4 vCPU (default and fleet warm). Own: big 3 x 16.
	// The hot pool of fleet warm (no max_vms) waits next to the busy VMs: 2 x 4.
	if d := demand(t, n, "N2D-CPUS us-central1"); d.Peak != 4*4+3*16+2*4 || d.PerJob != 4 {
		t.Errorf("N2D: %+v", d)
	}
	if d := demand(t, n, "INSTANCES us-central1"); d.Peak != 4+3+2+1+2 {
		t.Errorf("INSTANCES: %+v", d)
	}
	if d := demand(t, n, "IN-USE-ADDRESSES us-central1"); d.Peak != 4+3+2+1+2 {
		t.Errorf("IN_USE_ADDRESSES: %+v", d)
	}
	if d := demand(t, n, "NVIDIA-L4-GPUS us-central1"); d.Peak != 2 {
		t.Errorf("L4: %+v", d)
	}
	if !hasDemand(n, "GPUS-ALL-REGIONS") || hasDemand(n, "PREEMPTIBLE-CPUS us-central1") || hasDemand(n, "CPUS-PER-VM-FAMILY N4A us-central1") {
		t.Errorf("demands: %+v", n.Demands)
	}
	if d := demand(t, n, "LOCAL-SSD-TOTAL-GB-PER-VM-FAMILY N2 us-central1"); d.Peak != 375 {
		t.Errorf("local SSD: %+v", d)
	}
	if d := demand(t, n, "N2-CPUS us-central1"); d.Peak != 8 {
		t.Errorf("N2: %+v", d)
	}
}

func TestNeedsSuspendedPool(t *testing.T) {
	cat := `{"presets":{"quad":{"labels":"cpu=4","pool":{"size":3}}}}`
	n, err := Needs(QuotaConfig{Sizer: offSizer, PeakJobs: 1, NoARM: true, CatalogJSON: cat})
	if err != nil {
		t.Fatal(err)
	}
	// A suspended pool holds instances and disks, not vCPUs.
	if d := demand(t, n, "N2D-CPUS us-central1"); d.Peak != 2 {
		t.Errorf("N2D: %+v", d)
	}
	if d := demand(t, n, "INSTANCES us-central1"); d.Peak != 1+3 {
		t.Errorf("INSTANCES: %+v", d)
	}
	// The memory state of each suspended VM uses the "Persistent disk
	// standard (GB)" quota (R-SP-4): n2d-standard-4 has 16 GB.
	if d := demand(t, n, "DISKS-TOTAL-GB us-central1"); d.Peak != 3*16 || len(d.By) != 1 || !strings.Contains(d.By[0], "(suspend)") {
		t.Errorf("DISKS-TOTAL-GB: %+v", d)
	}
	// A stop pool and a hot pool keep no memory state.
	for _, mode := range []string{"stop", "hot"} {
		cat := `{"presets":{"quad":{"labels":"cpu=4","pool":{"size":3,"mode":"` + mode + `"}}}}`
		n, err := Needs(QuotaConfig{Sizer: offSizer, PeakJobs: 1, NoARM: true, CatalogJSON: cat})
		if err != nil {
			t.Fatal(err)
		}
		if hasDemand(n, "DISKS-TOTAL-GB us-central1") {
			t.Errorf("%s pool: a DISKS-TOTAL-GB demand", mode)
		}
	}
}

// TestNeedsParkedPoolLocalSSD: the pool discards the Local SSD data at
// the park (gcp.GCE.Suspend and Stop), so the Local SSD GB do not go to
// DISKS_TOTAL_GB (docs/quotas.md, fact Q5). The Local SSD quotas stay.
func TestNeedsParkedPoolLocalSSD(t *testing.T) {
	for mode, disks := range map[string]float64{"suspend": 2 * 32, "stop": 0} {
		cat := `{"presets":{"fast":{"labels":"cpu=8/family=n2/extras=local-ssd","pool":{"size":2,"mode":"` + mode + `"}}}}`
		n, err := Needs(QuotaConfig{Sizer: offSizer, PeakJobs: 1, NoARM: true, CatalogJSON: cat})
		if err != nil {
			t.Fatal(err)
		}
		// n2-standard-8: 32 GB of memory, one 375 GB Local SSD.
		if disks == 0 {
			if hasDemand(n, "DISKS-TOTAL-GB us-central1") {
				t.Errorf("%s pool: a DISKS-TOTAL-GB demand", mode)
			}
		} else if d := demand(t, n, "DISKS-TOTAL-GB us-central1"); d.Peak != disks {
			t.Errorf("%s pool: DISKS-TOTAL-GB %g, want %g (memory only)", mode, d.Peak, disks)
		}
		if d := demand(t, n, "LOCAL-SSD-TOTAL-GB-PER-VM-FAMILY N2 us-central1"); d.Peak != 2*375 {
			t.Errorf("%s pool: local SSD %+v", mode, d)
		}
	}
}

func TestNeedsBadCatalog(t *testing.T) {
	if _, err := Needs(QuotaConfig{Sizer: offSizer, CatalogJSON: `{"fleets":{"x":{"runner":"nope"}}}`}); err == nil {
		t.Error("bad catalog accepted")
	}
}

// quotaFake answers like the dev project on 2026-11-21: N2D 16 (full),
// C4A 24, Hyperdisk 500 GB, a denied N2D request, QUOTA_EXCEEDED in the log.
// N4A 24 is a test value: n4a is the first arm64 default family since
// 2026-11-28, so the arm64 lines use the N4A quota.
func quotaFake() *fakeAPI {
	f := newFake()
	f.set("GET", computeAPI+"projects/p1/regions/us-central1", map[string]any{"quotas": []any{
		map[string]any{"metric": "CPUS", "limit": 200, "usage": 1},
		map[string]any{"metric": "N2D_CPUS", "limit": 16, "usage": 16},
		map[string]any{"metric": "PREEMPTIBLE_CPUS", "limit": 0, "usage": 0},
		map[string]any{"metric": "INSTANCES", "limit": 24, "usage": 8},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 2048, "usage": 450},
	}})
	f.set("GET", computeAPI+"projects/p1", map[string]any{"quotas": []any{map[string]any{"metric": "CPUS_ALL_REGIONS", "limit": 96, "usage": 25}}})
	info := quotasAPI + "projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/"
	f.set("GET", info+"CPUS-PER-VM-FAMILY-per-project-region", map[string]any{"quotaId": "CPUS-PER-VM-FAMILY-per-project-region",
		"dimensionsInfos": []any{
			map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C4"}, "details": map[string]any{"value": "24"}},
			map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C4A"}, "details": map[string]any{"value": "24"}},
			map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "N4A"}, "details": map[string]any{"value": "24"}},
			map[string]any{"dimensions": map[string]any{"vm_family": "N4A"}, "applicableLocations": []string{"europe-west12"}, "details": map[string]any{"value": "8"}},
		}})
	f.set("GET", info+"HDB-TOTAL-GB-per-project-region", map[string]any{"quotaId": "HDB-TOTAL-GB-per-project-region",
		"dimensionsInfos": []any{
			map[string]any{"dimensions": map[string]any{"region": "us-central1"}, "details": map[string]any{"value": "500"}},
			map[string]any{"applicableLocations": []string{"us-east1"}, "details": map[string]any{"value": "100"}},
		}})
	f.set("GET", quotasAPI+"projects/p1/locations/global/quotaPreferences", map[string]any{"quotaPreferences": []any{
		map[string]any{"name": "projects/p1/locations/global/quotaPreferences/jobvm-n2d", "service": "compute.googleapis.com",
			"quotaId": "N2D-CPUS-per-project-region", "dimensions": map[string]any{"region": "us-central1"},
			"quotaConfig": map[string]any{"preferredValue": "64", "grantedValue": "16", "stateDetail": "Quota request denied"},
			"updateTime":  ts(4 * time.Hour)},
		map[string]any{"name": "projects/p1/locations/global/quotaPreferences/jobvm-all", "service": "compute.googleapis.com",
			"quotaId": "CPUS-ALL-REGIONS-per-project", "reconciling": true,
			"quotaConfig": map[string]any{"preferredValue": "200"}, "updateTime": ts(time.Hour)},
		map[string]any{"name": "projects/p1/locations/global/quotaPreferences/other", "service": "run.googleapis.com", "quotaId": "x"},
	}})
	quotaErr := `launcher: no capacity: googleapi: Error 403: FORBIDDEN: errors:{code:"QUOTA_EXCEEDED" error_details:{quota_info:{dimensions:{key:"region" value:"us-central1"} limit:16 limit_name:"N2D-CPUS-per-project-region" metric_name:"compute.googleapis.com/n2d_cpus"}} message:"Quota 'N2D_CPUS' exceeded.  Limit: 16.0 in region us-central1."}`
	stockout := `launcher: no capacity: googleapi: Error 503: errors:{code:"ZONE_RESOURCE_POOL_EXHAUSTED_WITH_DETAILS"}`
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{
		map[string]any{"timestamp": ts(2 * time.Minute), "severity": "WARNING", "jsonPayload": map[string]any{"err": quotaErr}},
		map[string]any{"timestamp": ts(5 * time.Minute), "severity": "WARNING", "jsonPayload": map[string]any{"err": quotaErr}},
		map[string]any{"timestamp": ts(3 * time.Minute), "severity": "WARNING", "jsonPayload": map[string]any{"err": stockout}},
	}})
	return f
}

func quotaReport(t *testing.T, f *fakeAPI, cfg QuotaConfig) *QuotaReport {
	t.Helper()
	if cfg.Sizer == nil {
		// These tests expect one default family (n2d on x64).
		cfg.Sizer = offSizer
	}
	n, err := Needs(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := &QuotaReader{API: f, Project: "p1", Service: "jobvm-controller", Now: func() time.Time { return now }}
	rep, err := r.Read(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func line(t *testing.T, rep *QuotaReport, key string) QuotaLine {
	t.Helper()
	for _, l := range rep.Lines {
		if l.Key.String() == key {
			return l
		}
	}
	t.Fatalf("no line %s", key)
	return QuotaLine{}
}

func TestQuotaReport(t *testing.T) {
	rep := quotaReport(t, quotaFake(), QuotaConfig{Region: "us-central1", PeakJobs: 10, CPU: 4})
	if rep.Status != provider.Warn {
		t.Errorf("status %s", rep.Status)
	}
	n2d := line(t, rep, "N2D-CPUS us-central1")
	if n2d.Status != provider.Warn || n2d.Ask != 40 || n2d.Fits() != 4 || n2d.Pref == nil || n2d.Pref.State() != "denied" {
		t.Errorf("N2D: %+v", n2d)
	}
	if !strings.Contains(n2d.Text(), "need 40 vCPU (1 job: 4), limit 16, used 16: fits 4 of 10 jobs") {
		t.Errorf("N2D text: %s", n2d.Text())
	}
	n4a := line(t, rep, "CPUS-PER-VM-FAMILY N4A us-central1")
	if !n4a.HasLimit || n4a.Limit != 24 || n4a.HasUsage || n4a.Ask != 40 || n4a.Status != provider.Warn {
		t.Errorf("N4A: %+v", n4a)
	}
	if !strings.Contains(n4a.Text(), "fits 6 of 10 jobs") {
		t.Errorf("N4A text: %s", n4a.Text())
	}
	// C4A is not the first arm64 family: no line for it.
	for _, l := range rep.Lines {
		if l.Key.DimValue == "C4A" {
			t.Errorf("a line for C4A: %+v", l)
		}
	}
	if l := line(t, rep, "HDB-TOTAL-GB us-central1"); l.Limit != 500 || l.Fits() != 6 {
		t.Errorf("HDB: %+v", l)
	}
	if l := line(t, rep, "PREEMPTIBLE-CPUS us-central1"); l.Status != provider.Pass || l.Ask != 0 {
		t.Errorf("PREEMPTIBLE: %+v", l)
	}
	// A pending request: no second request, even when it is below the need.
	all := line(t, rep, "CPUS-ALL-REGIONS")
	if all.Status != provider.Pass || all.Pref == nil || all.Pref.State() != "pending" {
		t.Errorf("CPUS_ALL_REGIONS: %+v", all)
	}
	if len(rep.Prefs) != 2 {
		t.Errorf("prefs of other services must be dropped: %+v", rep.Prefs)
	}
	if len(rep.Events) != 2 || rep.Events[0].Quota != "N2D-CPUS-per-project-region" || rep.Events[0].Count != 2 || rep.Events[0].Limit != "16" {
		t.Errorf("events: %+v", rep.Events)
	}
	if got := rep.Events[1].Text(now); !strings.Contains(got, "ZONE_RESOURCE_POOL_EXHAUSTED") || !strings.Contains(got, "not a quota") {
		t.Errorf("stockout: %s", got)
	}
	reqs := rep.Requests()
	var ids []string
	for _, q := range reqs {
		ids = append(ids, q.Key.String()+"="+num(q.Value))
	}
	if strings.Join(ids, " ") != "CPUS-PER-VM-FAMILY N4A us-central1=40 N2D-CPUS us-central1=40 HDB-TOTAL-GB us-central1=750" {
		t.Errorf("requests: %v", ids)
	}
}

func TestQuotaFail(t *testing.T) {
	f := quotaFake()
	f.set("GET", computeAPI+"projects/p1/regions/us-central1", map[string]any{"quotas": []any{
		map[string]any{"metric": "N2D_CPUS", "limit": 0, "usage": 0},
		map[string]any{"metric": "INSTANCES", "limit": 24, "usage": 0},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 2048, "usage": 0},
	}})
	rep := quotaReport(t, f, QuotaConfig{Region: "us-central1", PeakJobs: 10})
	if l := line(t, rep, "N2D-CPUS us-central1"); l.Status != provider.Fail || !strings.Contains(l.Note, "one default job needs 2") {
		t.Errorf("N2D: %+v", l)
	}
	if rep.Status != provider.Fail {
		t.Errorf("status %s", rep.Status)
	}
	// With a fallback family that holds one job, the launcher can run it: WARN.
	rep = quotaReport(t, f, QuotaConfig{Region: "us-central1", PeakJobs: 10, Families: "n2d,c4"})
	if l := line(t, rep, "N2D-CPUS us-central1"); l.Status != provider.Warn || !strings.Contains(l.Note, "falls back to CPUS-PER-VM-FAMILY C4") {
		t.Errorf("N2D with fallback: %+v (alts %+v)", l, l.Alts)
	}
}

func TestQuotaInfoMissing(t *testing.T) {
	f := quotaFake()
	info := quotasAPI + "projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/"
	f.set("GET", info+"CPUS-PER-VM-FAMILY-per-project-region", &HTTPError{Code: 403, Msg: "Cloud Quotas API has not been used"})
	rep := quotaReport(t, f, QuotaConfig{PeakJobs: 1})
	if l := line(t, rep, "CPUS-PER-VM-FAMILY N4A us-central1"); l.Status != provider.Skip || l.Note != "limit not read" {
		t.Errorf("N4A: %+v", l)
	}
	if rep.InfoErr == nil {
		t.Error("no InfoErr")
	}
}

func TestQuotaResultText(t *testing.T) {
	rep := quotaReport(t, quotaFake(), QuotaConfig{Region: "us-central1", PeakJobs: 10, CPU: 4})
	r := QuotaResult(rep, "p1", "us-central1", now)
	want(t, r, provider.Warn, "These quotas are full or too small for 10 jobs at the same time: CPUS-PER-VM-FAMILY N4A us-central1, N2D-CPUS us-central1, HDB-TOTAL-GB us-central1; 2 QUOTA_EXCEEDED in 24h")
	want(t, r, provider.Warn, "24h: 2x QUOTA_EXCEEDED N2D-CPUS-per-project-region (limit 16), last 120s ago")
	want(t, r, provider.Warn, "request jobvm-n2d: denied, asked 64, granted 16 (Quota request denied)")
	want(t, r, provider.Warn, "request jobvm-all: pending, asked 200, granted -")
	want(t, r, provider.Warn, "ask for N2D-CPUS us-central1 = 40: gcloud quotas preferences update jobvm-n2d --project=p1")
	want(t, r, provider.Warn, "console: https://console.cloud.google.com/iam-admin/quotas?project=p1")
	if !strings.HasPrefix(r.Fix, "jobvm quota request --project p1 --region us-central1") {
		t.Errorf("fix %q", r.Fix)
	}
}

func TestQuotaCheck(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.quota"), provider.Pass, "The quotas are large enough for 10 jobs at the same time")
	f.set("GET", computeAPI+"projects/p1/regions/us-central1", map[string]any{"quotas": []any{
		map[string]any{"metric": "N2D_CPUS", "limit": 16, "usage": 4},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 4096, "usage": 0},
	}})
	r := runCheck(t, checker(t, f, srv, map[string]string{"max-vms": "10", "vm-cpus": "2"}), "gcp.quota")
	want(t, r, provider.Warn, "N2D-CPUS us-central1: need 20 vCPU (1 job: 2), limit 16, used 4: fits 8 of 10 jobs")
	want(t, r, provider.Warn, "ask for N2D-CPUS us-central1 = 20: gcloud quotas preferences create")
	f.set("GET", computeAPI+"projects/p1", map[string]any{"quotas": []any{map[string]any{"metric": "CPUS_ALL_REGIONS", "limit": 1, "usage": 0}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.quota"), provider.Fail, "one default job does not fit: CPUS-ALL-REGIONS")
	// QUOTA_EXCEEDED in the log makes a fitting install WARN.
	f = healthy(srv.URL)
	f.set("POST", loggingAPI+"entries:list", quotaFake().resp["POST "+loggingAPI+"entries:list"])
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.quota"), provider.Warn, "Google refused 2 VM starts in 24h because a quota was full")

	// The WARN line of a region= job that waits for quota (R-E5-2) makes a
	// fitting install WARN, with the fix.
	f = healthy(srv.URL)
	msg := "launch: the label region= keeps the job in a region with no free quota; one VM needs more than the limit, so the job never starts there. Ask for more quota (jobvm quota plan), use a smaller shape, or remove region= so that overflow_regions can take the job"
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{
		map[string]any{"timestamp": now.Add(-4 * time.Minute).Format(time.RFC3339Nano), "severity": "WARNING", "jsonPayload": map[string]any{
			"message": msg, "region_label": "europe-west4", "quota": "C3D_CPUS", "region": "europe-west4", "limit": 8.0, "never_fits": true}},
		map[string]any{"timestamp": now.Add(-20 * time.Minute).Format(time.RFC3339Nano), "severity": "WARNING", "jsonPayload": map[string]any{
			"message": msg, "region_label": "europe-west4", "quota": "C3D_CPUS", "region": "europe-west4", "limit": 8.0, "never_fits": true}},
	}})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.quota")
	want(t, r, provider.Warn, "jobs with region= waited for quota in europe-west4 in 24h")
	want(t, r, provider.Warn, "24h: 2x a job with region=europe-west4 waited for C3D_CPUS (limit 8); one VM needs more than the limit, so the job never starts there, last 240s ago")
	if !strings.Contains(r.Fix, "remove region=") {
		t.Errorf("fix %q", r.Fix)
	}
}

// The insert errors of C4D VMs in the dev project, 2026-11-28: the
// quota ID is the same for all newer families, so the line names the
// family and the region, and the advice gives the dimensions.
func TestQuotaEventsVMFamily(t *testing.T) {
	c4d := `launcher: all 2 options failed (1 skipped after a quota or a "not offered" error): quota C4D_CPUS exceeded: googleapi: Error 403: FORBIDDEN: errors:{code:"QUOTA_EXCEEDED"  error_details:{quota_info:{dimensions:{key:"region"  value:"us-central1"}  dimensions:{key:"vm_family"  value:"C4D"}  limit:24  limit_name:"CPUS-PER-VM-FAMILY-per-project-region"  metric_name:"compute.googleapis.com/cpus_per_vm_family"}}  message:"Quota 'CPUS_PER_VM_FAMILY' exceeded.  Limit: 24.0 in region us-central1."}`
	c4 := strings.ReplaceAll(c4d, `"C4D"`, `"C4"`)
	f := newFake()
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{
		map[string]any{"timestamp": ts(2 * time.Minute), "severity": "WARNING", "jsonPayload": map[string]any{"err": c4d}},
		map[string]any{"timestamp": ts(3 * time.Minute), "severity": "WARNING", "jsonPayload": map[string]any{"err": c4d}},
		map[string]any{"timestamp": ts(4 * time.Minute), "severity": "WARNING", "jsonPayload": map[string]any{"err": c4}},
	}})
	es, err := QuotaEvents(context.Background(), f, "p1", "jobvm-controller", now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 2 || es[0].Family != "C4D" || es[0].Count != 2 || es[0].Region != "us-central1" || es[1].Family != "C4" {
		t.Fatalf("events %+v", es)
	}
	got := es[0].Text(now)
	for _, w := range []string{
		"2x QUOTA_EXCEEDED CPUS-PER-VM-FAMILY-per-project-region vm_family=C4D in us-central1 (limit 24)",
		"the controller logs name it C4D_CPUS",
		"--quota-id=CPUS-PER-VM-FAMILY-per-project-region --dimensions=region=us-central1,vm_family=C4D",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("text %q has no %q", got, w)
		}
	}
}

func TestQuotaCommand(t *testing.T) {
	k := QuotaKey{ID: "CPUS-PER-VM-FAMILY-per-project-region", Region: "us-central1", DimName: "vm_family", DimValue: "C4A"}
	q := QuotaRequest{Key: k, Value: 48, PrefID: newPrefID(k), Justification: "JobVM test."}
	got := q.Command("p1", "")
	exp := `gcloud quotas preferences create --project=p1 --service=compute.googleapis.com --quota-id=CPUS-PER-VM-FAMILY-per-project-region --preferred-value=48 --dimensions=region=us-central1,vm_family=C4A --preference-id=jobvm-cpus-per-vm-family-c4a-us-central1 --justification="JobVM test." --email=YOUR_EMAIL`
	if got != exp {
		t.Errorf("create:\n got %s\nwant %s", got, exp)
	}
	q = QuotaRequest{Key: QuotaKey{ID: "CPUS-ALL-REGIONS-per-project"}, Value: 200, PrefID: "jobvm-all", Existing: true, Justification: "x"}
	exp = `gcloud quotas preferences update jobvm-all --project=p1 --service=compute.googleapis.com --quota-id=CPUS-ALL-REGIONS-per-project --preferred-value=200 --justification="x" --email=ops@example.com`
	if got := q.Command("p1", "ops@example.com"); got != exp {
		t.Errorf("update:\n got %s\nwant %s", got, exp)
	}
	if id := newPrefID(QuotaKey{ID: strings.Repeat("X", 80) + "-per-project-region", Region: "us-central1"}); len(id) > 63 {
		t.Errorf("id too long: %s", id)
	}
	if QuotaMetricFor("N2D-CPUS-per-project-region") != "N2D_CPUS" || QuotaMetricFor("CPUS-ALL-REGIONS-per-project") != "CPUS_ALL_REGIONS" ||
		QuotaMetricFor("HDB-TOTAL-GB-per-project-region") != "" {
		t.Error("QuotaMetricFor")
	}
}

// patchRec records PATCH calls.
type patchRec struct {
	urls   []string
	bodies []map[string]any
	err    error
}

func (p *patchRec) Patch(_ context.Context, u string, in, _ any) error {
	p.urls = append(p.urls, u)
	p.bodies = append(p.bodies, in.(map[string]any))
	return p.err
}

func TestSendQuotaRequest(t *testing.T) {
	k := QuotaKey{ID: "N2D-CPUS-per-project-region", Region: "us-central1"}
	q := QuotaRequest{Key: k, Value: 40, PrefID: "jobvm-n2d-cpus-us-central1", Justification: "JobVM test."}
	var p patchRec
	if err := SendQuotaRequest(context.Background(), &p, "p1", q, "", true); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(p.urls[0])
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/v1/projects/p1/locations/global/quotaPreferences/jobvm-n2d-cpus-us-central1" ||
		u.Query().Get("validateOnly") != "true" || u.Query().Get("allowMissing") != "true" ||
		u.Query().Get("updateMask") != "quotaConfig.preferredValue,justification" {
		t.Errorf("url %s", p.urls[0])
	}
	b := p.bodies[0]
	if b["quotaId"] != k.ID || b["service"] != "compute.googleapis.com" || b["quotaConfig"].(map[string]any)["preferredValue"] != "40" ||
		b["dimensions"].(map[string]string)["region"] != "us-central1" || b["contactEmail"] != nil {
		t.Errorf("body %+v", b)
	}
	if err := SendQuotaRequest(context.Background(), &p, "p1", q, "ops@example.com", false); err != nil {
		t.Fatal(err)
	}
	u, _ = url.Parse(p.urls[1])
	if u.Query().Has("validateOnly") || u.Query().Get("updateMask") != "quotaConfig.preferredValue,justification,contactEmail" ||
		p.bodies[1]["contactEmail"] != "ops@example.com" {
		t.Errorf("real request: %s %+v", p.urls[1], p.bodies[1])
	}
}

func TestPrefState(t *testing.T) {
	for _, c := range []struct {
		p    QuotaPref
		want string
	}{
		{QuotaPref{Reconciling: true, Preferred: 64}, "pending"},
		{QuotaPref{Preferred: 64, Granted: 16, HasGranted: true, StateDetail: "Quota request denied"}, "denied"},
		{QuotaPref{Preferred: 96, Granted: 96, HasGranted: true}, "granted"},
		{QuotaPref{Preferred: 96, Granted: 48, HasGranted: true}, "partly granted"},
		{QuotaPref{Preferred: 96}, "unknown"},
	} {
		if got := c.p.State(); got != c.want {
			t.Errorf("%+v: %s, want %s", c.p, got, c.want)
		}
	}
}

// offSizer keeps one default family (n2d on x64), as the tests expect.
// The machine package tests the default family list.
var offSizer = machine.Sizer{Fallback: machine.FallbackOff, FamiliesX64: []string{"n2d"}}
