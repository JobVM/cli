// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package cost has the per-job cost estimate, the GitHub-hosted price
// table and the report of "jobvm cost". See the design notes,
// section 1. It has no cloud SDK imports.
package cost

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/provider"
)

// LogMessage is the message of the one log line per job. "jobvm cost"
// finds the lines by this text.
const LogMessage = "cost: job estimate"

// MinBilledSeconds is the minimum time that Compute Engine bills for a VM.
// Source: https://cloud.google.com/compute/vm-instance-pricing, "1-minute
// minimum", read 2026-11-21. Other providers are similar or bill less.
const MinBilledSeconds = 60

// Rate is the price data of one VM.
type Rate struct {
	VMHour     float64 // USD per hour of the machine (spot or on-demand, as used)
	DiskGBHour float64 // USD per GB-hour of the boot disk
	DiskGB     int
	// OnDemandVMHour is the on-demand price per hour of the machine. 0:
	// not known; an on-demand VM then uses VMHour.
	OnDemandVMHour float64
}

// Hourly returns the price per hour of the VM and its boot disk.
func (r Rate) Hourly() float64 { return r.VMHour + r.DiskGBHour*float64(r.DiskGB) }

// Estimate returns the list price of the VM for its life in seconds.
// It uses MinBilledSeconds. It returns 0 when the price is unknown.
func Estimate(r Rate, seconds float64) float64 {
	if seconds <= 0 || r.Hourly() <= 0 {
		return 0
	}
	return r.Hourly() * math.Max(seconds, MinBilledSeconds) / 3600
}

// BilledMinutes returns the minutes that GitHub bills for a job: each job
// is rounded up to the next whole minute.
func BilledMinutes(seconds float64) float64 {
	if seconds <= 0 {
		return 0
	}
	return math.Ceil(seconds / 60)
}

// Job is the data of one finished VM for the estimate.
type Job struct {
	JobID       int64
	VM          string
	Repo        string // owner/name
	Workflow    string
	MachineType string
	Family      string
	Region      string
	Arch        string // x64 or arm64
	CPU         int
	GPU         bool
	Spot        bool
	Rate        Rate
	// WorkflowName is the workflow name as GitHub gives it. Workflow is
	// its GCE label value.
	WorkflowName string
	WorkflowPath string  // provider.CostRecord.WorkflowPath
	StartSeconds float64 // provider.CostRecord.StartSeconds
	Created      time.Time
	Deleted      time.Time
	// Stopped is the power-off of a VM that was not live at the delete
	// (GCE lastStopTimestamp). Zero: the VM ran to the delete. GCE does
	// not bill the vCPU and memory of a TERMINATED VM, only its disks.
	// Thus the VM part of the estimate ends at Stopped, and the disk part
	// ends at Deleted. A time not after Created or not before Deleted
	// does not count.
	Stopped time.Time
	// JobSeconds is the job run time on GitHub (started to completed),
	// when known. The GitHub-hosted price uses it; else the VM life.
	JobSeconds float64
	// Unused is true for a VM that ran no job (an idle runner, the other
	// VM of a hedge pair). Its record has no GitHub-hosted price: a job
	// has that price once, in the record of the VM that ran it.
	Unused bool
	// Ran is the job that ran on the VM, when it is not the job above (a
	// runner swap). The workflow file and the times are then of this job.
	Ran *provider.CostJob
}

// Record computes the estimate of a job and the GitHub-hosted price for the same minutes.
func (j Job) Record() provider.CostRecord {
	secs := j.Deleted.Sub(j.Created).Seconds()
	if secs < 0 {
		secs = 0
	}
	run := secs
	if j.Stopped.After(j.Created) && j.Stopped.Before(j.Deleted) {
		run = j.Stopped.Sub(j.Created).Seconds()
	}
	ghSecs := j.JobSeconds
	if ghSecs <= 0 {
		ghSecs = run
	}
	rec := provider.CostRecord{
		Time: j.Deleted, VM: j.VM, Repo: j.Repo, Workflow: j.Workflow,
		MachineType: j.MachineType, Family: j.Family, Region: j.Region, Spot: j.Spot,
		Seconds: secs, USD: Estimate(j.Rate, secs), WorkflowName: j.WorkflowName,
	}
	od := j.Rate.OnDemandVMHour
	if od <= 0 && !j.Spot {
		od = j.Rate.VMHour
	}
	if od > 0 {
		rec.OnDemandUSD = Estimate(Rate{VMHour: od, DiskGBHour: j.Rate.DiskGBHour, DiskGB: j.Rate.DiskGB}, secs)
	}
	if run < secs {
		// The VM part to the power-off, the disk part to the delete. Each
		// part has the minimum billed time.
		rec.RunSeconds = run
		disk := Estimate(Rate{DiskGBHour: j.Rate.DiskGBHour, DiskGB: j.Rate.DiskGB}, secs)
		rec.USD = Estimate(Rate{VMHour: j.Rate.VMHour}, run) + disk
		if od > 0 {
			rec.OnDemandUSD = Estimate(Rate{VMHour: od}, run) + disk
		}
	}
	if j.JobID != 0 {
		rec.Job = strconv.FormatInt(j.JobID, 10)
	}
	if j.Unused {
		rec.Unused = true
		return rec
	}
	if x := j.Ran; x != nil {
		rec.MadeFor = &provider.CostJob{Job: rec.Job, Repo: rec.Repo, Workflow: rec.Workflow, WorkflowName: rec.WorkflowName}
		rec.Job, rec.Repo, rec.Workflow, rec.WorkflowName = x.Job, x.Repo, x.Workflow, x.WorkflowName
	}
	rec.WorkflowPath, rec.StartSeconds, rec.JobSeconds = j.WorkflowPath, max(j.StartSeconds, 0), max(j.JobSeconds, 0)
	if p, ok := GitHubPerMinute(j.Arch, j.CPU, j.GPU); ok {
		rec.GitHubMinutes = BilledMinutes(ghSecs)
		rec.GitHubUSD = rec.GitHubMinutes * p
	}
	return rec
}

