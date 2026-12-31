// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// The pressure and network health of a job: the guest attribute
// jobvm/health that the eBPF plugin writes at its stop (ebpf/internal/health,
// docs/ebpf.md "Pressure and network health"). The controller adds it to
// job.timeline (the full report) and to job.usage (flat values for
// "jobvm rightsize"). A guest is not trusted: the parser clamps each
// value, drops unknown keys, and keeps only host groups that the caller
// accepts (the fixed host list or a bucket, docs/telemetry.md).

import (
	"encoding/json"
	"math"
	"slices"
	"unicode"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/jsonguard"
	"github.com/jobvm/cli/internal/quantile"
)

// AttrHealth is the guest attribute of the health report.
const AttrHealth = "jobvm/health"

// DetailHealth is the details key of job.timeline with the report.
const DetailHealth = "health"

// The limits of the parser.
const (
	maxHealthBytes = 16384
	maxHealthSteps = 60
	maxStepID      = 100
	// MaxHealthMS is the largest latency value that the parser keeps.
	MaxHealthMS = 600_000
	maxCount    = 1 << 40
)

// PSIKeys are the pressure series of the report.
var PSIKeys = []string{"cpu_some", "mem_some", "mem_full", "io_some", "io_full"}

// HealthDisk is the disk part of a report.
type HealthDisk struct {
	AwaitP95MS float64 `json:"await_p95_ms"`
	AwaitMaxMS float64 `json:"await_max_ms"`
	UtilP95Pct float64 `json:"util_p95_pct"`
	Ops        uint64  `json:"ops"`
}

// HealthDNS is the DNS part of a report. Fail counts errors and
// timeouts; NX (the name does not exist) is not a failure.
type HealthDNS struct {
	N       uint64  `json:"n"`
	Fail    uint64  `json:"fail"`
	NX      uint64  `json:"nx,omitempty"`
	Timeout uint64  `json:"timeout,omitempty"`
	P95MS   float64 `json:"p95_ms"`
	MaxMS   float64 `json:"max_ms"`
}

// HealthTCP is the TCP part of a report.
type HealthTCP struct {
	N    uint64 `json:"n"`
	Fail uint64 `json:"fail"`
	// Superseded: connects that lost a race of connects to the same host.
	// A plugin of 1.2.1 or older counts them in Fail.
	Superseded uint64 `json:"superseded,omitempty"`
	// IPv6Lost: no IPv6 connect of the job worked, and this many lost to
	// an IPv4 connect. They are in Fail.
	IPv6Lost     uint64  `json:"ipv6_lost,omitempty"`
	Refused      uint64  `json:"refused,omitempty"`
	Timeout      uint64  `json:"timeout,omitempty"`
	Resets       uint64  `json:"resets,omitempty"`
	Retrans      uint64  `json:"retrans"`
	Segs         uint64  `json:"segs"`
	ConnectP95MS float64 `json:"connect_p95_ms"`
	ConnectMaxMS float64 `json:"connect_max_ms"`
}

// HealthOut is the report of one scope (the job, a step, a host group).
type HealthOut struct {
	Samples int                   `json:"n,omitempty"`
	PSI     map[string][2]float64 `json:"psi,omitempty"` // [p95, max] percent
	StallMS map[string]int64      `json:"stall_ms,omitempty"`
	Disk    *HealthDisk           `json:"disk,omitempty"`
	DNS     *HealthDNS            `json:"dns,omitempty"`
	TCP     *HealthTCP            `json:"tcp,omitempty"`
}

// HealthStep is the report of one step. The timing and resource fields
// (StepFacts) come from the plugin of the insights release; an older
// plugin sends none of them.
type HealthStep struct {
	Step string `json:"step"`
	Name string `json:"name,omitempty"`
	HealthOut
	StepFacts
}

// HealthGroup is the report of one host group. Tx and Rx are the bytes
// of the TCP connections to the group (sent, received).
type HealthGroup struct {
	Host string `json:"host"`
	HealthOut
	Tx uint64 `json:"tx,omitempty"`
	Rx uint64 `json:"rx,omitempty"`
}

