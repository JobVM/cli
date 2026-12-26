// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
)

func needsOf(ns []quotawire.Need) map[string]quotawire.Need {
	m := map[string]quotawire.Need{}
	for _, n := range ns {
		m[n.Metric] = n
	}
	return m
}

func TestRequestNeeds(t *testing.T) {
	r := provider.VMRequest{Region: "us-central1", MachineType: "c4d-standard-4", Family: "c4d", CPU: 4, Spot: true,
		DiskGB: 50, DiskType: "hyperdisk-balanced"}
	got := needsOf(RequestNeeds(r, true))
	if n := got["C4D_CPUS"]; n.Amount != 4 || n.Unless != "PREEMPTIBLE_CPUS" {
		t.Errorf("C4D_CPUS %+v (all %+v)", n, got)
	}
	if got["PREEMPTIBLE_CPUS"].Amount != 4 || got["INSTANCES"].Amount != 1 || got["HDB_TOTAL_GB"].Amount != 50 ||
		got["IN_USE_ADDRESSES"].Amount != 1 {
		t.Errorf("needs %+v", got)
	}
	if _, ok := got["CPUS_ALL_REGIONS"]; ok {
		t.Errorf("a global quota in the regional view: %+v", got)
	}
	// On-demand, private, pd-balanced, n2d.
	r = provider.VMRequest{Region: "us-east1", MachineType: "n2d-standard-2", Family: "n2d", CPU: 2, DiskGB: 75, DiskType: "pd-balanced", Private: true}
	got = needsOf(RequestNeeds(r, true))
	if n := got["N2D_CPUS"]; n.Amount != 2 || n.Unless != "" {
		t.Errorf("N2D_CPUS %+v", n)
	}
	if _, ok := got["IN_USE_ADDRESSES"]; ok {
		t.Errorf("a private VM needs no address: %+v", got)
	}
	if _, ok := got["PREEMPTIBLE_CPUS"]; ok || got["SSD_TOTAL_GB"].Amount != 75 {
		t.Errorf("needs %+v", got)
	}
}

func TestRegionalSourceLimits(t *testing.T) {
	f := quotaFake()
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{
			map[string]any{"machineType": computeAPI + "projects/p1/zones/us-central1-a/machineTypes/c4a-standard-4", "status": "RUNNING"},
			map[string]any{"machineType": computeAPI + "projects/p1/zones/us-central1-a/machineTypes/c4a-standard-8", "status": "TERMINATED"},
			map[string]any{"machineType": computeAPI + "projects/p1/zones/us-central1-a/machineTypes/n2d-standard-2", "status": "RUNNING"},
		}},
		"zones/us-east1-b": map[string]any{},
	}})
	src := &RegionalSource{API: f, Project: proj, Regions: []string{reg}}
	ls, err := src.Limits(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]quotaforecast.Limit{}
	for _, l := range ls {
		got[l.Metric] = l
	}
	if l := got["N2D_CPUS"]; l.Limit != 16 || l.Usage != 16 || !l.HasUsage || l.Region != reg {
		t.Errorf("N2D_CPUS %+v", l)
	}
	if l := got["C4A_CPUS"]; l.Limit != 24 || l.Usage != 4 || !l.HasUsage {
		t.Errorf("C4A_CPUS %+v (all %+v)", l, ls)
	}
	if l := got["C4_CPUS"]; l.Limit != 24 || l.Usage != 0 || !l.HasUsage {
		t.Errorf("C4_CPUS %+v", l)
	}
	if _, ok := got["PREEMPTIBLE_CPUS"]; ok {
		t.Errorf("PREEMPTIBLE_CPUS with limit 0 is not set: %+v", ls)
	}
	// Without the Cloud Quotas role: the Compute quotas only, no error.
	f = quotaFake()
	f.set("GET", quotasAPI+"projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/CPUS-PER-VM-FAMILY-per-project-region",
		&HTTPError{Code: 403, Msg: "denied"})
	ls, err = (&RegionalSource{API: f, Project: proj, Regions: []string{reg}}).Limits(context.Background())
	if err != nil || len(ls) == 0 {
		t.Fatalf("limits %v, err %v", ls, err)
	}
	for _, l := range ls {
		if strings.HasPrefix(l.Metric, "C4") {
			t.Errorf("a family line without the Cloud Quotas answer: %+v", l)
		}
	}
}

