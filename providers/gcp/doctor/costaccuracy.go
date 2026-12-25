// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The doctor check gcp.cost-accuracy: the per-job estimate against the
// real cost of the billing export view (terraform/cost_view.tf), per UTC
// day. See docs/cost-reporting.md.

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"math"
	"time"

	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/provider"
)

// AccuracyDays is the period of the doctor check gcp.cost-accuracy.
const AccuracyDays = 8

// costAccuracy compares the per-job estimate with the real cost of the
// billing export view (JOBVM_BILLING_VIEW, Terraform billing_export_table).
// Only settled jobs count: jobs that ended at least cost.DefaultSettle
// before the newest export. It warns when the estimate is off by more
// than cost.ErrorWarn. It never fails: the estimate is a report, not a
// control.
func (c *Checker) costAccuracy(ctx context.Context) provider.Result {
	view := c.F.Get("JOBVM_BILLING_VIEW", "")
	if view == "" {
		if c.F.Service == nil {
			return skip("controller env unknown")
		}
		return skip("no view of the real cost per job (Terraform billing_export_dataset and billing_export_table)")
	}
	now := c.now()
	q := provider.CostQuery{Name: c.F.Name, Project: c.F.Project, Region: c.F.Region,
		Since: now.Add(-AccuracyDays * 24 * time.Hour), BillingView: view,
		EventOrigin: c.origin(ctx).Clause()}
	src := &CostSource{API: c.API}
	real, err := src.RealCosts(ctx, q)
	if err != nil {
		r := c.apiErr("real cost view", err)
		if r.Status == provider.Fail {
			r.Status = provider.Warn
		}
		return r
	}
	recs, err := src.Estimates(ctx, q)
	if err != nil {
		r := c.apiErr("cost lines", err)
		if r.Status == provider.Fail {
			r.Status = provider.Warn
		}
		return r
	}
	rep, err := cost.BuildReal(recs, real, cost.ByDay, "", q.Since, now, 0)
	if err != nil {
		return warn("run `jobvm cost --real` for the detail, and check the billing export (gcp.billing-export)", "%v", err)
	}
	return AccuracyResult(rep)
}

// AccuracyResult turns a real cost report by day into the doctor result.
func AccuracyResult(rep cost.RealReport) provider.Result {
	var res provider.Result
	t := rep.Total
	switch {
	case rep.LastExport.IsZero():
		res = warn("wait: the billing export is late (hours to a day); check gcp.billing-export",
			"no billing rows of JobVM VMs in %d days", AccuracyDays)
	case t.Jobs == 0:
		res = skip("no settled jobs yet: %d pending, newest export %s ago (the export is hours to a day late)",
			t.Pending, rep.Lag().Round(time.Minute))
	case t.Error != nil && math.Abs(*t.Error) > cost.ErrorWarn:
		res = warn(docsurl.Links("compare the prices (docs/prices-update.md) and the items that the estimate leaves out (external IP, egress, NAT, GPUs; docs/cost-reporting.md)"),
			"the estimate is off by %s over %d jobs (estimate %.2f USD, real %.2f USD)", cost.PctText(t.Error), t.Jobs, t.EstimateUSD, t.RealUSD)
	default:
		res = pass("estimate error %s over %d jobs in %d days (estimate %.2f USD, real %.2f USD)",
			cost.PctText(t.Error), t.Jobs, AccuracyDays, t.EstimateUSD, t.RealUSD)
	}
	if !rep.LastExport.IsZero() {
		res.Details = append(res.Details, fmt.Sprintf("newest export row %s (%s ago); jobs that ended after %s are pending",
			rep.LastExport.UTC().Format("2006-01-02 15:04"), rep.Lag().Round(time.Minute), rep.Cutoff.UTC().Format("2006-01-02 15:04")))
	}
	for _, r := range rep.Rows {
		res.Details = append(res.Details, fmt.Sprintf("%s: %d jobs, estimate %.4f USD, real %.4f USD, error %s, pending %d, no billing %d, billing only %.4f USD",
			r.Key, r.Jobs, r.EstimateUSD, r.RealUSD, cost.PctText(r.Error), r.Pending, r.NoBilling, r.BillingOnly))
	}
	res.Details = append(res.Details, rep.Notes...)
	return res
}
