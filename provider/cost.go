// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The cost ports of the jobvm CLI ("jobvm cost"). A provider reads the
// per-job cost lines of the controller from its log store, and the real
// cost from its billing export. Both are optional. They have no cloud SDK
// imports here; see the design notes.

import (
	"context"
	"fmt"
	"time"
)

// KindCost is the component kind of the cost sources (jobvm cost).
const KindCost Kind = "cost"

// LabelJob is the label key of the GitHub job ID on a runner VM and on its
// disks. The billing export copies resource labels, so the real cost of
// one job is the sum of the rows with this label (docs/cost-reporting.md).
// The value is the decimal job ID: a valid label value (63 characters at
// most, digits only).
const LabelJob = "jobvm-job"

// CostRecord is one "cost: job estimate" log line of the controller.
type CostRecord struct {
	Time time.Time `json:"time"`
	// Job, Repo and the workflow are of the job that ran on the VM. For a VM
	// that ran no job, they are of the job that the VM was made for.
	Job         string  `json:"job,omitempty"` // GitHub job ID; empty for a VM without a job
	VM          string  `json:"vm,omitempty"`
	Repo        string  `json:"repo"` // owner/name
	Workflow    string  `json:"workflow"`
	MachineType string  `json:"machine_type"`
	Family      string  `json:"family,omitempty"`
	Region      string  `json:"region,omitempty"`
	Spot        bool    `json:"spot"`
	Seconds     float64 `json:"seconds"` // VM life, create to delete
	// RunSeconds is the run time of a VM that powered off before its
	// delete: create to the power-off. The VM part of USD ends there, and
	// the disk part ends at the delete. 0: the VM ran to the delete.
	RunSeconds    float64 `json:"run_seconds,omitempty"`
	USD           float64 `json:"usd"` // list price estimate
	GitHubMinutes float64 `json:"github_minutes"`
	GitHubUSD     float64 `json:"github_usd"` // GitHub-hosted price for the same minutes; 0 when no equivalent
	// Unused is true for a VM that ran no job: the other VM of a hedge
	// pair that the cleanup of the job deleted (row 5 of
	// the design notes). The record has the VM cost, but no
	// GitHub-hosted price: the record of the job VM has it.
	Unused bool `json:"unused,omitempty"`
	// OnDemandUSD is the list price estimate of the same VM life at the
	// on-demand price (the VM part; the disk part is the same). For an
	// on-demand VM it is USD. 0: not known (a spot VM of an older
	// controller, or no on-demand price).
	OnDemandUSD float64 `json:"on_demand_usd,omitempty"`
	// WorkflowName is the workflow name as GitHub gives it. Workflow is
	// the GCE label value of it (lowercase, [a-z0-9_-], 63 characters at
	// most), the value of the billing export label. Empty: not known.
	WorkflowName string `json:"workflow_name,omitempty"`
	// WorkflowPath is the workflow file of the run
	// (".github/workflows/ci.yml"), when the controller knew it without a
	// call. A workflow with run-name has another WorkflowName in each run.
	WorkflowPath string `json:"workflow_path,omitempty"`
	// StartSeconds is the time from the job creation to the job start, and
	// JobSeconds the time from the job start to the job end. 0: not known (a
	// controller before these fields, or a VM with no job).
	StartSeconds float64 `json:"start_seconds,omitempty"`
	JobSeconds   float64 `json:"job_seconds,omitempty"`
	// MadeFor is the job that the controller made the VM for, when another
	// job ran on the VM (a runner swap). Nil: the same job. The labels of the
	// VM, and so the billing export, name this job. It is not in the JSON: a
	// reader with an exclude list must not see its repository.
	MadeFor *CostJob `json:"-"`
}

// CostJob names a job in a cost record. The fields are those of CostRecord.
type CostJob struct{ Job, Repo, Workflow, WorkflowName string }

// ByMadeFor is the record under the job that the VM was made for, as the
// billing export has it. It has the cost of the VM. The workflow file and
// the times are of the job that ran, so it does not have them.
func (r CostRecord) ByMadeFor() CostRecord {
	if m := r.MadeFor; m != nil {
		r.Job, r.Repo, r.Workflow, r.WorkflowName, r.MadeFor = m.Job, m.Repo, m.Workflow, m.WorkflowName, nil
		r.WorkflowPath, r.StartSeconds, r.JobSeconds = "", 0, 0
	}
	return r
}

// BillingRow is the real cost of one group from a billing export.
type BillingRow struct {
	Day      string  `json:"day"` // YYYY-MM-DD (UTC)
	Repo     string  `json:"repo"`
	Workflow string  `json:"workflow"`
	USD      float64 `json:"usd"` // cost plus credits (credits are negative)
	Currency string  `json:"currency"`
}

// RealCost is the real cost of one job from the billing export: the sum
// of the rows of the VM and its disks with the label LabelJob.
type RealCost struct {
	Job      string    `json:"job"`  // GitHub job ID; empty: resources without the job label
	Repo     string    `json:"repo"` // owner/name in the label form
	Workflow string    `json:"workflow"`
	Start    time.Time `json:"start"` // the first usage hour
	End      time.Time `json:"end"`   // the end of the last usage hour
	USD      float64   `json:"usd"`   // cost plus credits, converted to USD with the rate of the export
	Net      float64   `json:"net"`   // cost plus credits in Currency
	Currency string    `json:"currency"`
	// LastExport is the newest export time of the rows of this job.
	LastExport time.Time `json:"last_export"`
}

// CostQuery selects the data of one install.
type CostQuery struct {
	Name    string // install name (the Terraform name variable)
	Project string
	Region  string
	Since   time.Time
	Repo    string // owner/name; empty means all
	// BillingTable is the billing export table (project.dataset.table).
	// Empty: no billing data.
	BillingTable string
	// BillingView is the BigQuery view of the real cost per job
	// (project.dataset.view, Terraform billing_export_table). Empty: no
	// real cost per job.
	BillingView string
	// EventOrigin is the part of the log filter that selects the lines
	// that the controller wrote (docs/events.md, "Origin of an event").
	// Empty: all lines.
	EventOrigin string
}

// CostSource reads the cost data of one install.
type CostSource interface {
	// Estimates returns the per-job estimate lines since q.Since.
	Estimates(ctx context.Context, q CostQuery) ([]CostRecord, error)
}

// PartCostSource is the optional port of a source with a limit of lines.
type PartCostSource interface {
	// DataFrom is the time from which the last call of Estimates has all lines.
	// Zero: it has the full period.
	DataFrom() time.Time
}

// BillingSource is the optional port for the real cost from a billing export.
type BillingSource interface {
	Billing(ctx context.Context, q CostQuery) ([]BillingRow, error)
}

// RealCostSource is the optional port for the real cost per job.
type RealCostSource interface {
	RealCosts(ctx context.Context, q CostQuery) ([]RealCost, error)
}

// CostFactory makes the cost source of a provider for the CLI.
type CostFactory func(ctx context.Context, project string) (CostSource, error)

// RegisterCost adds the cost source of a provider. Providers call it in init().
func RegisterCost(name string, f CostFactory) { Register(KindCost, name, f) }

// NewCost returns the cost source of a provider.
func NewCost(ctx context.Context, name, project string) (CostSource, error) {
	f, err := Lookup(KindCost, name)
	if err != nil {
		return nil, fmt.Errorf("provider: no cost source for %q (have %v)", name, Names(KindCost))
	}
	return f.(CostFactory)(ctx, project)
}
