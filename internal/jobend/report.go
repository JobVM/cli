// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"cmp"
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
	Cause Cause  `json:"cause"` // who can correct it (CauseOf, with no OOM cause)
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
	// Holds are the causes of a hold longer than a usual queue_task, the
	// largest sum first.
	Holds []HoldStat `json:"-"`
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

// NoRun tells if a job.timeline record with this reason is of a job that
// no runner took. The job did not run.
func NoRun(reason string) bool {
	return reason == string(events.NoRunner) || reason == string(events.TimelineSkipped)
}

// PhasesOf reads the phases of a job.timeline record. A controller of
// 1.2.1 or older wrote the time in the queue of a job with no runner as
// the phase job: PhasesOf leaves it out.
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
	if NoRun(r.Reason) {
		delete(out, PhaseJob)
	}
	return out
}

// WaitMS is the wait of a job in milliseconds: from the creation of the job on
// the forge to the start of the job. It is the one definition of the start time
// of a job (docs/cli.md, "The start time of a job"). duration is the duration_ms
// of job.timeline: these two times. phases is the sum of the phases before the
// job. It is the same time only when the timeline is complete. It is for the events
// with no duration. 0: not known. The controller writes a
// known wait of 0 as 1 ms.
func WaitMS(duration, phases int64, complete bool) int64 {
	switch {
	case duration > 0:
		return duration
	case complete && phases > 0:
		return phases
	}
	return 0
}

// WaitOf is WaitMS of the event job.timeline.
func WaitOf(r events.Record) int64 {
	var phases int64
	ph, list := PhasesOf(r), ReportPhases
	if _, ok := ph[PhaseGitLabWebhook]; ok {
		list = GitLabPhases
	}
	for _, p := range list {
		if p == PhaseJob {
			break
		}
		phases += ph[p]
	}
	return WaitMS(r.Duration, phases, r.Reason == string(events.Complete))
}

// detailWaits is the details key of job.timeline with the holds of a job
// (server.DetailWaitByReason).
const detailWaits = "wait_ms_by_reason"

// HoldStat is one cause that held the launch of jobs. The time is a part of
// Phase: queue_task, or runner_swap for a job that waited before the swap.
type HoldStat struct {
	Phase string
	Text  string // the cause in words, as "jobvm logs" shows it
	Jobs  int    // the jobs with this cause as their longest hold
	SumMS int64
	MaxMS int64
}

// ReportDetails are the details of job.timeline that Summarize uses. A
// reader of the events needs no others.
// The steps, the host groups and the tools are most of a health report.
var ReportDetails = []string{DetailPhases, detailWaits, DetailHealth + ".v", DetailHealth + ".job",
	DetailHealth + ".steps_cut", DetailHealth + ".steps_dropped"}

// StartDetails are the details for the phases and the holds only.
var StartDetails = []string{DetailPhases, detailWaits}

// Summarize makes the report from job.timeline and job.failure records,
// newest first.
// Records of other events, and job.timeline of a skipped job, are
// ignored.
func Summarize(rs []events.Record) Report {
	rep := Report{}
	vals := map[string][]int64{}
	hvals := map[string][]float64{}
	classes := map[string]int{}
	holds := map[[2]string]*HoldStat{}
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
			ph := PhasesOf(r)
			for k, v := range ph {
				vals[k] = append(vals[k], v)
			}
			if cause, ms := longestHold(r); ms > usualMS[PhaseQueueTask] {
				phase := PhaseQueueTask
				if ph[PhaseRunnerSwap] > 0 && ms > ph[PhaseQueueTask] {
					phase = PhaseRunnerSwap // queue_task starts after the swap
				}
				h := holds[[2]string{phase, cause}]
				if h == nil {
					h = &HoldStat{Phase: phase, Text: holdText[cause]}
					holds[[2]string{phase, cause}] = h
				}
				h.Jobs, h.SumMS, h.MaxMS = h.Jobs+1, h.SumMS+ms, max(h.MaxMS, ms)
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
	for _, p := range timelinePhases {
		v := vals[p]
		if len(v) == 0 {
			continue
		}
		slices.Sort(v)
		rep.Phases = append(rep.Phases, PhaseStat{Phase: p, N: len(v), P50MS: Quantile(v, 0.50), P95MS: Quantile(v, 0.95)})
	}
	for _, h := range holds {
		rep.Holds = append(rep.Holds, *h)
	}
	slices.SortFunc(rep.Holds, func(a, b HoldStat) int {
		return cmp.Or(cmp.Compare(b.SumMS, a.SumMS), cmp.Compare(a.Phase, b.Phase), cmp.Compare(a.Text, b.Text))
	})
	rep.Health = summarizeHealth(hvals)
	seen := map[string]bool{}
	add := func(c string, n int) {
		infra := Class(c).Infra()
		cause := CauseOf(Class(c), "")
		rep.Failures = append(rep.Failures, ClassCount{Class: c, Infra: infra, N: n, Cause: cause})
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

// Kind is the kind of the class in words: infrastructure, VM size or job.
func (c ClassCount) Kind() string { return CauseText[c.Cause] }
