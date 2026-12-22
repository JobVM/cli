// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"slices"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/quantile"
)

// DetailPhases is the details key of job.timeline with the phases in
// milliseconds. DetailMissing has the phases without a value.
// DetailClockSuspect has the phases below 0 that show a clock fault
// (Timeline.ClockSuspect).
const (
	DetailPhases       = "phases_ms"
	DetailMissing      = "missing"
	DetailClockSuspect = "clock_suspect"
	// DetailClockOffset is the chrony offset of the guest clock at the
	// job start in microseconds (Guest.ClockOffsetUS); DetailClockSynced
	// tells if chrony was synchronised then.
	DetailClockOffset = "clock_offset_us"
	DetailClockSynced = "clock_synced"
	// DetailOverheadCPU, DetailOverheadMem and DetailOverheadUnits are the
	// overhead of the JobVM units (Guest.Overhead).
	DetailOverheadCPU   = "jobvm_cpu_ms"
	DetailOverheadMem   = "jobvm_mem_mb"
	DetailOverheadUnits = "jobvm_units"
)

// PhaseStat is the spread of one phase over many jobs.
type PhaseStat struct {
	Phase string `json:"phase"`
	N     int    `json:"jobs"`
	P50MS int64  `json:"p50_ms"`
	P95MS int64  `json:"p95_ms"`
}

// ClassCount is the count of one failure class.
type ClassCount struct {
	Class string `json:"class"`
	Infra bool   `json:"infra"`
	N     int    `json:"count"`
}

// Report is the summary of job.timeline and job.failure events.
type Report struct {
	// Jobs is the count of job.timeline events: one for each job that
	// ended (also a job with no runner).
	Jobs     int          `json:"jobs"`
	Complete int          `json:"complete"`
	Phases   []PhaseStat  `json:"phases"`
	Failures []ClassCount `json:"failures"`
	// InfraFailures is the sum of the infrastructure classes. InfraRate
	// is InfraFailures / Jobs (0 when Jobs is 0).
	InfraFailures int     `json:"infra_failures"`
	InfraRate     float64 `json:"infra_failure_rate"`
	// HealthJobs is the count of jobs with a pressure and network report
	// (the eBPF plugin). Health has the spread of the job values
	// (HealthKeys).
	HealthJobs int          `json:"health_jobs"`
	Health     []HealthStat `json:"health,omitempty"`
	// StepsCutJobs is the count of the health reports that do not have
	// all steps of the job (steps_cut).
	StepsCutJobs int `json:"steps_cut_jobs,omitempty"`
	// StepsCut has the newest of these jobs, at most MaxStepsCutList.
	StepsCut []StepsCutJob `json:"steps_cut,omitempty"`
}

// MaxStepsCutList limits the list Report.StepsCut.
const MaxStepsCutList = 10

// StepsCutJob is a job whose health report does not have all steps.
type StepsCutJob struct {
	JobID string `json:"job_id"`
	// StepsDropped is the count of the missing steps. 0: not known (a
	// runner image with a plugin of 1.2.0 or older).
	StepsDropped int `json:"steps_dropped,omitempty"`
}

// Quantile returns the q quantile (0 to 1) of sorted values, with the
// nearest-rank method. Empty: 0.
func Quantile(sorted []int64, q float64) int64 { return quantile.Sorted(sorted, q) }

func number(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	}
	return 0, false
}

// PhasesOf reads the phases of a job.timeline record.
func PhasesOf(r events.Record) map[string]int64 {
	out := map[string]int64{}
	switch m := r.Details[DetailPhases].(type) {
	case map[string]any:
		for k, v := range m {
			if n, ok := number(v); ok && n >= 0 {
				out[k] = n
			}
		}
	case map[string]int64:
		for k, n := range m {
			if n >= 0 {
				out[k] = n
			}
		}
	}
	return out
}

// Summarize makes the report from job.timeline and job.failure records,
// newest first.
// Records of other events, and job.timeline of a skipped job, are
// ignored.
func Summarize(rs []events.Record) Report {
	rep := Report{}
	vals := map[string][]int64{}
	hvals := map[string][]float64{}
	classes := map[string]int{}
	for _, r := range rs {
		switch events.Name(r.Event) {
		case events.JobTimeline:
			if r.Reason == string(events.TimelineSkipped) {
				continue // a skipped job did not run: not in the job count
			}
			rep.Jobs++
			if r.Reason == string(events.Complete) {
				rep.Complete++
			}
			for k, v := range PhasesOf(r) {
				vals[k] = append(vals[k], v)
			}
			if h, ok := HealthOf(r); ok {
				rep.HealthJobs++
				if h.StepsCut {
					rep.StepsCutJobs++
					if len(rep.StepsCut) < MaxStepsCutList {
						rep.StepsCut = append(rep.StepsCut, StepsCutJob{JobID: r.JobID, StepsDropped: h.StepsDropped})
					}
				}
				for k, v := range h.Flat() {
					hvals[k] = append(hvals[k], v)
				}
			}
		case events.JobFailure:
			classes[r.Reason]++
		}
	}
	for _, p := range Phases {
		v := vals[p]
		if len(v) == 0 {
			continue
		}
		slices.Sort(v)
		rep.Phases = append(rep.Phases, PhaseStat{Phase: p, N: len(v), P50MS: Quantile(v, 0.50), P95MS: Quantile(v, 0.95)})
	}
	rep.Health = summarizeHealth(hvals)
	seen := map[string]bool{}
	add := func(c string, n int) {
		infra := Class(c).Infra()
		rep.Failures = append(rep.Failures, ClassCount{Class: c, Infra: infra, N: n})
		if infra {
			rep.InfraFailures += n
		}
		seen[c] = true
	}
	for _, c := range Classes {
		if n := classes[string(c)]; n > 0 {
			add(string(c), n)
		}
	}
	var rest []string
	for c := range classes {
		if !seen[c] {
			rest = append(rest, c)
		}
	}
	slices.Sort(rest)
	for _, c := range rest {
		add(c, classes[c])
	}
	if rep.Jobs > 0 {
		rep.InfraRate = float64(rep.InfraFailures) / float64(rep.Jobs)
	}
	return rep
}