// TestFamilyUsageStates: the family usage of the view counts the VM
// states as docs/quotas.md ("VM states and quota usage") says. A spot VM
// is in the family usage only in a region without a preemptible quota.
func TestFamilyUsageStates(t *testing.T) {
	mt := func(zone, t string) string { return computeAPI + "projects/p1/zones/" + zone + "/machineTypes/" + t }
	vm := func(zone, status string, cpu int, model string) map[string]any {
		return map[string]any{"machineType": mt(zone, "c4a-standard-"+strconv.Itoa(cpu)), "status": status,
			"scheduling": map[string]any{"provisioningModel": model}}
	}
	f := quotaFake()
	f.set("GET", computeAPI+"projects/p1/regions/us-east1", map[string]any{"quotas": []any{
		map[string]any{"metric": "PREEMPTIBLE_CPUS", "limit": 32, "usage": 8},
	}})
	f.set("GET", quotasAPI+"projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/CPUS-PER-VM-FAMILY-per-project-region",
		map[string]any{"quotaId": "CPUS-PER-VM-FAMILY-per-project-region", "dimensionsInfos": []any{
			map[string]any{"dimensions": map[string]any{"vm_family": "C4A"}, "applicableLocations": []string{"us-central1", "us-east1"}, "details": map[string]any{"value": "64"}},
		}})
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{
			vm("us-central1-a", "RUNNING", 1, "STANDARD"),
			vm("us-central1-a", "STOPPING", 2, "STANDARD"),
			vm("us-central1-a", "SUSPENDING", 4, "STANDARD"),
			vm("us-central1-a", "TERMINATED", 8, "STANDARD"),
			vm("us-central1-a", "SUSPENDED", 16, "STANDARD"),
			vm("us-central1-a", "RUNNING", 32, "SPOT"), // no preemptible quota here: the family quota
		}},
		"zones/us-east1-b": map[string]any{"instances": []any{
			vm("us-east1-b", "RUNNING", 2, "STANDARD"),
			vm("us-east1-b", "RUNNING", 4, "SPOT"),
			map[string]any{"machineType": mt("us-east1-b", "c4a-standard-8"), "status": "RUNNING",
				"scheduling": map[string]any{"preemptible": true}},
		}},
	}})
	ls, err := (&RegionalSource{API: f, Project: proj, Regions: []string{"us-central1", "us-east1"}}).Limits(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]quotaforecast.Limit{}
	for _, l := range ls {
		got[l.Region+"/"+l.Metric] = l
	}
	if l := got["us-central1/C4A_CPUS"]; l.Usage != 1+2+4+32 || !l.HasUsage {
		t.Errorf("us-central1 C4A_CPUS %+v (all %+v)", l, ls)
	}
	if l := got["us-east1/C4A_CPUS"]; l.Usage != 2 || !l.HasUsage {
		t.Errorf("us-east1 C4A_CPUS %+v: the spot VMs use PREEMPTIBLE_CPUS there", l)
	}
	if l := got["us-east1/PREEMPTIBLE_CPUS"]; l.Limit != 32 || l.Usage != 8 {
		t.Errorf("us-east1 PREEMPTIBLE_CPUS %+v", l)
	}
	asked := false
	for _, c := range f.calls {
		if strings.Contains(c, "/aggregated/instances") && strings.Contains(c, "scheduling") {
			asked = true
		}
	}
	if !asked {
		t.Errorf("the instance list does not ask for the scheduling: %v", f.calls)
	}
}

