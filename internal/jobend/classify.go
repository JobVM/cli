// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import "time"

// Class is the failure class of a failed or cancelled job. It is also the
// reason of the event job.failure and the label of
// jobvm_job_failures_total.
type Class string

// The infrastructure classes.
const (
	RunnerLost     Class = "runner_lost"      // the VM stopped during the job (lost VM check)
	Preempted      Class = "preempted"        // the provider took the spot VM back
	VMNeverStarted Class = "vm_never_started" // the job ended with no runner
	BootFailure    Class = "boot_failure"     // no runner, and a VM of the job had a known boot failure signature
	OOMKill        Class = "oom_kill"         // the kernel killed a process (out of memory)
	DiskFull       Class = "disk_full"        // no space left on a job file system
	NetworkGitHub  Class = "network_github"   // the runner or the job could not reach GitHub
	MaxHours       Class = "max_hours"        // the VM reached its max-hours limit
)

// The job (user) classes.
const (
	JobFault  Class = "job"       // the job failed by itself (a step failed, a timeout of the workflow)
	Cancelled Class = "cancelled" // a user or a workflow rule cancelled the job
)

// Classes is the list of the classes: the infrastructure classes first.
var Classes = []Class{RunnerLost, Preempted, VMNeverStarted, BootFailure, OOMKill, DiskFull, NetworkGitHub, MaxHours, JobFault, Cancelled}

// Infra tells if the class is an infrastructure failure.
func (c Class) Infra() bool {
	switch c {
	case RunnerLost, Preempted, VMNeverStarted, BootFailure, OOMKill, DiskFull, NetworkGitHub, MaxHours:
		return true
	}
	return false
}

// Failed tells if a GitHub conclusion is a failed or cancelled job.
// success, skipped and neutral are not failures.
func Failed(conclusion string) bool {
	switch conclusion {
	case "failure", "cancelled", "timed_out", "startup_failure":
		return true
	}
	return false
}

// NoRunnerExpiry is the time after which GitHub ends a job that no runner
// took (24 h). A cancelled job without a runner that waited this long is
// vm_never_started, not a user cancel.
const NoRunnerExpiry = 23 * time.Hour

// GitHubConnFailMin is the count of failed TCP connections to GitHub
// hosts (eBPF summary) that gives network_github. One failed connection
// with a good retry is normal on a new VM. The agent and the plugin do
// not count a connect that lost a race to another connect (docs/start-time.md,
// "The ghfail count").
const GitHubConnFailMin = 3

// Input is the evidence for one failed job.
type Input struct {
	Conclusion string
	// HadRunner: a runner of this install took the job.
	HadRunner bool
	// FailRunner: the job ran on a fail runner (a label error; the job
	// fails on purpose).
	FailRunner bool
	// Waited is created_at to completed_at of a job with no runner.
	Waited time.Duration
	// Preempted: the provider preempted the VM.
	Preempted bool
	// RunnerLost: the lost VM check removed the registration of a busy
	// runner on a stopped VM.
	RunnerLost bool
	// BootFailure: the janitor replaced a VM of the job for a known boot
	// failure signature (internal/bootsig).
	BootFailure bool
	// MaxHours: the VM reached its max-hours limit during the job.
	MaxHours bool
	// Guest are the guest facts of the VM.
	Guest Guest
}

// Classify returns the class of a failed or cancelled job. The order
// decides when there is more than one signal: a cancel first, then a
// stop of the VM, then the guest signals, then the job.
//
// A job that a runner took ends "cancelled" only after a cancel request:
// a person, or a workflow rule (concurrency). A lost runner with no
// cancel ends "failure" about 9 to 10 min after the loss (6 of 6 jobs on
// GCE: a GCE stop, a power-off, a kill of the runner). A spot notice
// stops the runner, and GitHub ends the job "failure" too. With a cancel,
// the job ended "cancelled" 5 min after the cancel, also when its runner
// was lost (2 of 2) (a study).
// Thus "cancelled" wins over Preempted, MaxHours, RunnerLost and the
// guest signals: the job ends "cancelled" with no loss too. The cleanup
// does not re-run a cancelled job as preempted (server/preempt.go).
func Classify(in Input) Class {
	switch {
	case !in.HadRunner:
		if in.Conclusion == "cancelled" && in.Waited < NoRunnerExpiry {
			return Cancelled
		}
		if in.BootFailure {
			return BootFailure
		}
		return VMNeverStarted
	case in.FailRunner && in.BootFailure:
		return BootFailure // the VMs refused the job (server/bootrefusal.go)
	case in.FailRunner:
		return JobFault
	case in.Conclusion == "cancelled":
		return Cancelled
	case in.Preempted || in.Guest.Preempt:
		return Preempted
	case in.MaxHours:
		return MaxHours
	case in.RunnerLost:
		return RunnerLost
	case in.Guest.OOMKills > 0:
		return OOMKill
	case in.Guest.DiskFull():
		return DiskFull
	case in.Guest.NetErrors > 0 || in.Guest.GitHubConnFails >= GitHubConnFailMin:
		return NetworkGitHub
	}
	return JobFault
}