// Health is the report of one job.
type Health struct {
	V        int           `json:"v"`
	PSI      bool          `json:"psi"`
	Job      HealthOut     `json:"job"`
	Steps    []HealthStep  `json:"steps,omitempty"`
	Groups   []HealthGroup `json:"groups,omitempty"`
	StepsCut bool          `json:"steps_cut,omitempty"`
	// StepsDropped is the count of the lost steps, and SamplesDropped the
	// count of the steps that lost their sample values (n, psi, stall_ms,
	// disk) to the size limit. A plugin of 1.2.0 or older sends no count:
	// then StepsCut with 0 means "some steps, count not known".
	StepsDropped   int `json:"steps_dropped,omitempty"`
	SamplesDropped int `json:"samples_dropped,omitempty"`
	// The job facts (facts.go): the run context, the tools and the
	// processes with the most CPU time.
	Run   *HealthRun   `json:"run,omitempty"`
	Tools []HealthTool `json:"tools,omitempty"`
	Top   []HealthProc `json:"top,omitempty"`
}

func clampF(v, hi float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	return min(v, hi)
}

func (o *HealthOut) clean() {
	o.Samples = max(0, min(o.Samples, maxFact))
	psi := map[string][2]float64{}
	stall := map[string]int64{}
	for _, k := range PSIKeys {
		if v, ok := o.PSI[k]; ok {
			psi[k] = [2]float64{clampF(v[0], 100), clampF(v[1], 100)}
		}
		if v, ok := o.StallMS[k]; ok {
			stall[k] = max(0, min(v, 1<<40))
		}
	}
	o.PSI, o.StallMS = nil, nil
	if len(psi) > 0 {
		o.PSI = psi
	}
	if len(stall) > 0 {
		o.StallMS = stall
	}
	if d := o.Disk; d != nil {
		d.AwaitP95MS, d.AwaitMaxMS = clampF(d.AwaitP95MS, MaxHealthMS), clampF(d.AwaitMaxMS, MaxHealthMS)
		d.UtilP95Pct, d.Ops = clampF(d.UtilP95Pct, 100), min(d.Ops, maxCount)
	}
	if d := o.DNS; d != nil {
		d.N = min(d.N, maxCount)
		d.Fail, d.NX, d.Timeout = min(d.Fail, d.N), min(d.NX, d.N), min(d.Timeout, d.N)
		d.P95MS, d.MaxMS = clampF(d.P95MS, MaxHealthMS), clampF(d.MaxMS, MaxHealthMS)
	}
	if t := o.TCP; t != nil {
		t.N, t.Segs, t.Retrans = min(t.N, maxCount), min(t.Segs, maxCount), min(t.Retrans, maxCount)
		t.Fail, t.Refused, t.Timeout, t.Resets = min(t.Fail, t.N), min(t.Refused, t.N), min(t.Timeout, t.N), min(t.Resets, t.N)
		t.Superseded, t.IPv6Lost = min(t.Superseded, t.N), min(t.IPv6Lost, t.N)
		t.ConnectP95MS, t.ConnectMaxMS = clampF(t.ConnectP95MS, MaxHealthMS), clampF(t.ConnectMaxMS, MaxHealthMS)
	}
}