// A zone that does not answer: the family usage of its region would be too low.
// The view has no family line for that region, and it keeps the other regions.
func TestFamilyUsageSilentZone(t *testing.T) {
	vms := func(zone string) map[string]any {
		return map[string]any{"instances": []any{map[string]any{"machineType": computeAPI + "projects/p1/zones/" + zone + "/machineTypes/c4a-standard-4", "status": "RUNNING"}}}
	}
	warn := func(code string) map[string]any { return map[string]any{"code": code} }
	zoneA, zoneB := vms("us-central1-a"), vms("us-east1-b")
	for _, c := range []struct {
		name string
		list map[string]any
		want string
	}{
		{"zone warning", map[string]any{"items": map[string]any{"zones/us-central1-a": zoneA, "zones/us-central1-b": map[string]any{"warning": warn("UNREACHABLE")},
			"zones/us-east1-b": zoneB, "zones/us-east1-c": map[string]any{"warning": warn("NO_RESULTS_ON_PAGE")}}}, "map[us-east1:4]"},
		{"unreachables", map[string]any{"items": map[string]any{"zones/us-central1-a": zoneA, "zones/us-east1-b": zoneB},
			"unreachables": []string{"projects/p1/zones/us-central1-b"}}, "map[us-east1:4]"},
		{"a zone of another region", map[string]any{"items": map[string]any{"zones/us-central1-a": zoneA, "zones/us-east1-b": zoneB},
			"unreachables": []string{"projects/p1/zones/europe-west1-b"}}, "map[us-central1:4 us-east1:4]"},
		{"a list warning with no zone", map[string]any{"items": map[string]any{"zones/us-central1-a": zoneA, "zones/us-east1-b": zoneB},
			"warning": warn("UNREACHABLE")}, "map[]"},
	} {
		f := quotaFake()
		f.set("GET", computeAPI+"projects/p1/regions/us-east1", map[string]any{"quotas": []any{}})
		f.set("GET", quotasAPI+"projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/CPUS-PER-VM-FAMILY-per-project-region",
			map[string]any{"quotaId": "CPUS-PER-VM-FAMILY-per-project-region", "dimensionsInfos": []any{
				map[string]any{"dimensions": map[string]any{"vm_family": "C4A"}, "applicableLocations": []string{"us-central1", "us-east1"}, "details": map[string]any{"value": "64"}},
			}})
		f.set("GET", computeAPI+"projects/p1/aggregated/instances", c.list)
		ls, err := (&RegionalSource{API: f, Project: proj, Regions: []string{"us-central1", "us-east1"}}).Limits(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]float64{}
		for _, l := range ls {
			if l.Metric == "C4A_CPUS" {
				got[l.Region] = l.Usage
			}
		}
		if fmt.Sprint(got) != c.want {
			t.Errorf("%s: family usage %v; want %s", c.name, got, c.want)
		}
	}
}

// hdbFake is quotaFake with the Hyperdisk Balanced zone quotas and a
// disk list: 6 disks of 75 GB in us-central1 (one with disk=fast), a
// pd-balanced disk, and a regional disk.
func hdbFake() *fakeAPI {
	f := quotaFake()
	info := quotasAPI + "projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/"
	f.set("GET", info+"HDB-TOTAL-IOPS-per-project-zone", map[string]any{"quotaId": "HDB-TOTAL-IOPS-per-project-zone",
		"dimensionsInfos": []any{
			map[string]any{"dimensions": map[string]any{"zone": "us-central1-b"}, "details": map[string]any{"value": "30000"}},
			map[string]any{"applicableLocations": []string{"us-central1-a", "us-central1-b", "us-east1-b"}, "details": map[string]any{"value": "6000000"}},
		}})
	f.set("GET", info+"HDB-TOTAL-THROUGHPUT-per-project-zone", map[string]any{"quotaId": "HDB-TOTAL-THROUGHPUT-per-project-zone",
		"dimensionsInfos": []any{
			map[string]any{"applicableLocations": []string{"us-central1-a", "us-central1-b"}, "details": map[string]any{"value": "-1"}},
		}})
	disk := func(zone, typ string, gb, iops, mbps int) map[string]any {
		return map[string]any{"type": computeAPI + "projects/p1/zones/" + zone + "/diskTypes/" + typ,
			"sizeGb": strconv.Itoa(gb), "provisionedIops": strconv.Itoa(iops), "provisionedThroughput": strconv.Itoa(mbps)}
	}
	f.set("GET", computeAPI+"projects/p1/aggregated/disks", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"disks": []any{
			disk("us-central1-a", "hyperdisk-balanced", 75, 3000, 140),
			disk("us-central1-a", "hyperdisk-balanced", 75, 3000, 140),
			disk("us-central1-a", "pd-balanced", 75, 0, 0),
		}},
		"zones/us-central1-b": map[string]any{"disks": []any{
			disk("us-central1-b", "hyperdisk-balanced", 75, 15000, 400),
			disk("us-central1-b", "hyperdisk-balanced", 75, 3000, 140),
			disk("us-central1-b", "hyperdisk-balanced", 75, 3000, 140),
			disk("us-central1-b", "hyperdisk-balanced", 75, 3000, 140),
		}},
		"regions/us-central1": map[string]any{"disks": []any{
			map[string]any{"type": computeAPI + "projects/p1/regions/us-central1/diskTypes/hyperdisk-balanced-high-availability", "sizeGb": "500"},
		}},
	}})
	return f
}

