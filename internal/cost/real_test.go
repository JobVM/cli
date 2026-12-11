// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func TestBuildReal(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	since := now.Add(-7 * 24 * time.Hour)
	export := now.Add(-6 * time.Hour)
	recs := []provider.CostRecord{
		// Settled, with billing rows: two VMs of one job (a relaunch).
		{Time: now.Add(-50 * time.Hour), Job: "1", Repo: "Acme/Web", Workflow: "CI build", USD: 0.08},
		{Time: now.Add(-49 * time.Hour), Job: "1", Repo: "Acme/Web", Workflow: "CI build", USD: 0.02},
		{Time: now.Add(-40 * time.Hour), Job: "2", Repo: "acme/api", Workflow: "ci", USD: 0.20},
		// Settled, no billing rows.
		{Time: now.Add(-40 * time.Hour), Job: "3", Repo: "acme/api", Workflow: "ci", USD: 0.05},
		// Pending: ended after the cutoff (export - 24 h).
		{Time: now.Add(-10 * time.Hour), Job: "4", Repo: "acme/api", Workflow: "ci", USD: 0.07},
		// Before the period.
		{Time: now.Add(-9 * 24 * time.Hour), Job: "5", Repo: "acme/api", Workflow: "ci", USD: 9},
	}
	real := []provider.RealCost{
		{Job: "1", Repo: "acme/web", Workflow: "ci_build", Start: now.Add(-51 * time.Hour), End: now.Add(-49 * time.Hour), USD: 0.125, Currency: "PLN", LastExport: export},
		{Job: "2", Repo: "acme/api", Workflow: "ci", Start: now.Add(-41 * time.Hour), End: now.Add(-40 * time.Hour), USD: 0.16, Currency: "PLN", LastExport: export.Add(-time.Hour)},
		{Job: "4", Repo: "acme/api", Workflow: "ci", Start: now.Add(-11 * time.Hour), End: now.Add(-10 * time.Hour), USD: 0.01, Currency: "PLN", LastExport: export},
		// A job with no estimate line (older controller), and rows without the job label.
		{Job: "9", Repo: "acme/api", Workflow: "ci", Start: now.Add(-30 * time.Hour), End: now.Add(-29 * time.Hour), USD: 0.03, LastExport: export},
		{Job: "", Repo: "acme/web", Workflow: "ci_build", Start: now.Add(-30 * time.Hour), End: now.Add(-29 * time.Hour), USD: 0.5, LastExport: export},
	}
	rep, err := BuildReal(recs, real, ByRepo, "", since, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	tot := rep.Total
	if tot.Jobs != 2 || tot.Pending != 1 || tot.NoBilling != 1 || tot.BillingOnlyJob != 2 {
		t.Fatalf("total %+v", tot)
	}
	if math.Abs(tot.EstimateUSD-0.30) > 1e-9 || math.Abs(tot.RealUSD-0.285) > 1e-9 || math.Abs(tot.BillingOnly-0.53) > 1e-9 {
		t.Errorf("sums %+v", tot)
	}
	if tot.Error == nil || math.Abs(*tot.Error-(0.30-0.285)/0.285) > 1e-9 {
		t.Errorf("error %v", PctText(tot.Error))
	}
	if !rep.LastExport.Equal(export) || !rep.Cutoff.Equal(export.Add(-24*time.Hour)) || rep.Lag() != 6*time.Hour {
		t.Errorf("export %v cutoff %v lag %v", rep.LastExport, rep.Cutoff, rep.Lag())
	}
	if len(rep.Rows) != 2 || rep.Rows[0].Key != "acme/web" {
		t.Errorf("rows %+v", rep.Rows)
	}
	// The estimate repo "Acme/Web" and the label repo "acme/web" are one group.
	web := rep.Rows[0]
	if web.Jobs != 1 || web.Error == nil || math.Abs(*web.Error-(-0.2)) > 1e-9 || web.BillingOnly != 0.5 {
		t.Errorf("web %+v %s", web, PctText(web.Error))
	}
	if !strings.Contains(strings.Join(rep.Notes, " "), "PLN") {
		t.Errorf("notes %v", rep.Notes)
	}
	var out bytes.Buffer
	if err := rep.WriteText(&out); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"newest row exported 2026-11-23 06:00 (6h0m0s ago)", "acme/web", "-20.0%", "+5.3%", "total"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("text has no %q:\n%s", s, out.String())
		}
	}

	// By job, with the repository filter in the label form.
	rep, err = BuildReal(recs, real, ByJob, "ACME/api", since, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]RealRow{}
	for _, r := range rep.Rows {
		keys[r.Key] = r
	}
	if len(keys) != 4 || keys["2"].Jobs != 1 || keys["3"].NoBilling != 1 || keys["4"].Pending != 1 || keys["9"].BillingOnlyJob != 1 {
		t.Errorf("by job %+v", rep.Rows)
	}
	// A short settle time moves job 4 out of pending.
	rep, _ = BuildReal(recs, real, ByDay, "", since, now, time.Hour)
	if rep.Total.Pending != 0 || rep.Total.Jobs != 3 || rep.Rows[0].Key != "2026-11-21" {
		t.Errorf("settle 1h %+v rows %+v", rep.Total, rep.Rows)
	}
	if _, err := BuildReal(nil, nil, "zone", "", since, now, 0); err == nil {
		t.Error("bad --by accepted")
	}
}

func TestBuildRealNoBilling(t *testing.T) {
	now := time.Now()
	rep, err := BuildReal([]provider.CostRecord{{Time: now.Add(-time.Hour), Job: "1", Repo: "a/b", USD: 1}}, nil, ByRepo, "", now.Add(-48*time.Hour), now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total.Pending != 1 || rep.Total.Error != nil || !rep.LastExport.IsZero() || len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "late") {
		t.Errorf("%+v", rep)
	}
	var out bytes.Buffer
	_ = rep.WriteText(&out)
	if !strings.Contains(out.String(), "billing export: no rows") {
		t.Error(out.String())
	}
}

func TestNormLabel(t *testing.T) {
	for in, want := range map[string]string{"CI build": "ci_build", "Web.App": "web_app", strings.Repeat("x", 70): strings.Repeat("x", 63)} {
		if got := NormLabel(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := normRepoLabel("Acme Inc/Web.App"); got != "acme_inc/web_app" {
		t.Error(got)
	}
}
