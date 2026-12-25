// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

// The memory guard of a smaller VM. A VM that is too small stops a job (an
// OOM kill), and that costs more than the saving. So a suggestion must hold
// the highest peak of all runs in the period, not only the p95. An OOM kill
// in the period stops a suggestion with the memory of that VM or less.

import (
	"fmt"
	"strconv"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/plural"
)

// MaxMem: the highest peak memory of all jobs of the period must be at most
// this share of the memory of the suggested shape.
const MaxMem = 0.90

// Kill is a job whose processes the kernel stopped because the VM had no
// free memory. A kill at a memory limit inside the job (events.OOMLimit) and
// a kill of a process outside the job do not count: a larger VM does not help.
type Kill struct {
	At                      time.Time
	Start                   time.Time // zero: not known
	ID                      string    // the job and its attempt; "": not known
	Repo, Workflow, JobName string
	WorkflowPath            string
	MachineType             string
	MemTotalMB              int64 // 0: not known
}

// KillEvents are the events that KillOf reads.
var KillEvents = []events.Name{events.JobUsage, events.JobFailure}

// KillDetails are the details that KillOf reads.
var KillDetails = []string{"oom_kills", "oom_cause", "oom_victim_outside", "workflow_path", "mem_total_mb", "job_ms"}

// KillOf reads a Kill from a job.failure or a sampled job.usage event.
func KillOf(r events.Record) (Kill, bool) {
	oom := false
	switch events.Name(r.Event) {
	case events.JobFailure:
		oom = r.Reason == string(events.OOMKill) || number(r.Details["oom_kills"]) > 0
	case events.JobUsage:
		oom = r.Reason == string(events.Sampled) && number(r.Details["oom_kills"]) > 0
	}
	outside := r.Details["oom_victim_outside"]
	if cause, _ := r.Details["oom_cause"].(string); !oom || cause == string(events.OOMLimit) || outside == true || outside == "true" {
		return Kill{}, false
	}
	k := Kill{At: r.Time, Repo: r.Repo, Workflow: r.Workflow, JobName: r.JobName, WorkflowPath: WorkflowPath(r), MachineType: r.Machine,
		MemTotalMB: number(r.Details["mem_total_mb"]), Start: startOf(r.Time, number(r.Details["job_ms"]))}
	if r.JobID != "" {
		k.ID = r.JobID + "/" + strconv.Itoa(max(r.Attempt, 1))
	}
	return k, true
}

func number(v any) int64 {
	switch v := v.(type) {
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

// startOf is the start of a job that ended at end and ran for ms.
func startOf(end time.Time, ms int64) time.Time {
	if end.IsZero() || ms <= 0 {
		return end
	}
	return end.Add(-time.Duration(ms) * time.Millisecond)
}

// memUse is the memory use of a group for the guard, from all its jobs in the
// period: also those that the scale to 30 days does not count.
type memUse struct {
	p95, max float64 // MiB
	kills    []Kill
}

// holds tells if a VM with this memory holds the use. The use of the p95
// needs more headroom than the highest peak.
func (m memUse) holds(mb float64) bool { return m.p95 <= TargetMem*mb && m.safe(mb) }

// safe is the guard only.
func (m memUse) safe(mb float64) bool { return m.max <= MaxMem*mb && !m.killed(mb) }

// killed tells that a VM with at least this memory had an OOM kill. The
// memory that a guest sees is not the same share of the nominal value on each
// size, so a VM with 10 % less counts too.
func (m memUse) killed(mb float64) bool {
	for _, k := range m.kills {
		if k.MemTotalMB <= 0 || float64(k.MemTotalMB) >= 0.9*mb {
			return true
		}
	}
	return false
}

// BeforeText is the warning for the data before a change marker: the
// suggestion does not use it, and a reader must know it.
func BeforeText(kills int, before, after float64) string {
	peak := fmt.Sprintf("a run needed %.1f GB of memory", before/1024)
	switch oom := plural.N(kills, "OOM kill", "OOM kills"); {
	case kills > 0 && before > after:
		return fmt.Sprintf("before the marker, the job had %s, and %s", oom, peak)
	case kills > 0:
		return "before the marker, the job had " + oom
	case before > after:
		return "before the marker, " + peak
	}
	return ""
}
