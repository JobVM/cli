// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import "strings"

// evidenceWords are the evidence names that need other words than their own.
var evidenceWords = map[string]string{
	"alloc_failed": "failed port requests", "at_limit_pct": "jobs at the limit", "base_mad_s": "usual difference before", "bytes_pct_p50": "disk throughput used, median",
	"calls_p50": "calls in one job, median", "cfe_pct": "carbon-free energy", "best_cfe_pct": "carbon-free energy, best region", "cg_anon_p95_mb": "memory of the job without files, 95 % of jobs",
	"cg_oom_kills": "processes stopped for memory", "cg_peak_max_mb": "highest memory of the job", "cg_peak_p95_mb": "highest memory of the job, 95 % of jobs",
	"co2e_g_30d": "CO2 estimate, 30 days", "best_co2e_g_30d": "CO2 estimate in the best region, 30 days", "dead_bytes_p50": "restored files that no job reads, median",
	"dead_share_p50": "part of the cache that no job reads, median", "disk_await_p95_ms": "wait for the disk, 95 % of jobs", "dropped_conflict": "dropped: port conflict",
	"dropped_no_ports": "dropped: no free port", "expected_cut_pct": "expected reduction", "google_rate_30d_pct": "spot stops of Google, 30 days",
	"best_zone_rate_30d_pct": "spot stops in the best zone, 30 days", "grid_g_kwh": "CO2 of the electricity", "best_grid_g_kwh": "CO2 of the electricity, best region",
	"job_keys": "different jobs", "keys_saved": "different keys", "miss_cost_s": "time that a cache miss costs", "ops_pct_p50": "disk operations used, median",
	"psi_io_full_p95": "time that all work waits for the disk, 95 % of jobs", "scope_jobs": "jobs that JobVM looked at", "unit_ms_p50": "time of the build step, median",
	"unit_share_p50": "part of the build time, median", "vulns": "known vulnerabilities", "vms": "VMs", "vcpus": "vCPUs", "suggest_vcpus": "suggested vCPUs",
	"cpu_p95_vcpus": "vCPUs in use, 95 % of jobs", "usd_30d": "cost, 30 days", "windows": "periods", "windows_with_drops": "periods with drops",
	"unpinned_refs": "actions without a commit SHA", "unpinned_refs_third_party": "of these, from other owners", "jobs_unpinned": "jobs with such an action",
	"on_demand_extra_usd_30d": "extra cost of standard VMs, 30 days", "job_s_p50": "job time, median", "vm_s_p50": "VM time, median", "job_min": "job time", "test_min": "test time",
	"mem_gb": "memory of the VM", "vm_mem_mb": "memory of the VM", "disk_gb": "disk of the VM", "p50_s": "time, median", "p95_s": "time, 95 % of jobs", "repos": "repositories",
	"preempt_pct": "jobs that Google stopped", "preempted_jobs": "jobs that Google stopped", "flaky_pct": "runs that fail only at times",
}

// EvidenceWords is the name of an evidence value in readable words. The unit
// is next to the value, so the words do not have it.
func EvidenceWords(name string) string {
	if w := evidenceWords[name]; w != "" {
		return w
	}
	s, tail := name, ""
	for _, x := range [][2]string{{"_30d", ", 30 days"}, {"_p50", ", median"}, {"_p95", ", 95 % of jobs"}} {
		if a, b, ok := strings.Cut(s, x[0]); ok && (b == "" || b[0] == '_') {
			s, tail = a+b, x[1]+tail
		}
	}
	for _, unit := range []string{"_s", "_ms", "_min", "_pct", "_gb", "_mb", "_usd"} {
		if t, ok := strings.CutSuffix(s, unit); ok {
			s = t
			if unit == "_usd" {
				s += " cost"
			}
			break
		}
	}
	return strings.ReplaceAll(s, "_", " ") + tail
}