// TestRegionalSourceHyperdisk: the view reads HDB-TOTAL-GB per region
// and HDB-TOTAL-IOPS per zone with the Cloud Quotas API, and their usage
// from one disk list. A zone limit of -1 gives no line.
func TestRegionalSourceHyperdisk(t *testing.T) {
	f := hdbFake()
	ls, err := (&RegionalSource{API: f, Project: proj, Regions: []string{reg}}).Limits(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]quotaforecast.Limit{}
	for _, l := range ls {
		got[l.Region+"/"+l.Metric] = l
	}
	if l := got["us-central1/HDB_TOTAL_GB"]; l.Limit != 500 || l.Usage != 6*75 || !l.HasUsage {
		t.Errorf("HDB_TOTAL_GB %+v (all %+v)", l, ls)
	}
	if l := got["us-central1-b/HDB_TOTAL_IOPS"]; l.Limit != 30000 || l.Usage != 15000 || !l.HasUsage {
		t.Errorf("us-central1-b HDB_TOTAL_IOPS %+v", l)
	}
	if l := got["us-central1-a/HDB_TOTAL_IOPS"]; l.Limit != 6000000 || l.Usage != 0 || !l.HasUsage {
		t.Errorf("us-central1-a HDB_TOTAL_IOPS %+v", l)
	}
	if _, ok := got["us-east1-b/HDB_TOTAL_IOPS"]; ok {
		t.Error("a zone of a region that the install does not use")
	}
	for k := range got {
		if strings.HasSuffix(k, "/HDB_TOTAL_THROUGHPUT") {
			t.Errorf("a line for a limit of -1: %s", k)
		}
	}
	// The snapshot of the view is JSON: no line may have an infinite limit.
	if _, err := json.Marshal(ls); err != nil {
		t.Errorf("marshal: %v", err)
	}
	disks := 0
	for _, c := range f.calls {
		if strings.Contains(c, "/aggregated/disks") {
			disks++
			if !strings.Contains(c, "provisionedIops") {
				t.Errorf("the disk list has no field mask: %s", c)
			}
		}
	}
	if disks != 1 {
		t.Errorf("%d disk lists, want 1", disks)
	}
}

// TestHyperdiskUsageBaseline: a disk at or below the baseline counts only
// on HDB-TOTAL-GB. A disk above it in one value counts with both values,
// as in RequestNeeds.
func TestHyperdiskUsageBaseline(t *testing.T) {
	for _, c := range []struct{ iops, mbps, wantIOPS, wantMBps int }{
		{3000, 140, 0, 0},
		{2000, 100, 0, 0},
		{3450, 252, 3450, 252}, // the default performance of 75 GB
		{3000, 200, 3000, 200},
		{6000, 140, 6000, 140},
	} {
		f := quotaFake()
		f.set("GET", computeAPI+"projects/p1/aggregated/disks", map[string]any{"items": map[string]any{
			"zones/us-central1-a": map[string]any{"disks": []any{map[string]any{
				"type":   computeAPI + "projects/p1/zones/us-central1-a/diskTypes/hyperdisk-balanced",
				"sizeGb": "75", "provisionedIops": strconv.Itoa(c.iops), "provisionedThroughput": strconv.Itoa(c.mbps)}}},
		}})
		used, err := (&RegionalSource{API: f, Project: proj, Regions: []string{reg}}).hyperdiskUsage(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if used["us-central1/HDB_TOTAL_GB"] != 75 || used["us-central1-a/HDB_TOTAL_IOPS"] != float64(c.wantIOPS) ||
			used["us-central1-a/HDB_TOTAL_THROUGHPUT"] != float64(c.wantMBps) {
			t.Errorf("%d IOPS %d MiB/s: usage %v, want 75 GB, %d IOPS, %d MiB/s", c.iops, c.mbps, used, c.wantIOPS, c.wantMBps)
		}
	}
}

// TestRegionalSourceCallsPerRead counts the API calls of one read of the
// view with all quota lines (docs/quotas.md, "When the quota view reads
// the limits"): one regions.get for each region, four Cloud Quotas
// quotaInfos.get calls (the VM families and three Hyperdisk Balanced
// quotas), one aggregated instances list and one aggregated disks list
// (one page each up to 500 VMs or disks).
func TestRegionalSourceCallsPerRead(t *testing.T) {
	for _, regions := range [][]string{{reg}, {reg, "us-east1"}} {
		f := hdbFake()
		f.set("GET", computeAPI+"projects/p1/regions/us-east1", map[string]any{"quotas": []any{}})
		f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{}})
		if _, err := (&RegionalSource{API: f, Project: proj, Regions: regions}).Limits(context.Background()); err != nil {
			t.Fatal(err)
		}
		compute, quotas := 0, 0
		for _, c := range f.calls {
			switch {
			case strings.Contains(c, quotasAPI):
				quotas++
			case strings.Contains(c, computeAPI):
				compute++
			default:
				t.Errorf("a call to another API: %s", c)
			}
		}
		if quotas != 4 || compute != len(regions)+2 {
			t.Errorf("%d regions: %d Cloud Quotas calls, %d Compute Engine calls; want 4 and %d (%v)",
				len(regions), quotas, compute, len(regions)+2, f.calls)
		}
	}
}

