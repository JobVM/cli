// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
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
	rep := Analyze(rs, 14*24*time.Hour, fakePrices)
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
	rep := Analyze(rs, 7*24*time.Hour, fakePrices)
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
	s := Analyze(rs, 24*time.Hour, fakePrices).Suggestions[0]
	if s.SuggestType != "c3d-standard-4" {
		t.Fatalf("suggestion %+v", s)
	}
	// A custom type has no predefined smaller type.
	rs = nil
	for range 5 {
		rs = append(rs, rec("acme/web", "build", "n2d-custom-8-16384", 8, 16384, 50, 1024, 3_600_000, true))
	}
	s = Analyze(rs, 24*time.Hour, fakePrices).Suggestions[0]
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