func validStepID(s string) bool {
	if s == "" || len(s) > maxStepID {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

var healthShape = jsonguard.Limits{MaxBytes: maxHealthBytes, MaxDepth: 6, MaxContainers: 2000, MaxValues: 8000}

// ParseHealth parses and checks a report. validGroup accepts the host
// groups that may be stored; the parser drops the others. ok is false for
// a bad report.
func ParseHealth(s string, validGroup func(string) bool) (Health, bool) {
	if s == "" || len(s) > maxHealthBytes || jsonguard.Check(s, healthShape) != nil {
		return Health{}, false
	}
	var h Health
	if err := json.Unmarshal([]byte(s), &h); err != nil || h.V != 1 {
		return Health{}, false
	}
	h.Job.clean()
	h.StepsDropped = max(0, min(h.StepsDropped, maxFact))
	steps := h.Steps[:0]
	for _, st := range h.Steps {
		if !validStepID(st.Step) {
			continue
		}
		if len(steps) >= maxHealthSteps {
			h.StepsDropped++
			continue
		}
		// Name comes only from the opt-in jobvm/stepnames attribute (ApplyStepNames).
		st.Name = ""
		st.clean()
		st.cleanStep()
		steps = append(steps, st)
	}
	h.Steps = steps
	h.SamplesDropped = max(0, min(h.SamplesDropped, len(h.Steps)))
	h.StepsCut = h.StepsCut || h.StepsDropped > 0
	groups := h.Groups[:0]
	for _, g := range h.Groups {
		if validGroup == nil || !validGroup(g.Host) || slices.ContainsFunc(groups, func(x HealthGroup) bool { return x.Host == g.Host }) {
			continue
		}
		g.clean()
		g.PSI, g.StallMS, g.Disk, g.Samples = nil, nil, nil, 0 // a group has DNS, TCP and bytes only
		g.Tx, g.Rx = min(g.Tx, maxCount), min(g.Rx, maxCount)
		groups = append(groups, g)
	}
	h.Groups = groups
	h.cleanFacts()
	return h, true
}

// KeepGroups drops the host groups that valid does not accept (all
// groups when valid is nil).
func (h *Health) KeepGroups(valid func(string) bool) {
	h.Groups = slices.DeleteFunc(h.Groups, func(g HealthGroup) bool { return valid == nil || !valid(g.Host) })
}

// ApplyStepNames sets Name on each step whose Step ID is in names.
func (h *Health) ApplyStepNames(names map[string]string) {
	if h == nil || len(names) == 0 {
		return
	}
	for i := range h.Steps {
		if name := names[h.Steps[i].Step]; name != "" {
			h.Steps[i].Name = name
		}
	}
}

func pct(a, b uint64) float64 {
	if b == 0 {
		return 0
	}
	return math.Round(1000*float64(a)/float64(b)) / 10
}

// Flat returns the job values for the event job.usage and the rules of
// "jobvm rightsize". A value that the report does not have is not in the
// map.
func (h Health) Flat() map[string]float64 {
	f := map[string]float64{}
	for _, k := range PSIKeys {
		if v, ok := h.Job.PSI[k]; ok {
			f["psi_"+k+"_p95"] = v[0]
		}
	}
	if d := h.Job.Disk; d != nil {
		f["disk_await_p95_ms"] = d.AwaitP95MS
	}
	if d := h.Job.DNS; d != nil && d.N > 0 {
		f["dns_lookups"], f["dns_p95_ms"], f["dns_fail_pct"] = float64(d.N), d.P95MS, pct(d.Fail, d.N)
	}
	if t := h.Job.TCP; t != nil && t.N > 0 {
		f["tcp_connections"], f["tcp_connect_p95_ms"], f["tcp_fail_pct"] = float64(t.N), t.ConnectP95MS, pct(t.Fail, t.N)
		if t.Segs > 0 {
			f["tcp_retrans_pct"] = pct(t.Retrans, t.Segs)
		}
	}
	return f
}

// HealthKeys are the Flat keys in the job report (Summarize), in print
// order.
var HealthKeys = []string{"psi_cpu_some_p95", "psi_mem_full_p95", "psi_io_full_p95", "disk_await_p95_ms",
	"dns_p95_ms", "dns_fail_pct", "tcp_connect_p95_ms", "tcp_fail_pct", "tcp_retrans_pct"}

// HealthStat is the spread of one Flat value over the jobs.
type HealthStat struct {
	Key string  `json:"key"`
	N   int     `json:"jobs"`
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
}

// HealthOf reads the report of a job.timeline record. ok is false
// without a report.
func HealthOf(r events.Record) (Health, bool) {
	v, ok := r.Details[DetailHealth]
	if !ok || v == nil {
		return Health{}, false
	}
	b, err := json.Marshal(v)
	if err != nil {
		return Health{}, false
	}
	var h Health
	if json.Unmarshal(b, &h) != nil || h.V != 1 {
		return Health{}, false
	}
	return h, true
}

// QuantileF is Quantile for float values (sorted).
func QuantileF(sorted []float64, q float64) float64 { return quantile.Sorted(sorted, q) }

func summarizeHealth(vals map[string][]float64) []HealthStat {
	var out []HealthStat
	for _, k := range HealthKeys {
		v := vals[k]
		if len(v) == 0 {
			continue
		}
		slices.Sort(v)
		out = append(out, HealthStat{Key: k, N: len(v), P50: QuantileF(v, 0.5), P95: QuantileF(v, 0.95)})
	}
	return out
}