// TestRegionalSourceHyperdiskUnreadable: without the Cloud Quotas API or
// the disk list, the view has no Hyperdisk lines (it skips no option),
// the other lines stay, and the source logs each error once.
func TestRegionalSourceHyperdiskUnreadable(t *testing.T) {
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	f := hdbFake()
	info := quotasAPI + "projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/"
	for _, id := range []string{"HDB-TOTAL-GB-per-project-region", "HDB-TOTAL-IOPS-per-project-zone", "HDB-TOTAL-THROUGHPUT-per-project-zone"} {
		f.set("GET", info+id, &HTTPError{Code: 403, Msg: "denied"})
	}
	src := &RegionalSource{API: f, Project: proj, Regions: []string{reg}, Log: log}
	for range 3 {
		ls, err := src.Limits(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(ls) == 0 {
			t.Fatal("no Compute lines")
		}
		for _, l := range ls {
			if strings.HasPrefix(l.Metric, "HDB_") {
				t.Errorf("a Hyperdisk line without the Cloud Quotas answer: %+v", l)
			}
		}
	}
	if n := strings.Count(logs.String(), "HDB-TOTAL-GB-per-project-region"); n != 1 {
		t.Errorf("%d log lines for HDB-TOTAL-GB, want 1:\n%s", n, logs.String())
	}
	for _, c := range f.calls {
		if strings.Contains(c, "/aggregated/disks") {
			t.Errorf("a disk list without a limit: %s", c)
		}
	}
	// The limits come back, but the disk list fails: no Hyperdisk lines.
	f = hdbFake()
	f.set("GET", computeAPI+"projects/p1/aggregated/disks", &HTTPError{Code: 403, Msg: "denied"})
	src.API = f
	ls, err := src.Limits(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ls {
		if strings.HasPrefix(l.Metric, "HDB_") {
			t.Errorf("a Hyperdisk line without usage: %+v", l)
		}
	}
	if !strings.Contains(logs.String(), "the disk list") {
		t.Errorf("no log line for the disk list:\n%s", logs.String())
	}
}

// TestRegionalSourceListNoEnd: a disk or instance list that does not end
// gives no partial sum. The view has no lines for the
// quotas of that list (it skips no option), the other lines stay, and the
// source logs the error once. The fake gives the same page with a page
// token each time: the source stops at the second page.
func TestRegionalSourceListNoEnd(t *testing.T) {
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	f := hdbFake()
	f.set("GET", quotasAPI+"projects/p1/locations/global/services/compute.googleapis.com/quotaInfos/CPUS-PER-VM-FAMILY-per-project-region",
		map[string]any{"quotaId": "CPUS-PER-VM-FAMILY-per-project-region", "dimensionsInfos": []any{
			map[string]any{"dimensions": map[string]any{"vm_family": "C4A"}, "applicableLocations": []string{"us-central1"}, "details": map[string]any{"value": "64"}},
		}})
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"nextPageToken": "more", "items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{
			map[string]any{"machineType": computeAPI + "projects/p1/zones/us-central1-a/machineTypes/c4a-standard-4", "status": "RUNNING"},
		}},
	}})
	disks := f.resp["GET "+computeAPI+"projects/p1/aggregated/disks"].(map[string]any)
	disks["nextPageToken"] = "more"
	src := &RegionalSource{API: f, Project: proj, Regions: []string{reg}, Log: log}
	for range 2 {
		ls, err := src.Limits(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(ls) == 0 {
			t.Fatal("no Compute lines")
		}
		for _, l := range ls {
			if strings.HasPrefix(l.Metric, "HDB_") || l.Metric == "C4A_CPUS" {
				t.Errorf("a line from a list that did not end: %+v", l)
			}
		}
	}
	lists := map[string]int{}
	for _, c := range f.calls {
		for _, k := range []string{"/aggregated/disks", "/aggregated/instances"} {
			if strings.Contains(c, k) {
				lists[k]++
			}
		}
	}
	for k, n := range lists {
		if n != 2*2 {
			t.Errorf("%d reads of %s, want 4", n, k)
		}
	}
	for _, what := range []string{"the disk list", "the instance list"} {
		if n := strings.Count(logs.String(), "cannot read "+what); n != 1 {
			t.Errorf("%d log lines for %s, want 1:\n%s", n, what, logs.String())
		}
	}
	if !strings.Contains(logs.String(), "the list is not complete: the API gave the token of page 2 again") {
		t.Errorf("the log does not name the repeated token:\n%s", logs.String())
	}
}

