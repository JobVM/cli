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
	if u := ParseGuest(nil).Usage; u.Samples != 0 {
		t.Errorf("nil: %+v", u)
	}
}
