// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

import (
	"github.com/jobvm/cli/internal/compact"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/span30"
)

// fakePrices: 0.01 USD per vCPU-hour on demand, 0.004 spot. c3d has no
// 2-vCPU type.
func fakePrices(region, mt string) (float64, float64) {
	if region != "us-central1" || mt == "c3d-standard-2" {
		return 0, 0
	}
	m := predefined.FindStringSubmatch(mt)
	if m == nil {
		return 0, 0
	}
	var n float64
	for _, c := range m[2] {
		n = n*10 + float64(c-'0')
	}
	return 0.01 * n, 0.004 * n
}

var until = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

func rec(repo, job, mt string, vcpus int, memMB, cpuPM, memMaxMB, jobMS int64, spot bool) events.Record {
	s := "false"
	if spot {
		s = "true"
	}
	return events.Record{Event: "job.usage", Reason: "sampled", Repo: repo, Workflow: "ci", JobName: job,
		Machine: mt, Zone: "us-central1-a", Spot: s,
		Details: map[string]any{"vcpus": float64(vcpus), "mem_total_mb": float64(memMB),
			"cpu_p95_pm": float64(cpuPM), "mem_max_mb": float64(memMaxMB), "job_ms": float64(jobMS), "req_cpu": float64(vcpus)}}
}

func TestAnalyzeSuggestsSmallerShape(t *testing.T) {
	var rs []events.Record
	// 10 jobs of 1 h on n2d-standard-8 (32 GiB); p95 CPU 20 % (1.6
	// vCPUs), peak memory 5 GiB. cpu=4 fits: 1.6 <= 0.7*4, 5 <= 0.8*16.
	// cpu=2 does not: 1.6 > 1.4.
	for i := range 10 {
		rs = append(rs, rec("acme/web", "build", "n2d-standard-8", 8, 32768, 150+int64(i)*5, 5120, 3_600_000, false))
	}
	rep := Analyze(rs, span30.Last(until, 14*24*time.Hour), fakePrices)
	if rep.Jobs != 10 || rep.Groups != 1 || len(rep.Suggestions) != 1 {
		t.Fatalf("report %+v", rep)
	}
	s := rep.Suggestions[0]
	if s.SuggestCPU != 4 || s.SuggestType != "n2d-standard-4" || s.Change() != "cpu=8 → cpu=4" {
		t.Fatalf("suggestion %+v", s)
	}
	// p95 of 150..195 permille is 195 -> 1.56 vCPUs.
	if s.CoresP95 != 1.56 {
		t.Errorf("cores p95 %v", s.CoresP95)
	}
	// 10 h in 14 days -> 30/14 scale. Now: 0.08 USD/h; new 0.04 USD/h.
	wantNow := 0.08 * 10 * 30 / 14
	wantSave := 0.04 * 10 * 30 / 14
	if math.Abs(s.USDMonth-wantNow) > 0.01 || math.Abs(s.SaveUSDMonth-wantSave) > 0.01 || rep.SaveUSDMonth != s.SaveUSDMonth {
		t.Errorf("cost %v save %v, want %v %v", s.USDMonth, s.SaveUSDMonth, wantNow, wantSave)
	}
}

func TestAnalyzeKeepsBusyAndFewJobs(t *testing.T) {
	var rs []events.Record
	for range 6 { // CPU-bound: 95 % of 4 vCPUs
		rs = append(rs, rec("acme/web", "test", "n2d-standard-4", 4, 16384, 950, 4096, 600_000, true))
	}
	for range 3 { // idle, but too few jobs
		rs = append(rs, rec("acme/web", "lint", "n2d-standard-8", 8, 32768, 50, 1024, 60_000, true))
	}
	for range 5 { // memory full: no smaller shape
		rs = append(rs, rec("acme/api", "e2e", "n2d-standard-8", 8, 32768, 100, 31000, 60_000, false))
	}
	rep := Analyze(rs, span30.Last(until, 7*24*time.Hour), fakePrices)
	if len(rep.Suggestions) != 3 || rep.SaveUSDMonth != 0 {
		t.Fatalf("report %+v", rep)
	}
	notes := map[string][]string{}
	for _, s := range rep.Suggestions {
		if s.SuggestCPU != 0 {
			t.Errorf("%s: suggestion %d", s.JobName, s.SuggestCPU)
		}
		notes[s.JobName] = s.Notes
	}
	if !slices.Contains(notes["test"], "cpu_bound") || !slices.Contains(notes["lint"], "few_jobs") || !slices.Contains(notes["e2e"], "memory_full") {
		t.Errorf("notes %v", notes)
	}
}

func TestAnalyzeSkipsMissingType(t *testing.T) {
	var rs []events.Record
	for range 5 { // c3d-standard-2 has no price: suggest c3d-standard-4
		rs = append(rs, rec("acme/web", "build", "c3d-standard-8", 8, 32768, 50, 1024, 3_600_000, true))
	}
	s := Analyze(rs, span30.Last(until, 24*time.Hour), fakePrices).Suggestions[0]
	if s.SuggestType != "c3d-standard-4" {
		t.Fatalf("suggestion %+v", s)
	}
	// A custom type has no predefined smaller type.
	rs = nil
	for range 5 {
		rs = append(rs, rec("acme/web", "build", "n2d-custom-8-16384", 8, 16384, 50, 1024, 3_600_000, true))
	}
	s = Analyze(rs, span30.Last(until, 24*time.Hour), fakePrices).Suggestions[0]
	if s.SuggestCPU != 0 || !slices.Contains(s.Notes, "no_smaller_type") || !slices.Contains(s.Notes, "no_price") {
		t.Fatalf("custom %+v", s)
	}
}

func TestFromRecordRejects(t *testing.T) {
	good := rec("a/b", "j", "n2d-standard-2", 2, 8192, 100, 100, 1000, false)
	if _, ok := FromRecord(good); !ok {
		t.Fatal("good record rejected")
	}
	short := good
	short.Reason = "short"
	bad := rec("a/b", "j", "n2d-standard-2", 0, 8192, 100, 100, 1000, false)
	over := rec("a/b", "j", "n2d-standard-2", 2, 8192, 1001, 100, 1000, false)
	other := good
	other.Event = "job.timeline"
	for i, r := range []events.Record{short, bad, over, other} {
		if _, ok := FromRecord(r); ok {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestQuantile(t *testing.T) {
	if Quantile(nil, 0.95) != 0 {
		t.Fatal("empty")
	}
	v := []float64{5, 1, 4, 2, 3}
	if Quantile(v, 0.5) != 3 || Quantile(v, 0.95) != 5 || Quantile(v, 0) != 1 {
		t.Fatal("quantile")
	}
	if v[0] != 5 {
		t.Fatal("input changed")
	}
}

// TestSpanOfTheRead: 1,000 jobs in a day, and a read that stops at 5,000
// events: the values use the 5 days of the read, not the 14 days of the
// period.
func TestSpanOfTheRead(t *testing.T) {
	var rs []events.Record
	for i := range 14_000 {
		r := rec("acme/web", "build", "n2d-standard-8", 8, 32768, 150, 5120, 3_600_000, false)
		r.Time = until.Add(-time.Duration(i+1) * 24 * time.Hour / 1000)
		rs = append(rs, r)
	}
	w := span30.Last(until, 14*24*time.Hour)
	all := Analyze(rs, w, fakePrices)
	part := Analyze(rs[:5000], w.Limit(5000, 5000, func(i int) time.Time { return rs[i].Time }), fakePrices)
	if all.SaveUSDMonth != 1800 || math.Abs(part.SaveUSDMonth-1800) > 1 || part.DataDays != 5 || part.Note == "" {
		t.Errorf("all %v USD; part %v USD from %v days, note %q; want 1800 USD from 5 days", all.SaveUSDMonth, part.SaveUSDMonth, part.DataDays, part.Note)
	}
}

// TestNoPrice: a saving with no known price is "not measured", and a saving
// with a price for only some jobs is "at least". Neither is 0.
func TestNoPrice(t *testing.T) {
	// The present type has no price; the smaller type has one.
	none := func(region, mt string) (float64, float64) {
		if mt == "n2d-standard-8" {
			return 0, 0
		}
		return fakePrices(region, mt)
	}
	var rs []events.Record
	for range 10 {
		rs = append(rs, rec("acme/web", "build", "n2d-standard-8", 8, 32768, 150, 5120, 3_600_000, false))
	}
	span := span30.Last(until, 14*24*time.Hour)
	rep := Analyze(rs, span, none)
	s := rep.Suggestions[0]
	if s.SuggestCPU == 0 || !s.NotMeasured() || s.AtLeast() || s.SaveText() != "not measured" || s.CostText() != "-" || !rep.NotMeasured() || rep.AtLeast() {
		t.Errorf("no price: %+v", rep)
	}
	for i := range 5 { // no price in this region
		rs[5+i].Zone = "europe-west1-b"
	}
	rep = Analyze(rs, span, fakePrices)
	s = rep.Suggestions[0]
	// cpu=2 saves 0.06 USD/h in the 5 h with a price: 0.30 x 30/14.
	if s.NotMeasured() || !s.AtLeast() || s.SaveText() != "at least 0.64" || rep.NotMeasured() || !rep.AtLeast() {
		t.Errorf("a price for 5 of 10 jobs: %q %+v", s.SaveText(), rep)
	}
	if rep = (Report{}); rep.NotMeasured() || rep.AtLeast() {
		t.Error("no suggestion: not measured")
	}
}

// A group gets a smaller shape exactly when both uses are at or below the
// limits of SmallerFit: the console draws these limits.
func TestSmallerFit(t *testing.T) {
	for _, vcpus := range []int{2, 3, 4, 6, 8, 16, 48, 96} {
		cpu, mem, ok := SmallerFit(vcpus)
		if ok != (vcpus > MinCPU) {
			t.Fatalf("%d: %v", vcpus, ok)
		}
		if !ok {
			continue
		}
		for _, d := range []struct {
			cpu, mem float64
			want     bool
		}{{-2, -2, true}, {2, -2, false}, {-2, 2, false}} {
			var js []Job
			for range MinJobs {
				js = append(js, Job{MachineType: "n2d-standard-8", Zone: "us-central1-a", VCPUs: vcpus, MemTotalMB: int64(vcpus) * 4096,
					CPUP95PM: int64(10 * (cpu + d.cpu)), MemMaxMB: int64(float64(vcpus) * 40.96 * (mem + d.mem)), JobMS: 1000})
			}
			s := suggest(compact.Of(js...), memUse{max: float64(js[0].MemMaxMB)}, 1, func(string, string) (float64, float64) { return 0, 0 })
			if s.CPUP95Pct <= cpu != (d.cpu < 0) || s.MemP95Pct <= mem != (d.mem < 0) {
				t.Errorf("%d: use %v %v, limits %v %v", vcpus, s.CPUP95Pct, s.MemP95Pct, cpu, mem)
			}
			if fits(s.CoresP95, func(mb float64) bool { return s.MemP95GB*1024 <= TargetMem*mb }, float64(vcpus)*4096, vcpus) > 0 != d.want {
				t.Errorf("%d vCPUs, %+v: fits is not %v", vcpus, d, d.want)
			}
		}
	}
}