// TestRequestNeedsHyperdisk: a disk=fast Hyperdisk boot disk needs its
// IOPS and throughput in the zone; a sticky disk adds its size.
func TestRequestNeedsHyperdisk(t *testing.T) {
	r := provider.VMRequest{Region: "us-central1", Zone: "us-central1-a", MachineType: "c4d-standard-2", Family: "c4d", CPU: 2,
		DiskGB: 75, DiskType: "hyperdisk-balanced", DiskIOPS: 15000, DiskMBps: 400,
		Sticky: &provider.StickyDisk{SizeGB: 50, DiskType: "hyperdisk-balanced"}}
	got := needsOf(RequestNeeds(r, false))
	if n := got["HDB_TOTAL_GB"]; n.Amount != 125 || n.Zonal {
		t.Errorf("HDB_TOTAL_GB %+v", n)
	}
	if n := got["HDB_TOTAL_IOPS"]; n.Amount != 15000 || !n.Zonal {
		t.Errorf("HDB_TOTAL_IOPS %+v", n)
	}
	if n := got["HDB_TOTAL_THROUGHPUT"]; n.Amount != 400 || !n.Zonal {
		t.Errorf("HDB_TOTAL_THROUGHPUT %+v", n)
	}
	// The default performance: no zone need.
	r.DiskIOPS, r.DiskMBps, r.Sticky = 0, 0, nil
	got = needsOf(RequestNeeds(r, false))
	if _, ok := got["HDB_TOTAL_IOPS"]; ok || got["HDB_TOTAL_GB"].Amount != 75 {
		t.Errorf("needs %+v", got)
	}
	// disk_default_iops = 3000 and disk_default_mbps = 140: Google does not
	// count the baseline on the quotas.
	r.DiskIOPS, r.DiskMBps = 3000, 140
	got = needsOf(RequestNeeds(r, false))
	if _, ok := got["HDB_TOTAL_IOPS"]; ok {
		t.Errorf("baseline: IOPS need %+v", got)
	}
	if _, ok := got["HDB_TOTAL_THROUGHPUT"]; ok {
		t.Errorf("baseline: throughput need %+v", got)
	}
	// The quota table of the doctor has the same rule.
	for _, c := range []struct{ iops, mbps, want int }{{0, 0, 0}, {3000, 140, 0}, {3000, 200, 2}, {6000, 300, 2}} {
		n := 0
		for _, u := range uses(provider.Candidate{Family: "c4d", CPU: 2, DiskType: "hyperdisk-balanced", DiskIOPS: c.iops, DiskMBps: c.mbps},
			labels.Spec{DiskGB: 75}, "us-central1", false, false, true) {
			if strings.HasPrefix(u.Key.ID, hdbIOPS) || strings.HasPrefix(u.Key.ID, hdbThroughput) {
				n++
			}
		}
		if n != c.want {
			t.Errorf("%d IOPS %d MiB/s: %d performance quotas, want %d", c.iops, c.mbps, n, c.want)
		}
	}
	// A pd-balanced sticky disk on a pd-balanced boot disk.
	r = provider.VMRequest{Region: "us-central1", MachineType: "c3d-standard-4", Family: "c3d", CPU: 4, DiskGB: 75, DiskType: "pd-balanced",
		Sticky: &provider.StickyDisk{SizeGB: 100}}
	if n := needsOf(RequestNeeds(r, false))["SSD_TOTAL_GB"]; n.Amount != 175 {
		t.Errorf("SSD_TOTAL_GB %+v", n)
	}
}

