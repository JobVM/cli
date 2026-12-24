// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

import (
	"slices"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/span30"
)

func withHealth(r events.Record, kv map[string]float64) events.Record {
	for k, v := range kv {
		r.Details[k] = v
	}
	return r
}

func codes(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Code)
	}
	return out
}

func TestFindings(t *testing.T) {
	var rs []events.Record
	// 10 jobs that fit cpu=4 by CPU and memory, but with memory pressure,
	// slow disk I/O, slow DNS and TCP retransmits.
	for i := range 10 {
		rs = append(rs, withHealth(rec("acme/web", "build", "n2d-standard-8", 8, 32768, 150, 5120, 3_600_000, false),
			map[string]float64{"psi_mem_full_p95": 8, "psi_io_full_p95": 2, "disk_await_p95_ms": float64(30 + i),
				"psi_cpu_some_p95": 5, "dns_p95_ms": 180, "dns_fail_pct": 0, "dns_lookups": 100,
				"tcp_connect_p95_ms": 20, "tcp_fail_pct": 0, "tcp_retrans_pct": 4, "tcp_connections": 50}))
	}
	rep := Analyze(rs, span30.Last(until, 14*24*time.Hour), fakePrices)
	s := rep.Suggestions[0]
	got := codes(s.Findings)
	for _, want := range []string{FindMemoryPressure, FindIOWait, FindDNSSlow, FindTCPRetransmits} {
		if !slices.Contains(got, want) {
			t.Errorf("no finding %s in %v", want, got)
		}
	}
	for _, not := range []string{FindCPUPressure, FindDNSFailures, FindTCPConnectSlow, FindTCPFailures} {
		if slices.Contains(got, not) {
			t.Errorf("finding %s in %v", not, got)
		}
	}
	// Memory pressure blocks a smaller shape.
	if s.SuggestCPU != 0 || !slices.Contains(s.Notes, "pressure") {
		t.Errorf("suggestion with pressure: %+v", s)
	}
	for _, f := range s.Findings {
		if f.Advice == "" || f.Limit <= 0 {
			t.Errorf("finding without advice or limit: %+v", f)
		}
	}
	if rep.HealthJobs != 10 {
		t.Errorf("health jobs %d", rep.HealthJobs)
	}
}

func TestNoFindingsWithoutHealth(t *testing.T) {
	var rs []events.Record
	for range 10 {
		rs = append(rs, rec("acme/web", "build", "n2d-standard-8", 8, 32768, 150, 5120, 3_600_000, false))
	}
	s := Analyze(rs, span30.Last(until, 14*24*time.Hour), fakePrices).Suggestions[0]
	if len(s.Findings) != 0 || s.SuggestCPU != 2 {
		t.Fatalf("%+v", s)
	}
	// A few lookups do not make a DNS failure finding.
	rs = rs[:0]
	for range 10 {
		rs = append(rs, withHealth(rec("acme/web", "build", "n2d-standard-8", 8, 32768, 150, 5120, 3_600_000, false),
			map[string]float64{"dns_fail_pct": 50, "dns_lookups": 2}))
	}
	s = Analyze(rs, span30.Last(until, 14*24*time.Hour), fakePrices).Suggestions[0]
	if len(s.Findings) != 0 {
		t.Fatalf("findings %+v", s.Findings)
	}
}
