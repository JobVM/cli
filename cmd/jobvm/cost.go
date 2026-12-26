// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// newCostSource makes the cost source of a provider. Tests replace it.
var newCostSource = provider.NewCost

// costOrigin reads the event origin of the install. Tests replace it.
// With no credentials, newCostSource gives the error.
var costOrigin = func(ctx context.Context, c common) gcpdoctor.Origin {
	api, err := gcpdoctor.NewHTTPAPI(ctx, c.project)
	if err != nil {
		return gcpdoctor.Origin{}
	}
	return readOrigin(ctx, api, c)
}

// billingView finds the view of the real cost per job of the install:
// the env JOBVM_BILLING_VIEW of the controller (Terraform
// billing_export_table). Tests replace it.
var billingView = func(ctx context.Context, c common) (string, error) {
	if c.provider != "gcp" {
		return "", fmt.Errorf("--real: give --billing-view (provider %s)", c.provider)
	}
	api, err := gcpdoctor.NewHTTPAPI(ctx, c.project)
	if err != nil {
		return "", err
	}
	f := gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
	if f.Service == nil {
		return "", fmt.Errorf("--real: controller service %s-controller not found (%v); give --billing-view", c.name, f.ServiceErr)
	}
	v := f.Get("JOBVM_BILLING_VIEW", "")
	if v == "" {
		return "", errors.New(docsurl.Links("--real: the controller has no JOBVM_BILLING_VIEW: set billing_export_dataset and billing_export_table in Terraform (docs/cost-reporting.md), or give --billing-view"))
	}
	return v, nil
}

// costCmd is "jobvm cost": the cost report from the per-job estimate lines
// and, with --billing-table, the real cost from the billing export.
func costCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("cost", flag.ContinueOnError)
	var c common
	c.bind(fs)
	since := fs.String("since", "7d", "period: days (7d) or a duration (36h)")
	by := fs.String("by", cost.ByRepo, "group by repo, workflow or day (with --real also job)")
	asJSON := fs.Bool("json", false, "print JSON")
	table := fs.String("billing-table", "", "billing export table project.dataset.table for the real cost (gcp: BigQuery)")
	real := fs.Bool("real", false, "real cost per job from the billing export view, against the estimate (--by repo, workflow, day or job)")
	view := fs.String("billing-view", "", "--real: the view project.dataset.view (default: JOBVM_BILLING_VIEW of the controller)")
	settle := fs.Duration("settle", cost.DefaultSettle, "--real: a job counts after the newest export is this much later than its end")
	if err := parseFlags(fs, args, out, costUsage); err != nil {
		return 2, err
	}
	if *real && *table != "" {
		return 2, errors.New("--real and --billing-table: give one")
	}
	if *by == cost.ByJob && !*real {
		return 2, errors.New("--by job needs --real")
	}
	if len(c.repos) > 1 {
		return 2, errors.New("--repo: give one repository")
	}
	d, err := cost.ParseSince(*since)
	if err != nil {
		return 2, err
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	now := time.Now()
	q := provider.CostQuery{Name: c.name, Project: c.project, Region: c.region, Since: now.Add(-d), BillingTable: *table}
	if len(c.repos) == 1 {
		q.Repo = c.repos[0]
	}
	if *real && *view == "" {
		if *view, err = billingView(ctx, c); err != nil {
			return 2, err
		}
	}
	var origin func() gcpdoctor.Origin
	if c.provider == "gcp" {
		setFaster(ctx, c.cmd(`Faster, for full UTC days and with the console on: `+costReportFor(d, *by, q.Repo)))
		origin = sync.OnceValue(func() gcpdoctor.Origin { return costOrigin(ctx, c) })
	}
	src, err := newCostSource(ctx, c.provider, c.project)
	if err != nil {
		return 2, err
	}
	if s, ok := src.(*gcpdoctor.CostSource); ok && origin != nil {
		s.Origin = origin
		go origin()
	} else if origin != nil {
		q.EventOrigin = origin().Clause()
	}
	if *real {
		q.BillingView = *view
		setFaster(ctx, "")
		return printRealCost(ctx, src, q, *by, *settle, *asJSON, out, now)
	}
	return printCost(ctx, src, q, *by, *asJSON, out, now)
}

// costReportFor is the command "jobvm cost report" for the period nearest to d,
// with the same groups. The page Cost has the data ready.
func costReportFor(d time.Duration, by, repo string) string {
	i := slices.IndexFunc(consoleapi.CostPeriods, func(p consoleapi.Period) bool { return p.Duration() >= d })
	if i < 0 {
		i = len(consoleapi.CostPeriods) - 1
	}
	s := "jobvm cost report --since " + consoleapi.CostPeriods[i].Name()
	if by != cost.ByRepo {
		s += " --by " + by
	}
	if repo != "" {
		s += " --repo " + repo
	}
	return s
}

// printRealCost prints the real cost per job against the estimate.
func printRealCost(ctx context.Context, src provider.CostSource, q provider.CostQuery, by string, settle time.Duration, asJSON bool, out io.Writer, now time.Time) (int, error) {
	rs, ok := src.(provider.RealCostSource)
	if !ok {
		return 2, errors.New("--real: this provider has no billing view reader")
	}
	real, err := rs.RealCosts(ctx, q)
	if err != nil {
		return 1, err
	}
	recs, err := src.Estimates(ctx, q)
	if err != nil {
		return 1, err
	}
	rep, err := cost.BuildReal(recs, real, by, q.Repo, q.Since, now, settle)
	if err != nil {
		return 2, err
	}
	if p, ok := src.(provider.PartCostSource); ok {
		rep.DataFrom = p.DataFrom()
	}
	if asJSON {
		return 0, rep.WriteJSON(out)
	}
	return 0, rep.WriteText(out)
}

func printCost(ctx context.Context, src provider.CostSource, q provider.CostQuery, by string, asJSON bool, out io.Writer, now time.Time) (int, error) {
	recs, err := src.Estimates(ctx, q)
	if err != nil {
		return 1, quotaHint(ctx, err)
	}
	var billing []provider.BillingRow
	if q.BillingTable != "" {
		bs, ok := src.(provider.BillingSource)
		if !ok {
			return 2, fmt.Errorf("--billing-table: this provider has no billing export reader")
		}
		if billing, err = bs.Billing(ctx, q); err != nil {
			return 1, err
		}
		if billing == nil {
			billing = []provider.BillingRow{}
		}
	}
	rep, err := cost.Build(recs, billing, by, q.Repo, q.Since, now)
	if err != nil {
		return 2, err
	}
	if p, ok := src.(provider.PartCostSource); ok {
		rep.DataFrom = p.DataFrom()
	}
	if asJSON {
		return 0, rep.WriteJSON(out)
	}
	return 0, rep.WriteText(out)
}
