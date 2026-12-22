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
	Time        time.Time `json:"time"`
	Job         string    `json:"job,omitempty"` // GitHub job ID; empty for a VM without a job
	VM          string    `json:"vm,omitempty"`
	Repo        string    `json:"repo"` // owner/name
	Workflow    string    `json:"workflow"`
	MachineType string    `json:"machine_type"`
	Family      string    `json:"family,omitempty"`
	Region      string    `json:"region,omitempty"`
	Spot        bool      `json:"spot"`
	Seconds     float64   `json:"seconds"` // VM life, create to delete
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
	// EventOrigin and EventOriginSince select the log lines that the
	// controller wrote (docs/events.md, "Origin of an event"). Empty: all
	// lines.
	EventOrigin      string
	EventOriginSince time.Time
}

// CostSource reads the cost data of one install.
type CostSource interface {
	// Estimates returns the per-job estimate lines since q.Since.
	Estimates(ctx context.Context, q CostQuery) ([]CostRecord, error)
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