// LogArgs returns the slog key-value pairs of the "cost: job estimate" line.
// FromFields reads them back. After a runner swap, "job", "repo" and the
// workflow stay those of the VM labels, and the fields "ran_*" have all facts
// of the job that ran: no field names a fact of the other job.
func LogArgs(r provider.CostRecord, hourly float64) []any {
	var ran []any
	if r.MadeFor != nil {
		ran = []any{"ran_job", r.Job, "ran_repo", r.Repo, "ran_workflow", r.Workflow, "ran_workflow_name", r.WorkflowName,
			"ran_workflow_path", r.WorkflowPath, "ran_start_seconds", round(r.StartSeconds, 1), "ran_job_seconds", round(r.JobSeconds, 1)}
		r = r.ByMadeFor()
	}
	return append([]any{
		"job", r.Job, "vm", r.VM, "repo", r.Repo, "workflow", r.Workflow,
		"machine_type", r.MachineType, "family", r.Family, "region", r.Region,
		"spot", r.Spot, "seconds", round(r.Seconds, 1), "run_seconds", round(r.RunSeconds, 1), "usd", round(r.USD, 6),
		"hourly_usd", round(hourly, 6),
		"github_minutes", r.GitHubMinutes, "github_usd", round(r.GitHubUSD, 6),
		"unused", r.Unused, "on_demand_usd", round(r.OnDemandUSD, 6), "workflow_name", r.WorkflowName,
		"workflow_path", r.WorkflowPath, "start_seconds", round(r.StartSeconds, 1), "job_seconds", round(r.JobSeconds, 1),
	}, ran...)
}

func round(v float64, digits int) float64 {
	p := math.Pow(10, float64(digits))
	return math.Round(v*p) / p
}

// FromFields reads a cost record from the JSON fields of a log line (for
// example the Cloud Logging jsonPayload). ok is false when the line is not
// a cost line.
func FromFields(t time.Time, f map[string]any) (provider.CostRecord, bool) {
	if msg, _ := f["message"].(string); msg != "" && msg != LogMessage {
		return provider.CostRecord{}, false
	}
	if msg, _ := f["msg"].(string); msg != "" && msg != LogMessage {
		return provider.CostRecord{}, false
	}
	if _, ok := f["usd"]; !ok {
		return provider.CostRecord{}, false
	}
	r := provider.CostRecord{
		Time: t, Job: str(f["job"]), VM: str(f["vm"]), Repo: str(f["repo"]), Workflow: str(f["workflow"]),
		MachineType: str(f["machine_type"]), Family: str(f["family"]), Region: str(f["region"]),
		Spot: str(f["spot"]) == "true", Seconds: num(f["seconds"]), RunSeconds: num(f["run_seconds"]), USD: num(f["usd"]),
		GitHubMinutes: num(f["github_minutes"]), GitHubUSD: num(f["github_usd"]),
		Unused: str(f["unused"]) == "true", OnDemandUSD: num(f["on_demand_usd"]),
		WorkflowName: str(f["workflow_name"]), WorkflowPath: str(f["workflow_path"]),
		StartSeconds: num(f["start_seconds"]), JobSeconds: num(f["job_seconds"]),
	}
	if repo := str(f["ran_repo"]); repo != "" {
		r.MadeFor = &provider.CostJob{Job: r.Job, Repo: r.Repo, Workflow: r.Workflow, WorkflowName: r.WorkflowName}
		r.Job, r.Repo, r.Workflow, r.WorkflowName = str(f["ran_job"]), repo, str(f["ran_workflow"]), str(f["ran_workflow_name"])
		r.WorkflowPath, r.StartSeconds, r.JobSeconds = str(f["ran_workflow_path"]), num(f["ran_start_seconds"]), num(f["ran_job_seconds"])
	}
	return r, true
}

// RanOn tells which job ran on a VM, from the events that a reader has in
// memory. A cost line of a controller before the fields "ran_*" names only the
// job that the VM was made for.
type RanOn map[string]string // VM name: job ID; "": two jobs name the VM

// Add notes that the job ran on the VM.
func (x RanOn) Add(vm, job string) {
	if vm == "" || job == "" || job == "0" {
		return
	}
	if old, ok := x[vm]; ok && old != job {
		job = ""
	}
	x[vm] = job
}

// Job is the job that gets the cost of the record.
func (x RanOn) Job(r provider.CostRecord) string {
	if r.Unused || r.MadeFor != nil || x[r.VM] == "" {
		return r.Job
	}
	return x[r.VM]
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return fmt.Sprint(v)
}

func num(v any) float64 {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0
		}
		return x
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0
		}
		return f
	}
	return 0
}
