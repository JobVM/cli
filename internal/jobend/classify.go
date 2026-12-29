// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"strings"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// Class is the failure class of a failed or cancelled job. It is also the
// reason of the event job.failure and the label of
// jobvm_job_failures_total.
type Class string

// The infrastructure classes.
const (
	RunnerLost     Class = "runner_lost"      // the VM stopped during the job (lost VM check)
	RunnerCrashed  Class = "runner_crashed"   // the GitHub runner program stopped before the job ended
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
var Classes = []Class{RunnerLost, RunnerCrashed, Preempted, VMNeverStarted, BootFailure, OOMKill, DiskFull, NetworkGitHub, MaxHours, JobFault, Cancelled}

// Infra tells if the class is an infrastructure failure.
func (c Class) Infra() bool {
	switch c {
	case RunnerLost, RunnerCrashed, Preempted, VMNeverStarted, BootFailure, OOMKill, DiskFull, NetworkGitHub, MaxHours:
		return true
	}
	return false
}

// Cause tells who can correct a failure.
type Cause string

const (
	// CauseInfra: JobVM, the cloud or GitHub stopped the job. A new run can pass.
	CauseInfra Cause = "infrastructure"
	// CauseVMSize: the memory or the disk of the VM was full. A new run
	// fails again: a label with more memory or disk corrects it.
	CauseVMSize Cause = "vm_size"
	// CauseJob: the job failed by itself, also at a memory limit that the
	// job set, for example for a container.
	CauseJob Cause = "job"
	// CauseCancelled: a person or a workflow rule stopped the job.
	CauseCancelled Cause = "cancelled"
)

// CauseText are the words of the causes.
var CauseText = map[Cause]string{CauseInfra: "infrastructure", CauseVMSize: "VM size", CauseJob: "job", CauseCancelled: "cancelled"}

// CauseOf is the cause of a class. oomCause is details.oom_cause of the
// event job.failure ("": not known). Infra does not change: the event, the
// metric and the alert infra_failures count oom_kill and disk_full as
// infrastructure (docs/start-time.md, "Failure classes").
func CauseOf(c Class, oomCause string) Cause {
	switch {
	case c == OOMKill && (oomCause == string(events.OOMLimit) || oomCause == string(events.OOMLikelyLimit)):
		return CauseJob // the VM had free memory: a larger VM does not help
	case c == OOMKill, c == DiskFull:
		return CauseVMSize
	case c == Cancelled:
		return CauseCancelled
	case c.Infra():
		return CauseInfra
	}
	return CauseJob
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

// networkWords are the words of an error shape (ErrSig.Shape) that tell
// about a connection. A word that is not in ErrSigWords or ErrSigTypes
// never comes in a shape. "timeout" and "access" are not here: many
// tests and file errors have them.
var networkWords = wordSet(`connect connection eai_again econnrefused econnreset ehostunreach enetunreach
	enotfound etimedout getaddrinfo handshake network resolve resolving socket tcp unreachable
	connectionerror connectionrefusederror connectionreseterror connecttimeouterror httpsconnectionpool
	maxretryerror newconnectionerror readtimeouterror socketexception sockettimeoutexception`)

// networkPhrases are parts of a shape in lower case that tell about a
// connection, with words that alone do not.
var networkPhrases = []string{
	"unable to access <s>", "rpc failed", "early eof", "hung up", // git
	"fetch failed", "failed to fetch", // Node.js, apt
	"operation timed out", "failure in name resolution",
}

// aboutNetwork tells if the first error line of the failed step can be a
// network error. An unknown signature (no python3, not GCE) gives true.
func (e ErrSig) aboutNetwork() bool {
	if e.Sig == "" {
		return true
	}
	shape := strings.ToLower(e.Shape)
	for _, p := range networkPhrases {
		if strings.Contains(shape, p) {
			return true
		}
	}
	for _, w := range shapeToken.FindAllString(shape, -1) {
		if networkWords[w] {
			return true
		}
	}
	return false
}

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

// vmOOM tells if the kernel killed a process and the cause can be a full VM. A
// kill at a memory limit of a container is a fault of the job, not of the VM.
func (g Guest) vmOOM() bool {
	return g.OOMKills > 0 && g.OOMCause() != events.OOMLimit
}

// The exit codes of a program that signal 9 or signal 11 stopped. A full disk
// causes none of them: the program then stops with an error (1) or an abort
// (134). A full memory causes signal 9, not signal 11.
const (
	exitKill     = 137
	exitSegfault = 139
)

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
// Thus "cancelled" wins over Preempted, MaxHours, RunnerCrashed,
// RunnerLost and the guest signals: the job ends "cancelled" with no loss
// too. The cleanup does not re-run a cancelled job as preempted
// (server/preempt.go).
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
	case in.Guest.RunnerCrashed && in.Guest.RunnerCrashCode != exitSegfault && in.Guest.vmOOM():
		return OOMKill
	case in.Guest.RunnerCrashed && in.Guest.RunnerCrashCode != exitSegfault && in.Guest.RunnerCrashCode != exitKill && in.Guest.DiskFull():
		return DiskFull
	// Before RunnerLost: after a crash the agent powers the VM off, and the
	// lost VM check then finds a busy runner on a stopped VM.
	case in.Guest.RunnerCrashed:
		return RunnerCrashed
	case in.RunnerLost:
		return RunnerLost
	case in.Guest.vmOOM():
		return OOMKill
	case in.Guest.DiskFull():
		return DiskFull
	case in.Guest.NetErrors > 0:
		return NetworkGitHub
	case in.Guest.GitHubConnFails >= GitHubConnFailMin && in.Guest.Err.aboutNetwork():
		// Failed connections are normal background: a job with a failed
		// test had 3 of them (a production install, 2026-12). So the error of
		// the failed step must agree.
		return NetworkGitHub
	}
	return JobFault
}
