// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package rightsize makes shape suggestions from the measured CPU and
// memory use of the jobs (event job.usage, docs/rightsizing.md).
//
// The input is the job.usage events of a period. The package groups them
// by repository, workflow, job name and vCPU count, and compares the p95
// use with the shape of the VM. It suggests a smaller vCPU count of the
// same machine family when the p95 use fits with headroom, and it gives
// the saving from the price catalog and the measured job time.
//
// The package only reports. It never changes a shape, a label or a
// setting. The package does no I/O.
package rightsize

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/quantile"
)

// The rules. They are constants so that a report is the same for all
// readers (CLI and console).
const (
	// MinJobs is the number of sampled jobs that a group needs for a
	// suggestion.
	MinJobs = 5
	// TargetCPU: the p95 CPU use (in vCPUs) must be at most this share of
	// the suggested vCPU count.
	TargetCPU = 0.70
	// TargetMem: the p95 of the peak memory of the jobs must be at most
	// this share of the memory of the suggested shape.
	TargetMem = 0.80
	// BusyCPU: a group with a p95 CPU use at or above this share of its
	// vCPUs gets the note "cpu_bound".
	BusyCPU = 0.90
	// FullMem: a group with a p95 peak memory at or above this share of
	// the VM memory gets the note "memory_full".
	FullMem = 0.90
	// MinCPU is the smallest suggested vCPU count.
	MinCPU = 2
	// Month is the period of the monthly numbers.
	Month = 30 * 24 * time.Hour
)

// Prices returns the on-demand and the spot price of a machine type in a
// region in USD per hour. 0: not known.
type Prices func(region, machineType string) (onDemand, spot float64)

// Job is the usage of one job, from one job.usage event.
type Job struct {
	Repo, Workflow, JobName string
	MachineType, Zone       string
	Spot                    bool
	VCPUs                   int
	MemTotalMB              int64
	CPUP95PM                int64 // permille of all vCPUs
	MemMaxMB                int64
	JobMS                   int64
	ReqCPU                  int
	// Health has the pressure and network values of the job (the eBPF
	// plugin; findings.go). Empty without the plugin.
	Health map[string]float64
}

// FromRecord reads a Job from a job.usage event. ok is false for another
// event, a "short" event, or bad values.
func FromRecord(r events.Record) (Job, bool) {
	if r.Event != string(events.JobUsage) || r.Reason != string(events.Sampled) {
		return Job{}, false
	}
	f := func(k string) (float64, bool) {
		switch v := r.Details[k].(type) {
		case float64:
			return v, true
		case int64:
			return float64(v), true
		case int:
			return float64(v), true
		}
		return 0, false
	}
	n := func(k string) int64 {
		switch v := r.Details[k].(type) {
		case float64:
			return int64(v)
		case int64:
			return v
		case int:
			return int64(v)
		case string:
			i, _ := strconv.ParseInt(v, 10, 64)
			return i
		}
		return 0
	}
	j := Job{Repo: r.Repo, Workflow: r.Workflow, JobName: r.JobName, MachineType: r.Machine, Zone: r.Zone,
		Spot: r.Spot == "true", VCPUs: int(n("vcpus")), MemTotalMB: n("mem_total_mb"),
		CPUP95PM: n("cpu_p95_pm"), MemMaxMB: n("mem_max_mb"), JobMS: n("job_ms"), ReqCPU: int(n("req_cpu"))}
	if j.JobMS <= 0 {
		j.JobMS = r.Duration
	}
	for _, k := range healthKeys {
		if v, ok := f(k); ok && v >= 0 && v < 1e9 {
			if j.Health == nil {
				j.Health = map[string]float64{}
			}
			j.Health[k] = v
		}
	}
	if j.VCPUs < 1 || j.MemTotalMB < 1 || j.CPUP95PM < 0 || j.CPUP95PM > 1000 || j.MemMaxMB < 0 || j.MachineType == "" {
		return Job{}, false
	}
	return j, true
}

