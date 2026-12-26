// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// StartPhase is one phase of the start of a job.
type StartPhase struct {
	Phase string `json:"phase"`
	MS    int64  `json:"ms"`
}

// Start is the start of one job: from its creation to its first step.
// "jobvm logs JOB" shows it. It has no text of a job, only fixed words,
// numbers and job IDs.
type Start struct {
	// TotalMS is the time from the job creation to the job start. 0: not
	// known.
	TotalMS int64 `json:"total_ms"`
	// Phases has the slowest phase first.
	Phases []StartPhase `json:"phases"`
	// Slow tells if a phase or a hold is much longer than usual.
	Slow bool `json:"slow"`
	// Why is one sentence about the cause.
	Why string `json:"why"`
	// SwapOf is the job ID of the VM when the job ran on the VM of another
	// job. The phases from queue_task to runner_register are then the
	// start of that VM, and their sum is not the wait of the job.
	SwapOf int64 `json:"swap_of,omitempty"`
}

// usualMS is about two times the p90 of each phase
// (docs/start-time.md, "Measured start time"). A longer phase is slow.
var usualMS = map[string]int64{
	PhaseGitHubWebhook: 5000, PhaseGitLabWebhook: 5000, PhaseRunnerSwap: 5000, PhaseQueueTask: 3000, PhaseVMInsert: 25000,
	PhaseVMProvision: 12000, PhaseGuestBoot: 10000, PhaseRunnerRegister: 12000, PhaseRunnerStart: 12000,
	PhaseGitHubAssign: 5000, PhaseGitLabAssign: 5000,
}

// UsualMS is the longest usual time of a phase of the start; 0 for the
// phases after it.
func UsualMS(phase string) int64 { return usualMS[phase] }

// holdText are the causes of wait_ms_by_reason.
var holdText = map[string]string{
	"max_vms":            "the install was at its limit max_vms",
	"max_vcpus":          "the install was at its limit max_vcpus",
	"quota_vcpus":        "the vCPU quota of the cloud project was full",
	"fleet":              "the fleet was at its limit max_vms",
	"license":            "the install was at the limit of its license",
	"license_count_wait": "the controller counted the running jobs for the license limit",
	"spend_limit":        "the spend limit was reached",
	"brake":              "JobVM slowed down new VMs, because the last VMs got no job from GitHub",
	"max_parallel":       "the matrix was at its strategy.max-parallel",
	"held":               "an operator set the install to draining or paused",
	"quota":              "a quota of the cloud project was full",
	"image_wait":         "Google Cloud refused the access to the runner image",
	"worker_pool":        "no worker pool of the label had a free place",
	"zone_silent":        "the zone of the VM did not answer, and the job could use no other zone",
	"no_capacity":        "the cloud had no free machine of this type",
	"launch_error":       "a launch failed, and JobVM tried again",
}

// HoldText is the sentence of one cause of wait_ms_by_reason, or "".
func HoldText(cause string) string { return holdText[cause] }

// StartOf explains the start of a job from its records, newest first. ok
// is false when no record has the phases: the job did not end yet, or no
// runner took it.
func StartOf(rs []events.Record) (s Start, ok bool) {
	i := slices.IndexFunc(rs, func(r events.Record) bool {
		return r.Event == string(events.JobTimeline) && !NoRun(r.Reason)
	})
	if i < 0 {
		return Start{}, false
	}
	r := rs[i]
	for p, ms := range PhasesOf(r) {
		if _, known := usualMS[p]; known {
			s.Phases = append(s.Phases, StartPhase{p, ms})
		}
	}
	if len(s.Phases) == 0 {
		return Start{}, false
	}
	slices.SortFunc(s.Phases, func(a, b StartPhase) int { return cmp.Or(cmp.Compare(b.MS, a.MS), cmp.Compare(a.Phase, b.Phase)) })
	s.SwapOf, _ = number(r.Details["swap_of"])
	list, _ := r.Details[DetailMissing].(string)
	missing := slices.DeleteFunc(strings.Split(list, ","), func(p string) bool { return usualMS[p] == 0 })
	if s.SwapOf == 0 && len(missing) == 0 {
		for _, p := range s.Phases {
			s.TotalMS += p.MS
		}
	} else {
		s.TotalMS = max(r.Duration, 0) // in whole seconds
	}
	s.Slow, s.Why = startWhy(s, r, rs)
	if s.SwapOf == 0 && len(missing) > 0 {
		s.Why += ". The time of " + strings.Join(missing, ", ") + " is not known, so the phases do not add up to the time of the start"
	}
	return s, true
}

