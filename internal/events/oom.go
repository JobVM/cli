// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

// OOMCause tells why the kernel stopped a process of a job (an OOM kill).
type OOMCause string

const (
	// OOMVMFull: the VM had no free memory. A larger VM helps.
	OOMVMFull OOMCause = "vm_full"
	// OOMLimit: the kernel log has each kill, and all were at a memory limit,
	// for example of a container. A larger VM does not help.
	OOMLimit OOMCause = "limit"
	// OOMLikelyLimit: the kernel log is not known, and the VM had free
	// memory in all samples. This is probable, not a fact: the memory can
	// fill between two samples.
	OOMLikelyLimit OOMCause = "likely_limit"
	// OOMUnknown: the data does not decide.
	OOMUnknown OOMCause = "unknown"
)

// VMFullPercent is the memory use of the VM (percent, without page cache)
// from which an OOM kill counts as a kill on a full VM, when the kernel
// log does not decide. In 18 measured jobs with a kill, the use was
// 92 % to 98 % on a full VM and 11 % to 15 % at a container limit. 80 % is
// also the limit of the right-sizing rules. A use below it proves nothing:
// the samples come each 5 s, and a process can fill a VM in 3 s.
const VMFullPercent = 80

// OOM is the data of the OOM kills of one job. 0: not known, or none.
type OOM struct {
	// Log: the agent read each kill of the job in the kernel log. Full is the
	// number of kills on a full VM in it. A Full above 0 is a fact, also
	// when the log is not complete.
	Log  bool
	Full int64
	// Kills and Limits are oom_kill and oom of memory.events of the job
	// cgroup, with the cgroups below it, from the eBPF plugin. A kill on a
	// full VM adds 1 to Kills only. A kill at a memory limit adds 1 to Kills
	// and 1 or more to Limits: "docker run --memory" with one process adds 1
	// to 4, a container with 8 processes adds more than 100. So Limits can
	// hide a kill on a full VM, and only Limits = 0 is a proof.
	Kills, Limits int64
	// UsedMB is the highest memory use of the VM in the samples, without
	// page cache, and TotalMB is the memory of the VM.
	UsedMB, TotalMB int64
}

// Cause is the one rule for the cause of an OOM kill. The first row that
// matches decides:
//
//	the kernel log has a kill on a full VM            vm_full
//	the kernel log has each kill, none on a full VM   limit
//	the plugin counts kills and no limit event        vm_full
//	no value for the memory use                       unknown
//	80 % or more of the VM memory in use              vm_full
//	all other data                                    likely_limit
//
// Rows 3 to 6 are for an agent that does not send the kernel log, and for a
// log that is not readable or not complete. They are also for a runner in a
// container (the home lab): ram= is a memory limit of the container there, so
// the log shows a limit when the container is full. They never give OOMLimit:
// a wrong OOMLimit stops the growth of ram=auto, and the job fails again.
//
// The size history of cpu=auto and ram=auto, the failure class, the optimizer
// and "jobvm logs" use the rule. The job summary has it in the shell
// (oom_cause in internal/agent/startup.sh); TestOOMCauseShell compares the
// two. See docs/job-summary.md, "The cause of an OOM kill".
func (o OOM) Cause() OOMCause {
	switch {
	case o.Full > 0:
		return OOMVMFull
	case o.Log:
		return OOMLimit
	case o.Kills > 0 && o.Limits == 0:
		return OOMVMFull
	case o.UsedMB <= 0 || o.TotalMB <= 0:
		return OOMUnknown
	case float64(o.UsedMB)*100 >= float64(o.TotalMB)*VMFullPercent:
		return OOMVMFull
	}
	return OOMLikelyLimit
}