// Suggestion is the result for one group (repository, workflow, job
// name, vCPU count).
type Suggestion struct {
	Repo        string  `json:"repo"`
	Workflow    string  `json:"workflow"`
	JobName     string  `json:"job_name"`
	Jobs        int     `json:"jobs"`
	MachineType string  `json:"machine_type"` // the most frequent type
	VCPUs       int     `json:"vcpus"`
	MemGB       float64 `json:"mem_gb"`
	ReqCPU      int     `json:"req_cpu,omitempty"` // the cpu= label; 0: none
	// CoresP95 is the p95 over the jobs of the p95 CPU use of each job,
	// in vCPUs.
	CoresP95 float64 `json:"cores_p95"`
	// CPUP95Pct is CoresP95 in percent of VCPUs.
	CPUP95Pct float64 `json:"cpu_p95_pct"`
	// MemP95GB is the p95 over the jobs of the peak memory of each job.
	MemP95GB float64 `json:"mem_p95_gb"`
	// MemP95Pct is MemP95GB in percent of MemGB.
	MemP95Pct float64 `json:"mem_p95_pct"`
	// JobHours is the sum of the job times in the period.
	JobHours float64 `json:"job_hours"`
	// SuggestCPU is the suggested vCPU count; 0: keep the shape.
	SuggestCPU  int    `json:"suggest_cpu,omitempty"`
	SuggestType string `json:"suggest_type,omitempty"`
	// USDMonth is the VM cost of the group for 30 days at the rate of the
	// period (list prices; the job time only).
	USDMonth float64 `json:"usd_month"`
	// SaveUSDMonth is the saving for 30 days with the suggested shape, if
	// the job time stays the same.
	SaveUSDMonth float64 `json:"save_usd_month,omitempty"`
	// Notes: few_jobs, cpu_bound, memory_full, pressure, no_price,
	// no_smaller_type.
	Notes []string `json:"notes,omitempty"`
	// Findings are the pressure and network rules that the group passes
	// (findings.go).
	Findings []Finding `json:"findings,omitempty"`
}

// Change is the text "cpu=8 → cpu=4", or "" without a suggestion.
func (s Suggestion) Change() string {
	if s.SuggestCPU == 0 {
		return ""
	}
	return fmt.Sprintf("cpu=%d → cpu=%d", s.VCPUs, s.SuggestCPU)
}

// Report is the result of Analyze.
type Report struct {
	Period      time.Duration `json:"-"`
	Jobs        int           `json:"jobs"`
	Groups      int           `json:"groups"`
	Suggestions []Suggestion  `json:"suggestions"`
	// SaveUSDMonth is the sum of the savings of all suggestions.
	SaveUSDMonth float64 `json:"save_usd_month"`
	// HealthJobs is the count of jobs with pressure and network values.
	HealthJobs int `json:"health_jobs"`
}

// Analyze groups the jobs and makes the suggestions. period is the
// length of the read period (for the monthly numbers). The result is
// sorted by the saving, the largest first, then by the cost.
func Analyze(recs []events.Record, period time.Duration, prices Prices) Report {
	var jobs []Job
	for _, r := range recs {
		if j, ok := FromRecord(r); ok {
			jobs = append(jobs, j)
		}
	}
	return AnalyzeJobs(jobs, period, prices)
}

// AnalyzeJobs is Analyze for the jobs of the records (FromRecord), in
// the order of the records. A caller that keeps these small values, and
// not the records, uses it (the optimizer).
func AnalyzeJobs(jobs []Job, period time.Duration, prices Prices) Report {
	type key struct {
		repo, wf, job string
		vcpus         int
	}
	groups := map[key][]Job{}
	rep := Report{Period: period}
	for _, j := range jobs {
		rep.Jobs++
		if len(j.Health) > 0 {
			rep.HealthJobs++
		}
		k := key{j.Repo, j.Workflow, j.JobName, j.VCPUs}
		groups[k] = append(groups[k], j)
	}
	rep.Groups = len(groups)
	scale := 0.0
	if period > 0 {
		scale = float64(Month) / float64(period)
	}
	for k, js := range groups {
		s := suggest(js, scale, prices)
		s.Repo, s.Workflow, s.JobName = k.repo, k.wf, k.job
		rep.Suggestions = append(rep.Suggestions, s)
		rep.SaveUSDMonth += s.SaveUSDMonth
	}
	slices.SortFunc(rep.Suggestions, func(a, b Suggestion) int {
		return cmp.Or(cmp.Compare(b.SaveUSDMonth, a.SaveUSDMonth), cmp.Compare(b.USDMonth, a.USDMonth),
			cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Workflow, b.Workflow), cmp.Compare(a.JobName, b.JobName),
			cmp.Compare(a.VCPUs, b.VCPUs))
	})
	rep.SaveUSDMonth = round2(rep.SaveUSDMonth)
	return rep
}