func startWhy(s Start, r events.Record, rs []events.Record) (slow bool, why string) {
	// The phase with the most time above its usual time.
	var worst StartPhase
	over := int64(0)
	for _, p := range s.Phases {
		if o := p.MS - usualMS[p.Phase]; o > over {
			worst, over = p, o
		}
	}
	hold, wait := longestHold(r)
	// The phases of that VM can be before the job. Only github_assign is a
	// wait of this job.
	pre := fmt.Sprintf("the job ran on the VM of the job %d (GitHub gives a free runner to any job with the same labels), so the phases of the VM can start before this job", s.SwapOf)
	if wait > usualMS[PhaseQueueTask] && wait >= over/2 {
		why = fmt.Sprintf("the job waited %s for a launch: %s", secs(wait), holdText[hold])
		if s.SwapOf != 0 {
			why += ". Then " + pre
		}
		return true, why
	}
	if s.SwapOf != 0 {
		if over == 0 {
			return false, pre
		}
		return true, pre + ". In that VM, " + phaseWhy(worst, nil)
	}
	if over == 0 {
		return false, "no measured phase is slower than usual"
	}
	return true, phaseWhy(worst, rs)
}

func longestHold(r events.Record) (name string, ms int64) {
	m, _ := r.Details[detailWaits].(map[string]any)
	for k, v := range m {
		n, _ := number(v)
		if holdText[k] != "" && (n > ms || n == ms && k < name) {
			name, ms = k, n
		}
	}
	return name, ms
}

// phaseWhy tells why a slow phase is slow. rs are the records of the
// launch of its VM, or nil.
func phaseWhy(p StartPhase, rs []events.Record) string {
	t := secs(p.MS)
	has := func(n events.Name, reasons ...string) bool {
		return slices.ContainsFunc(rs, func(r events.Record) bool { return r.Event == string(n) && slices.Contains(reasons, r.Reason) })
	}
	switch p.Phase {
	case PhaseGitHubWebhook:
		return "GitHub told JobVM about the job " + t + " after it made the job. See https://www.githubstatus.com"
	case PhaseGitLabWebhook:
		return "GitLab told JobVM about the job " + t + " after it made the job"
	case PhaseRunnerSwap:
		return "another job with the same labels took the first runner of this job, and JobVM started a new runner after " + t
	case PhaseQueueTask:
		return "the launch waited " + t + " in the task queue of the controller. No record tells the cause"
	case PhaseVMInsert:
		s := "Google Cloud needed " + t + " to make the VM"
		switch {
		case has(events.LaunchFail, string(events.Quota)):
			return s + ". A quota of the project was full during the launch"
		case has(events.LaunchFail, string(events.NoCapacity)), has(events.LaunchFallback, "other_zone", "other_region", "on_demand"):
			return s + ". The first choice had no free machine, and JobVM used another one"
		}
		return s + ". A usual cause is a runner image that was not ready in this zone, for example after a quiet hour"
	case PhaseVMProvision:
		return "the new VM needed " + t + " to start its kernel. A usual cause is a slow read of the boot disk"
	case PhaseGuestBoot:
		return "the operating system of the VM needed " + t + " to start. A usual cause is your own runner image with more services"
	case PhaseRunnerRegister, PhaseRunnerStart:
		return "the agent needed " + t + " to prepare the VM and to start the runner"
	}
	return "the runner was ready, and it got the job after " + t
}

// secs is a time for a person: 9.4 s, or 3m20s.
func secs(ms int64) string {
	if ms < 120_000 {
		return fmt.Sprintf("%.1f s", float64(ms)/1000)
	}
	return (time.Duration(ms) * time.Millisecond).Round(time.Second).String()
}

// Lines is the text of the start for a terminal.
func (s Start) Lines() []string {
	head := "start of the job, from its creation to its first step"
	if s.TotalMS > 0 {
		head = "start of the job: " + secs(s.TotalMS) + " from its creation to its first step"
	}
	out := []string{head}
	for i, p := range s.Phases {
		l := fmt.Sprintf("  %-16s %9s", p.Phase, secs(p.MS))
		if i == 0 {
			l += "  <- slowest"
		}
		out = append(out, l)
	}
	return append(out, "why: "+s.Why)
}
