// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package jobend makes the two records of a job end (docs/start-time.md,
// "Start timeline per job"):
//
//   - the start timeline: the time of each phase from the job creation on
//     GitHub to the delete of the VM (event job.timeline, histogram
//     jobvm_job_phase_seconds);
//   - the failure class of a failed or cancelled job: an infrastructure
//     class or a job (user) class (event job.failure, counter
//     jobvm_job_failures_total).
//
// The inputs are data that the controller has already: the webhook
// times, the VM metadata, the VM start time of the provider, and the
// small guest facts that the agent writes (guest.go). The package does
// no I/O.
package jobend

import (
	"time"
)

// The phases of the timeline, in time order.
const (
	// PhaseGitHubWebhook: created_at of the job on GitHub to the queued
	// webhook at the controller.
	PhaseGitHubWebhook = "github_webhook"
	// PhaseRunnerSwap: created_at of the job on GitHub to the swap check
	// that started a new runner for it. Another job took the first runner
	// of the job. Only the job of a swap launch that ran on its own VM has
	// this phase, in place of github_webhook. It is not in Phases:
	// other jobs do not miss it.
	PhaseRunnerSwap = "runner_swap"
	// PhaseQueueTask: the webhook (or the swap check) to the start of the launch task.
	PhaseQueueTask = "queue_task"
	// PhaseVMInsert: the start of the launch task to the end of the VM
	// insert (the provider start time of the VM, or the guest kernel start
	// when that is earlier).
	PhaseVMInsert = "vm_insert"
	// PhaseVMProvision: the end of the VM insert to the guest kernel start.
	PhaseVMProvision = "vm_provision"
	// PhaseGuestBoot: the kernel start to the agent start.
	PhaseGuestBoot = "guest_boot"
	// PhaseRunnerRegister: the agent start to the runner registration
	// ("Listening for Jobs").
	PhaseRunnerRegister = "runner_register"
	// PhaseGitHubAssign: the runner registration to the job start on
	// GitHub (started_at).
	PhaseGitHubAssign = "github_assign"
	// PhaseJob: the job start to the job end on GitHub.
	PhaseJob = "job"
	// PhaseVMDelete: the job end on GitHub to the delete call of the VM.
	PhaseVMDelete = "vm_delete"
)

// Phases is the list of the phases, in time order.
var Phases = []string{PhaseGitHubWebhook, PhaseQueueTask, PhaseVMInsert, PhaseVMProvision, PhaseGuestBoot,
	PhaseRunnerRegister, PhaseGitHubAssign, PhaseJob, PhaseVMDelete}

// ReportPhases are Phases and the optional phase runner_swap, in time
// order: the phases of the reports, the console, the metric and the
// optimizer. The vendor telemetry has Phases only (a fixed list).
var ReportPhases = append([]string{PhaseGitHubWebhook, PhaseRunnerSwap}, Phases[1:]...)

// StartPhases are the phases before the job start: their sum is the
// queue-to-start time.
var StartPhases = Phases[:7]

// The phases of a GitLab job (docs/gitlab.md) that have another name. The
// other phases have the names and the ends of the GitHub phases.
const (
	// PhaseGitLabWebhook: created_at of the job on GitLab to the Job Hook
	// (or the repair poll) at the controller.
	PhaseGitLabWebhook = "gitlab_webhook"
	// PhaseRunnerStart: the agent start to the gitlab-runner start. The
	// GitLab runner has no registration step.
	PhaseRunnerStart = "runner_start"
	// PhaseGitLabAssign: the gitlab-runner start to the job start
	// (started_at on GitLab, or the time when the agent saw the job).
	PhaseGitLabAssign = "gitlab_assign"
)

// timelinePhases are the phases of Summarize: ReportPhases and the phases
// with a GitLab name, in time order. An install can have jobs of both.
var timelinePhases = []string{PhaseGitHubWebhook, PhaseGitLabWebhook, PhaseRunnerSwap, PhaseQueueTask, PhaseVMInsert, PhaseVMProvision,
	PhaseGuestBoot, PhaseRunnerRegister, PhaseRunnerStart, PhaseGitHubAssign, PhaseGitLabAssign, PhaseJob, PhaseVMDelete}

// GitLabPhases is the list of the phases of a GitLab job, in time order.
var GitLabPhases = []string{PhaseGitLabWebhook, PhaseQueueTask, PhaseVMInsert, PhaseVMProvision, PhaseGuestBoot,
	PhaseRunnerStart, PhaseGitLabAssign, PhaseJob, PhaseVMDelete}

// GitLabTimeline computes the phases of a GitLab job from the points.
// Registered is the gitlab-runner start (Guest.RunnerStart), Assigned the
// job start and Ended the job end. Swap does not apply.
func (p Points) GitLabTimeline() Timeline {
	p.Swap = false
	t := p.Timeline()
	rename := map[string]string{PhaseGitHubWebhook: PhaseGitLabWebhook, PhaseRunnerRegister: PhaseRunnerStart, PhaseGitHubAssign: PhaseGitLabAssign}
	for from, to := range rename {
		if v, ok := t.Phases[from]; ok {
			delete(t.Phases, from)
			t.Phases[to] = v
		}
	}
	re := func(list []string) []string {
		for i, n := range list {
			if to, ok := rename[n]; ok {
				list[i] = to
			}
		}
		return list
	}
	t.Missing, t.ClockSuspect = re(t.Missing), re(t.ClockSuspect)
	return t
}

// Skew is the clock difference that a phase can have. GitHub gives times
// in whole seconds, and the guest clock is not the controller clock. A
// phase from -Skew to 0 counts as 0. A phase below -Skew is not valid
// (for example a warm pool VM that booted before the job), and the
// timeline leaves it out.
const Skew = 2 * time.Second

// Points are the time points of one job. A zero time is not known.
type Points struct {
	Created    time.Time // GitHub created_at
	Webhook    time.Time // the queued webhook at the controller
	RunnerSwap time.Time // the swap check that started the launch; set in place of Webhook
	Launch     time.Time // the start of the launch task
	InsertDone time.Time // the provider start time of the VM (GCE lastStartTimestamp)
	Kernel     time.Time // the guest kernel start
	Agent      time.Time // the agent start
	Registered time.Time // the runner registration
	Assigned   time.Time // GitHub started_at
	Ended      time.Time // GitHub completed_at
	Deleted    time.Time // the delete call of the VM
	// Swap: the job ran on the VM of another job. Webhook, Launch,
	// InsertDone, Kernel, Agent and Registered are then the points of
	// that VM. Its phases from queue_task to runner_register are the
	// start of the runner that ran the job, so they stay. github_webhook
	// has no value: the webhook of the VM is the webhook of the other
	// job. github_assign starts at the registration or at Created, the
	// later one: the job cannot wait for a runner before it exists.
	Swap bool
}

// Timeline is the result for one job.
type Timeline struct {
	// Phases has the phases with both ends known, in milliseconds.
	Phases map[string]int64
	// Missing are the phases without a value, in the order of Phases.
	// With runner_swap, github_webhook is not missing: runner_swap has
	// the time from the job creation.
	Missing []string
	// ClockSuspect are the phases with both ends known and a value below
	// -Skew, in the order of Phases. They are also in Missing. Such a
	// phase tells that one clock (GitHub, the controller or the guest)
	// was wrong (observability gap review 4.1). vm_provision is not in
	// the list: a VM that resumes or that started before the job (a
	// pool VM) has a kernel start before its last start time, with no
	// clock fault.
	ClockSuspect []string
}

// Complete tells if the timeline has all phases.
func (t Timeline) Complete() bool { return len(t.Missing) == 0 }

// Timeline computes the phases from the points.
func (p Points) Timeline() Timeline {
	names, cause := Phases, p.Webhook
	if !p.RunnerSwap.IsZero() {
		cause = p.RunnerSwap
		if !p.Swap {
			names = append([]string{PhaseRunnerSwap}, Phases[1:]...)
		}
	}
	// When the insert is slow, GCE can write the start time of the VM after
	// the guest kernel started (measured 2026-12-25: 2 % of the amd64 jobs
	// and 10 % of the arm64 jobs). The VM exists when its kernel starts, so
	// the insert ends there. A kernel start before the launch is another
	// case: a VM that resumes or a pool VM.
	inserted := p.InsertDone
	if !p.Launch.IsZero() && p.Kernel.After(p.Launch) && p.Kernel.Before(inserted) {
		inserted = p.Kernel
	}
	ends := [][2]time.Time{
		{p.Created, cause}, {cause, p.Launch}, {p.Launch, inserted}, {inserted, p.Kernel},
		{p.Kernel, p.Agent}, {p.Agent, p.Registered}, {p.Registered, p.Assigned}, {p.Assigned, p.Ended},
		{p.Ended, p.Deleted},
	}
	if p.Swap {
		ends[0] = [2]time.Time{} // github_webhook: not known
		if p.Created.After(p.Registered) {
			ends[6][0] = p.Created
		}
	}
	t := Timeline{Phases: map[string]int64{}}
	for i, name := range names {
		a, b := ends[i][0], ends[i][1]
		d := b.Sub(a)
		if a.IsZero() || b.IsZero() || d < -Skew {
			t.Missing = append(t.Missing, name)
			if !a.IsZero() && !b.IsZero() && name != PhaseVMProvision {
				t.ClockSuspect = append(t.ClockSuspect, name)
			}
			continue
		}
		t.Phases[name] = max(d, 0).Milliseconds()
	}
	return t
}