func suggest(js []Job, scale float64, prices Prices) Suggestion {
	s := Suggestion{Jobs: len(js), VCPUs: js[0].VCPUs}
	types := map[string]int{}
	var cores, mem []float64
	var memTotal int64
	for _, j := range js {
		types[j.MachineType]++
		cores = append(cores, float64(j.CPUP95PM)*float64(j.VCPUs)/1000)
		mem = append(mem, float64(j.MemMaxMB))
		memTotal = max(memTotal, j.MemTotalMB)
		s.JobHours += float64(j.JobMS) / 3.6e6
		if j.ReqCPU > 0 {
			s.ReqCPU = j.ReqCPU
		}
	}
	for t, n := range types {
		if n > types[s.MachineType] || (n == types[s.MachineType] && t < s.MachineType) {
			s.MachineType = t
		}
	}
	s.MemGB = round2(float64(memTotal) / 1024)
	s.CoresP95 = round2(Quantile(cores, 0.95))
	s.CPUP95Pct = round1(100 * s.CoresP95 / float64(s.VCPUs))
	memP95 := Quantile(mem, 0.95)
	s.MemP95GB = round2(memP95 / 1024)
	s.MemP95Pct = round1(100 * memP95 / float64(memTotal))
	s.JobHours = round2(s.JobHours)

	if s.CoresP95 >= BusyCPU*float64(s.VCPUs) {
		s.Notes = append(s.Notes, "cpu_bound")
	}
	if memP95 >= FullMem*float64(memTotal) {
		s.Notes = append(s.Notes, "memory_full")
	}
	fs, pressure := findings(js)
	s.Findings = fs
	// The cost now, and the saving of the smallest shape that fits.
	var now, save float64
	priced := true
	target := 0
	for c := MinCPU; c < s.VCPUs; c *= 2 {
		memC := float64(memTotal) * float64(c) / float64(s.VCPUs)
		if s.CoresP95 <= TargetCPU*float64(c) && memP95 <= TargetMem*memC {
			target = c
			break
		}
	}
	for _, j := range js {
		h := float64(j.JobMS) / 3.6e6
		p := price(prices, j.Zone, j.MachineType, j.Spot)
		if p <= 0 {
			priced = false
		}
		now += p * h
	}
	if target > 0 && len(js) < MinJobs {
		s.Notes = append(s.Notes, "few_jobs")
		target = 0
	}
	if target > 0 && pressure {
		// The jobs waited for memory, CPU or I/O: a smaller shape makes
		// that worse.
		s.Notes = append(s.Notes, "pressure")
		target = 0
	}
	if target > 0 {
		// The smallest type of the family with at least target vCPUs that
		// has a price (for example c3d has no 2-vCPU type).
		for c := target; c < s.VCPUs && s.SuggestType == ""; c *= 2 {
			nt, ok := resize(s.MachineType, c)
			if !ok {
				break
			}
			if op, sp := prices(regionOf(js[0].Zone), nt); op > 0 || sp > 0 {
				s.SuggestCPU, s.SuggestType = c, nt
			}
		}
		if s.SuggestType == "" {
			s.Notes = append(s.Notes, "no_smaller_type")
		}
	}
	if s.SuggestType != "" {
		for _, j := range js {
			nt, _ := resize(j.MachineType, s.SuggestCPU)
			pc, pn := price(prices, j.Zone, j.MachineType, j.Spot), price(prices, j.Zone, nt, j.Spot)
			if pc > 0 && pn > 0 {
				save += (pc - pn) * float64(j.JobMS) / 3.6e6
			}
		}
	}
	if !priced {
		s.Notes = append(s.Notes, "no_price")
	}
	s.USDMonth = round2(now * scale)
	s.SaveUSDMonth = round2(max(0, save*scale))
	return s
}

func price(prices Prices, zone, mt string, spot bool) float64 {
	if prices == nil {
		return 0
	}
	od, sp := prices(regionOf(zone), mt)
	if spot && sp > 0 {
		return sp
	}
	return od
}

// regionOf returns the region of a zone (us-central1-a -> us-central1).
func regionOf(zone string) string {
	if i := strings.LastIndex(zone, "-"); i > 0 {
		return zone[:i]
	}
	return zone
}

var predefined = regexp.MustCompile(`^([a-z0-9]+-(?:standard|highcpu|highmem))-(\d+)$`)

// resize returns the predefined machine type of the same family and
// class with cpu vCPUs (n2d-standard-8, 4 -> n2d-standard-4). ok is false
// for a custom or another type.
func resize(mt string, cpu int) (string, bool) {
	m := predefined.FindStringSubmatch(mt)
	if m == nil {
		return "", false
	}
	return m[1] + "-" + strconv.Itoa(cpu), true
}

// Quantile returns the q quantile (0 to 1) of v with the nearest-rank
// method. Empty v gives 0. v is not changed.
func Quantile(v []float64, q float64) float64 { return quantile.Of(v, q) }

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }
