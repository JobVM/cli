// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import "testing"

func TestParseGuestUsage(t *testing.T) {
	g := ParseGuest(map[string]string{AttrUsage: "cpu_p50=120 cpu_p95=410 cpu_max=980 mem_p95_mb=3000 mem_max_mb=3500 mem_total_mb=16008 vcpus=4 n=120 interval_s=5"})
	u := g.Usage
	if u.CPUP95 != 410 || u.MemMaxMB != 3500 || u.VCPUs != 4 || u.Samples != 120 || u.IntervalS != 5 {
		t.Fatalf("usage %+v", u)
	}
	for _, bad := range []string{
		"cpu_p50=120 cpu_p95=410 cpu_max=980 mem_p95_mb=3000 mem_max_mb=3500 mem_total_mb=16008 vcpus=4",      // no n
		"cpu_p50=120 cpu_p95=1410 cpu_max=980 mem_p95_mb=3000 mem_max_mb=3500 mem_total_mb=16008 vcpus=4 n=1", // permille
		"cpu_p50=120 cpu_p95=410 cpu_max=980 mem_p95_mb=3000 mem_max_mb=19000 mem_total_mb=16008 vcpus=4 n=1", // max > total
		"cpu_p50=500 cpu_p95=410 cpu_max=980 mem_p95_mb=3000 mem_max_mb=3500 mem_total_mb=16008 vcpus=4 n=1",  // p50 > p95
		"cpu_p50=120 cpu_p95=410 cpu_max=980 mem_p95_mb=3000 mem_max_mb=3500 mem_total_mb=16008 vcpus=0 n=1",  // vcpus
	} {
		if u := ParseGuest(map[string]string{AttrUsage: bad}).Usage; u.Samples != 0 {
			t.Errorf("%q accepted: %+v", bad, u)
		}
	}
	if u.Shares {
		t.Errorf("shares from an older agent: %+v", u)
	}
	// A newer agent: the CPU shares and the swap totals.
	base := "cpu_p50=120 cpu_p95=410 cpu_max=980 mem_p95_mb=3000 mem_max_mb=3500 mem_total_mb=16008 vcpus=4 n=120 interval_s=5 "
	u = ParseGuest(map[string]string{AttrUsage: base + "cpu_avg=150 iowait_avg=300 steal_avg=20 idle_avg=550 swap_in_mb=12 swap_out_mb=80 iowait_p95=610 steal_p95=40"}).Usage
	if !u.Shares || u.IOWaitAvg != 300 || u.IOWaitP95 != 610 || u.StealAvg != 20 || u.StealP95 != 40 || u.IdleAvg != 550 || u.SwapInMB != 12 || u.SwapOutMB != 80 || u.CPUAvg != 150 {
		t.Errorf("shares %+v", u)
	}
	for _, bad := range []string{
		"cpu_avg=150 iowait_avg=300 steal_avg=20 idle_avg=550 swap_in_mb=12 swap_out_mb=80 iowait_p95=610",               // no steal_p95
		"cpu_avg=150 iowait_avg=700 steal_avg=20 idle_avg=150 swap_in_mb=12 swap_out_mb=80 iowait_p95=610 steal_p95=40",  // avg > p95
		"cpu_avg=600 iowait_avg=500 steal_avg=20 idle_avg=0 swap_in_mb=12 swap_out_mb=80 iowait_p95=610 steal_p95=40",    // sum > 1000
		"cpu_avg=150 iowait_avg=300 steal_avg=20 idle_avg=550 swap_in_mb=-1 swap_out_mb=80 iowait_p95=610 steal_p95=40",  // negative
		"cpu_avg=150 iowait_avg=300 steal_avg=20 idle_avg=550 swap_in_mb=12 swap_out_mb=80 iowait_p95=1610 steal_p95=40", // permille
	} {
		u := ParseGuest(map[string]string{AttrUsage: base + bad}).Usage
		if u.Shares || u.Samples != 120 {
			t.Errorf("%q: %+v", bad, u)
		}
	}
	if u := ParseGuest(nil).Usage; u.Samples != 0 {
		t.Errorf("nil: %+v", u)
	}
}
