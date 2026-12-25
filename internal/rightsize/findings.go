// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

// Findings from the pressure and network health of the jobs (the eBPF
// plugin, docs/rightsizing.md "Findings"). The values come from the
// event job.usage (keys of jobend.Health.Flat). A group gets a finding
// when the p95 over its jobs passes the limit of a rule.

import (
	"slices"

	"github.com/jobvm/cli/internal/docsurl"
)

// The finding codes.
const (
	FindMemoryPressure = "memory_pressure"
	FindCPUPressure    = "cpu_pressure"
	FindIOWait         = "io_wait"
	FindDNSSlow        = "dns_slow"
	FindDNSFailures    = "dns_failures"
	FindTCPConnectSlow = "tcp_connect_slow"
	FindTCPFailures    = "tcp_failures"
	FindTCPRetransmits = "tcp_retransmits"
)

// The limits of the io_wait rules. The auto mode disk rule
// (launcher/disk.go) uses them too.
const (
	IOWaitPSIFull = 10 // p95 of PSI io full, percent
	IOWaitAwaitMS = 20 // p95 disk await, ms
)

// MinHealthJobs is the number of jobs with health values that a group
// needs for a finding.
const MinHealthJobs = 3

// Finding is one rule that a group passes.
type Finding struct {
	Code   string  `json:"code"`
	Key    string  `json:"key"`   // the job.usage key
	Value  float64 `json:"value"` // the p95 over the jobs
	Limit  float64 `json:"limit"`
	Unit   string  `json:"unit"`
	Advice string  `json:"advice"`
}

// rule: the p95 of Key over the jobs at or above Limit gives Code. When
// Volume is set, the median of that key must be at least MinVolume (a
// failure rate of 2 lookups means nothing).
type rule struct {
	Code, Key, Unit string
	Limit           float64
	Volume          string
	MinVolume       float64
	Pressure        bool // the finding blocks a smaller shape
	Advice          string
}

// Rules are the finding rules, in print order.
var Rules = []rule{
	{Code: FindMemoryPressure, Key: "psi_mem_full_p95", Unit: "%", Limit: 5, Pressure: true,
		Advice: "All tasks waited for memory (PSI memory full). Use more memory: a highmem type, or a larger cpu= label (the memory grows with the vCPUs)."},
	{Code: FindCPUPressure, Key: "psi_cpu_some_p95", Unit: "%", Limit: 50, Pressure: true,
		Advice: "Tasks waited for a CPU (PSI cpu some). Use more vCPUs (a larger cpu= label)."},
	{Code: FindIOWait, Key: "psi_io_full_p95", Unit: "%", Limit: IOWaitPSIFull, Pressure: true,
		Advice: "All tasks waited for disk I/O (PSI io full). Use a faster disk: disk=fast (local SSD), disk=ssd (pd-ssd), or extras=tmpfs for the build folders. optimize=speed picks the local SSD from this data."},
	{Code: FindIOWait, Key: "disk_await_p95_ms", Unit: "ms", Limit: IOWaitAwaitMS, Pressure: true,
		Advice: "The disk took long for each I/O. Use a faster disk: disk=fast (local SSD), disk=ssd (pd-ssd), or extras=tmpfs for the build folders. optimize=speed picks the local SSD from this data."},
	{Code: FindDNSSlow, Key: "dns_p95_ms", Unit: "ms", Limit: 100,
		Advice: docsurl.Links("Slow DNS lookups. Check the resolver of the VM and the egress path (docs/egress.md). Package mirrors in the region cut the lookups to the internet (docs/package-mirrors.md).")},
	{Code: FindDNSFailures, Key: "dns_fail_pct", Unit: "%", Limit: 1, Volume: "dns_lookups", MinVolume: 20,
		Advice: docsurl.Links("DNS errors or timeouts (NXDOMAIN does not count). Check the resolver, a custom DNS server and the egress path (docs/egress.md).")},
	{Code: FindTCPConnectSlow, Key: "tcp_connect_p95_ms", Unit: "ms", Limit: 200,
		Advice: docsurl.Links("Slow TCP connects. Use a mirror or a cache in the region (docs/package-mirrors.md), or check the egress gateway.")},
	{Code: FindTCPFailures, Key: "tcp_fail_pct", Unit: "%", Limit: 2, Volume: "tcp_connections", MinVolume: 20,
		Advice: docsurl.Links("TCP connects failed (refused, no answer, or closed by the program before an answer). Check the firewall, the egress gateway and the Cloud NAT port limits (docs/egress.md). When the report of the job has tcp.ipv6_lost, IPv6 does not work on this path (docs/ebpf.md).")},
	{Code: FindTCPRetransmits, Key: "tcp_retrans_pct", Unit: "%", Limit: 2,
		Advice: docsurl.Links("Packet loss on the outbound path. Check the metrics of the NAT or proxy VM (docs/ebpf.md, \"Gateways\") and Cloud NAT.")},
}

// HealthKeys returns the job.usage keys that FromRecord reads into
// Job.Health. Analyze reads no other key of Job.Health.
func HealthKeys() []string { return slices.Clone(healthKeys) }

// JobDetails returns the details of job.usage that FromRecord uses. A reader
// of the events needs no others.
func JobDetails() []string {
	return append([]string{"vcpus", "mem_total_mb", "cpu_p95_pm", "mem_max_mb", "job_ms", "req_cpu", "workflow_path",
		"oom_kills", "oom_cause", "oom_victim_outside"}, healthKeys...)
}

// healthKeys are the job.usage keys that FromRecord reads.
var healthKeys = func() []string {
	var out []string
	for _, r := range Rules {
		for _, k := range []string{r.Key, r.Volume} {
			if k != "" && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	return out
}()

// findings applies the rules to the jobs of one group. pressure is true
// when a finding blocks a smaller shape.
func findings(js Jobs) (out []Finding, pressure bool) {
	vals := map[string][]float64{}
	n := 0
	for j := range js.All() {
		if len(j.Health) > 0 {
			n++
		}
		for k, v := range j.Health {
			vals[k] = append(vals[k], v)
		}
	}
	if n < MinHealthJobs {
		return nil, false
	}
	for _, r := range Rules {
		v := vals[r.Key]
		if len(v) < MinHealthJobs || slices.ContainsFunc(out, func(f Finding) bool { return f.Code == r.Code }) {
			continue
		}
		if r.Volume != "" && Quantile(vals[r.Volume], 0.5) < r.MinVolume {
			continue
		}
		p95 := Quantile(v, 0.95)
		if p95 < r.Limit {
			continue
		}
		out = append(out, Finding{Code: r.Code, Key: r.Key, Value: round1(p95), Limit: r.Limit, Unit: r.Unit, Advice: r.Advice})
		pressure = pressure || r.Pressure
	}
	return out, pressure
}
