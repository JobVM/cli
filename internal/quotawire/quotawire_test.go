// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quotawire

import (
	"encoding/json"
	"testing"
	"time"
)

// The launcher writes the snapshot and the CLI doctor reads it. The key
// and the JSON names are the stored form, so they must not change.
func TestSnapshotJSONNames(t *testing.T) {
	if k := StateKey("production"); k != "quota/production/view" {
		t.Errorf("key %q", k)
	}
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	s := Snapshot{Read: at, Skips: map[string]*Skip{SkipKey("us-central1", "C4D_CPUS"): {Region: "us-central1", Metric: "C4D_CPUS",
		Limit: 24, PerVM: 4, Count: 3, First: at, Last: at, Names: map[string]SkipName{"vm-1": {Need: 4, At: at}}}}}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"read":"2026-11-27T10:00:00Z","skips":{"us-central1/C4D_CPUS":{"region":"us-central1","metric":"C4D_CPUS",` +
		`"limit":24,"per_vm":4,"count":3,"first":"2026-11-27T10:00:00Z","last":"2026-11-27T10:00:00Z",` +
		`"names":{"vm-1":{"need":4,"at":"2026-11-27T10:00:00Z"}}}}}`
	if string(b) != want {
		t.Errorf("JSON\n got %s\nwant %s", b, want)
	}
	hs := Hints(s, at.Add(time.Minute))
	if len(hs) != 1 || hs[0].Fits != 6 || hs[0].Ask != 28 || hs[0].Name() != "C4D" || hs[0].Unit() != "vCPU" {
		t.Errorf("hints %+v", hs)
	}
}

func TestNum(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0, "0"},
		{24, "24"},
		{24.04, "24"},
		{24.5, "24.5"},
		{0.16, "0.2"},
		{15000, "15000"},
	}
	for _, tc := range cases {
		if got := Num(tc.in); got != tc.want {
			t.Errorf("Num(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestHintNameUnitAndText(t *testing.T) {
	cases := []struct {
		metric   string
		region   string
		limit    float64
		perVM    float64
		fits     int
		ask      float64
		count    int
		wantName string
		wantUnit string
		wantText string
	}{
		{
			metric: "C4D_CPUS", region: "us-central1", limit: 24, perVM: 4, fits: 6, ask: 28, count: 3,
			wantName: "C4D", wantUnit: "vCPU",
			wantText: "your C4D quota in us-central1 (24 vCPU) limits bursts to 6 VMs of 4 vCPU; request 28 (3 launch options skipped in the last 24 h)",
		},
		{
			metric: "PREEMPTIBLE_CPUS", region: "us-east1", limit: 16, perVM: 8, fits: 2, ask: 24, count: 5,
			wantName: "PREEMPTIBLE_CPUS", wantUnit: "vCPU",
			wantText: "your PREEMPTIBLE_CPUS quota in us-east1 (16 vCPU) limits bursts to 2 VMs of 8 vCPU; request 24 (5 launch options skipped in the last 24 h)",
		},
		{
			metric: "CPUS", region: "us-central1", limit: 32, perVM: 4, fits: 8, ask: 36, count: 1,
			wantName: "CPUS", wantUnit: "vCPU",
			wantText: "your CPUS quota in us-central1 (32 vCPU) limits bursts to 8 VMs of 4 vCPU; request 36 (1 launch options skipped in the last 24 h)",
		},
		{
			metric: "_CPUS", region: "us-central1", limit: 8, perVM: 4, fits: 2, ask: 12, count: 1,
			wantName: "_CPUS", wantUnit: "vCPU",
			wantText: "your _CPUS quota in us-central1 (8 vCPU) limits bursts to 2 VMs of 4 vCPU; request 12 (1 launch options skipped in the last 24 h)",
		},
		{
			metric: "HDB_TOTAL_GB", region: "us-central1", limit: 500, perVM: 75, fits: 6, ask: 600, count: 4,
			wantName: "HDB_TOTAL_GB", wantUnit: "GB",
			wantText: "your HDB_TOTAL_GB quota in us-central1 (500 GB) limits bursts to 6 VMs of 75 GB; request 600 (4 launch options skipped in the last 24 h)",
		},
		{
			metric: "IN_USE_ADDRESSES", region: "us-central1", limit: 8, perVM: 1, fits: 8, ask: 10, count: 2,
			wantName: "IN_USE_ADDRESSES", wantUnit: "addresses",
			wantText: "your IN_USE_ADDRESSES quota in us-central1 (8 addresses) limits bursts to 8 VMs of 1 addresses; request 10 (2 launch options skipped in the last 24 h)",
		},
		{
			metric: "HDB_TOTAL_IOPS", region: "us-central1-a", limit: 30000, perVM: 15000, fits: 2, ask: 45000, count: 2,
			wantName: "HDB_TOTAL_IOPS", wantUnit: "IOPS",
			wantText: "your HDB_TOTAL_IOPS quota in us-central1-a (30000 IOPS) limits bursts to 2 VMs of 15000 IOPS; request 45000 (2 launch options skipped in the last 24 h)",
		},
		{
			metric: "HDB_TOTAL_THROUGHPUT", region: "us-central1-a", limit: 800, perVM: 400, fits: 2, ask: 1200, count: 2,
			wantName: "HDB_TOTAL_THROUGHPUT", wantUnit: "MiB/s",
			wantText: "your HDB_TOTAL_THROUGHPUT quota in us-central1-a (800 MiB/s) limits bursts to 2 VMs of 400 MiB/s; request 1200 (2 launch options skipped in the last 24 h)",
		},
		{
			metric: "INSTANCES", region: "us-central1", limit: 10, perVM: 1, fits: 10, ask: 12, count: 7,
			wantName: "INSTANCES", wantUnit: "",
			wantText: "your INSTANCES quota in us-central1 (10) limits bursts to 10 VMs of 1; request 12 (7 launch options skipped in the last 24 h)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.metric, func(t *testing.T) {
			h := Hint{Region: tc.region, Metric: tc.metric, Limit: tc.limit, PerVM: tc.perVM, Fits: tc.fits, Ask: tc.ask, Count: tc.count}
			if got := h.Name(); got != tc.wantName {
				t.Errorf("Name() = %q, want %q", got, tc.wantName)
			}
			if got := h.Unit(); got != tc.wantUnit {
				t.Errorf("Unit() = %q, want %q", got, tc.wantUnit)
			}
			if got := h.Text(); got != tc.wantText {
				t.Errorf("Text()\n got %q\nwant %q", got, tc.wantText)
			}
		})
	}
}

func TestHintsFilteringBurstAndOrder(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s := Snapshot{
		Skips: map[string]*Skip{
			// Expired: older than SkipWindow (24h + 1s).
			SkipKey("us-central1", "OLD_CPUS"): {
				Region: "us-central1", Metric: "OLD_CPUS", Limit: 16, PerVM: 4, Count: 99,
				Last: now.Add(-SkipWindow - time.Second),
			},
			// Invalid PerVM <= 0: skipped.
			SkipKey("us-central1", "ZERO_CPUS"): {
				Region: "us-central1", Metric: "ZERO_CPUS", Limit: 16, PerVM: 0, Count: 50,
				Last: now,
			},
			// Exactly on SkipWindow boundary; Names all older than BurstWindow so wait falls back to PerVM (4).
			// Limit 25, PerVM 4 -> Fits 6, Ask = Ceil((25+4)/4)*4 = 32.
			SkipKey("us-west1", "N4_CPUS"): {
				Region: "us-west1", Metric: "N4_CPUS", Limit: 25, PerVM: 4, Count: 5,
				Last: now.Add(-SkipWindow),
				Names: map[string]SkipName{
					"stale-vm": {Need: 16, At: now.Add(-SkipWindow - BurstWindow - time.Second)},
				},
			},
			// Same Count (5) as us-west1/N4_CPUS, earlier SkipKey alphabetically -> comes before us-west1/N4_CPUS.
			// Two VMs within BurstWindow (need 4 + 8 = 12) and one outside BurstWindow (ignored).
			// Limit 24, PerVM 4 -> Fits 6, Ask = Ceil((24+12)/4)*4 = 36.
			SkipKey("us-east1", "C4D_CPUS"): {
				Region: "us-east1", Metric: "C4D_CPUS", Limit: 24, PerVM: 4, Count: 5,
				Last: now,
				Names: map[string]SkipName{
					"vm-a": {Need: 4, At: now.Add(-10 * time.Minute)},
					"vm-b": {Need: 8, At: now.Add(-BurstWindow)},
					"vm-c": {Need: 16, At: now.Add(-BurstWindow - time.Second)},
				},
			},
			// Highest Count (9) -> comes first; nil Names falls back to PerVM (75).
			// Limit 500, PerVM 75 -> Fits 6, Ask = Ceil((500+75)/75)*75 = 8*75 = 600.
			SkipKey("us-central1", "HDB_TOTAL_GB"): {
				Region: "us-central1", Metric: "HDB_TOTAL_GB", Limit: 500, PerVM: 75, Count: 9,
				Last: now.Add(-time.Hour),
			},
		},
	}

	got := Hints(s, now)
	want := []struct {
		region string
		metric string
		fits   int
		ask    float64
		count  int
	}{
		{"us-central1", "HDB_TOTAL_GB", 6, 600, 9},
		{"us-east1", "C4D_CPUS", 6, 36, 5},
		{"us-west1", "N4_CPUS", 6, 32, 5},
	}
	if len(got) != len(want) {
		t.Fatalf("len(Hints) = %d, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		h := got[i]
		if h.Region != w.region || h.Metric != w.metric || h.Fits != w.fits || h.Ask != w.ask || h.Count != w.count {
			t.Errorf("Hints[%d] = %+v, want %+v", i, h, w)
		}
	}
}