func TestKeyForMetricHyperdisk(t *testing.T) {
	if k := KeyForMetric("us-central1-b", "HDB_TOTAL_IOPS"); k.ID != "HDB-TOTAL-IOPS-per-project-zone" || k.DimName != "zone" || k.DimValue != "us-central1-b" {
		t.Errorf("zone key %+v", k)
	}
	cmd := BurstRequest(quotawire.Hint{Region: "us-central1-b", Metric: "HDB_TOTAL_IOPS", Limit: 30000, PerVM: 15000, Ask: 45000}).Command(proj, "")
	if !strings.Contains(cmd, "--quota-id=HDB-TOTAL-IOPS-per-project-zone --preferred-value=45000 --dimensions=zone=us-central1-b") {
		t.Errorf("command %s", cmd)
	}
	if k := KeyForMetric("us-central1", "HDB_TOTAL_GB"); k.ID != "HDB-TOTAL-GB-per-project-region" || k.Region != "us-central1" {
		t.Errorf("region key %+v", k)
	}
}

func TestBurstRequest(t *testing.T) {
	h := quotawire.Hint{Region: "us-central1", Metric: "C4D_CPUS", Limit: 24, PerVM: 4, Fits: 6, Ask: 60, Count: 9}
	q := BurstRequest(h)
	if q.Key.ID != "CPUS-PER-VM-FAMILY-per-project-region" || q.Key.DimValue != "C4D" || q.Value != 60 || q.Current != 24 {
		t.Errorf("request %+v", q)
	}
	cmd := q.Command(proj, "")
	if !strings.Contains(cmd, "--quota-id=CPUS-PER-VM-FAMILY-per-project-region --preferred-value=60 --dimensions=region=us-central1,vm_family=C4D") {
		t.Errorf("command %s", cmd)
	}
	q = BurstRequest(quotawire.Hint{Region: "us-east1", Metric: "N2D_CPUS", Limit: 16, PerVM: 4, Ask: 32})
	if q.Key.ID != "N2D-CPUS-per-project-region" || q.Key.Region != "us-east1" {
		t.Errorf("n2d request %+v", q)
	}
}

func TestQuotaHeadroomCheckBursts(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	snap := quotaforecast.Snapshot{Read: now.Add(-20 * time.Minute), Threshold: 0.8, Window: "168h0m0s", Lines: []quotaforecast.Line{
		{Region: reg, Metric: "INSTANCES", Limit: 100, Peak: 10, Forecast: 10, Headroom: 0.9},
	}}
	b, _ := json.Marshal(snap)
	f.set("GET", stateURL(quotaforecast.StateKey("production")), string(b))
	names := map[string]quotawire.SkipName{}
	for _, n := range []string{"jobvm-1", "jobvm-2", "jobvm-3"} {
		names[n] = quotawire.SkipName{Need: 4, At: now.Add(-time.Hour / 2)}
	}
	view := quotawire.Snapshot{Read: now.Add(-time.Minute), Limits: []quotaforecast.Limit{{Region: reg, Metric: "C4D_CPUS", Limit: 24}}, Skips: map[string]*quotawire.Skip{reg + "/C4D_CPUS": {
		Region: reg, Metric: "C4D_CPUS", Limit: 24, PerVM: 4, Count: 5, First: now.Add(-time.Hour), Last: now.Add(-time.Hour / 2), Names: names}}}
	b, _ = json.Marshal(view)
	f.set("GET", stateURL(quotawire.StateKey("production")), string(b))
	r := runCheck(t, c, "gcp.quota-headroom")
	want(t, r, provider.Warn, "your C4D quota in us-central1 (24 vCPU) limits bursts to 6 VMs of 4 vCPU; request 36")
	want(t, r, provider.Warn, "--preferred-value=36")
}
