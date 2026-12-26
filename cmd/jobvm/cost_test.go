// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

type fakeCost struct {
	recs    []provider.CostRecord
	billing []provider.BillingRow
	real    []provider.RealCost
	q       provider.CostQuery
}

func (f *fakeCost) RealCosts(_ context.Context, q provider.CostQuery) ([]provider.RealCost, error) {
	f.q = q
	return f.real, nil
}

func (f *fakeCost) Estimates(_ context.Context, q provider.CostQuery) ([]provider.CostRecord, error) {
	f.q = q
	return f.recs, nil
}

func (f *fakeCost) Billing(_ context.Context, q provider.CostQuery) ([]provider.BillingRow, error) {
	return f.billing, nil
}

func withFakeCost(t *testing.T, f *fakeCost) {
	old := newCostSource
	newCostSource = func(context.Context, string, string) (provider.CostSource, error) { return f, nil }
	oldOrigin := costOrigin
	costOrigin = func(context.Context, common) gcpdoctor.Origin { return gcpdoctor.Origin{} }
	t.Cleanup(func() { newCostSource, costOrigin = old, oldOrigin })
}

// partCost has more lines than the command reads.
type partCost struct {
	*fakeCost
	from time.Time
}

func (p partCost) DataFrom() time.Time { return p.from }

// TestCostPart: a report that does not have the full period tells it.
func TestCostPart(t *testing.T) {
	f := &fakeCost{}
	withFakeCost(t, f)
	from := time.Now().Add(-time.Hour)
	for _, args := range [][]string{nil, {"--real", "--billing-view", "p.d.v"}} {
		for _, part := range []bool{true, false} {
			newCostSource = func(context.Context, string, string) (provider.CostSource, error) {
				if part {
					return partCost{f, from}, nil
				}
				return f, nil
			}
			for _, format := range []string{"", "--json"} {
				var out bytes.Buffer
				a := append([]string{"cost", "--project", "proj-p1"}, args...)
				want := "not complete"
				if format != "" {
					a, want = append(a, format), `"data_from"`
				}
				if code, err := run(t.Context(), a, &out); err != nil || code != 0 {
					t.Fatalf("code %d err %v", code, err)
				}
				if strings.Contains(out.String(), want) != part || part && format == "" && !strings.Contains(out.String(), from.UTC().Format("2006-01-02 15:04")) {
					t.Errorf("%v, part %v:\n%s", a, part, out.String())
				}
			}
		}
	}
}

func TestCostNoData(t *testing.T) {
	f := &fakeCost{}
	withFakeCost(t, f)
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"cost", "--project", "proj-p1", "--since", "1d"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	if !strings.Contains(out.String(), "no cost lines") || !strings.Contains(out.String(), "total") {
		t.Errorf("output:\n%s", out.String())
	}
	if d := time.Since(f.q.Since); d < 23*time.Hour || d > 25*time.Hour || f.q.Name != "jobvm" {
		t.Errorf("query %+v", f.q)
	}
}

// TestCostOrigin: jobvm cost gives the origin filter of the install to the
// reader. Without it, a false cost line of a job is in the total.
func TestCostOrigin(t *testing.T) {
	f := &fakeCost{}
	withFakeCost(t, f)
	costOrigin = func(context.Context, common) gcpdoctor.Origin { return gcpdoctor.Origin{Token: "v"} }
	if code, err := run(t.Context(), []string{"cost", "--project", "proj-p1"}, &bytes.Buffer{}); err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	if want := ` AND jsonPayload.jobvm_origin="v"`; f.q.EventOrigin != want {
		t.Errorf("origin filter %q, want %q", f.q.EventOrigin, want)
	}
}

func TestCostReportJSON(t *testing.T) {
	now := time.Now()
	f := &fakeCost{
		recs: []provider.CostRecord{
			{Time: now.Add(-time.Hour), Repo: "acme/web", Workflow: "ci", Seconds: 600, USD: 0.01, GitHubUSD: 0.06},
			{Time: now.Add(-time.Hour), Repo: "acme/api", Workflow: "ci", Seconds: 600, USD: 0.02, GitHubUSD: 0.06},
		},
		billing: []provider.BillingRow{{Day: now.UTC().Format(time.DateOnly), Repo: "acme/web", Workflow: "ci", USD: 0.009}},
	}
	withFakeCost(t, f)
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"cost", "--project", "proj-p1", "--repo", "acme/web", "--by", "workflow",
		"--billing-table", "p1.b.t", "--json"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	var rep struct {
		Total struct {
			Jobs       int      `json:"jobs"`
			USD        float64  `json:"estimate_usd"`
			GitHubUSD  float64  `json:"github_usd"`
			SavingUSD  float64  `json:"saving_usd"`
			BillingUSD *float64 `json:"billing_usd"`
		} `json:"total"`
		Rows []struct {
			Key string `json:"key"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if rep.Total.Jobs != 1 || rep.Total.USD != 0.01 || (rep.Total.SavingUSD < 0.0499 || rep.Total.SavingUSD > 0.0501) || rep.Total.BillingUSD == nil || len(rep.Rows) != 1 || rep.Rows[0].Key != "acme/web ci" {
		t.Errorf("report %s", out.String())
	}
	if f.q.Repo != "acme/web" || f.q.BillingTable != "p1.b.t" {
		t.Errorf("query %+v", f.q)
	}
}

func TestCostFlags(t *testing.T) {
	withFakeCost(t, &fakeCost{})
	for _, args := range [][]string{
		{"cost", "--project", "proj-p1", "--since", "x"},
		{"cost", "--project", "proj-p1", "--by", "zone"},
		{"cost", "--project", "proj-p1", "--repo", "a/b,c/d"},
	} {
		if code, err := run(context.Background(), args, &bytes.Buffer{}); err == nil || code != 2 {
			t.Errorf("%v: code %d err %v", args, code, err)
		}
	}
}

func TestCostReal(t *testing.T) {
	now := time.Now()
	f := &fakeCost{
		recs: []provider.CostRecord{{Time: now.Add(-48 * time.Hour), Job: "7", Repo: "acme/web", Workflow: "ci", USD: 0.012}},
		real: []provider.RealCost{{Job: "7", Repo: "acme/web", Workflow: "ci", Start: now.Add(-49 * time.Hour), End: now.Add(-48 * time.Hour),
			USD: 0.010, Currency: "USD", LastExport: now.Add(-2 * time.Hour)}},
	}
	withFakeCost(t, f)
	old := billingView
	billingView = func(context.Context, common) (string, error) { return "p1.b.jobvm_job_cost", nil }
	t.Cleanup(func() { billingView = old })
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"cost", "--real", "--project", "proj-p1", "--since", "7d", "--by", "job"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	if f.q.BillingView != "p1.b.jobvm_job_cost" {
		t.Errorf("query %+v", f.q)
	}
	for _, s := range []string{"jobvm cost --real", "newest row exported", "+20.0%", "total"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("no %q in:\n%s", s, out.String())
		}
	}
	out.Reset()
	code, err = run(context.Background(), []string{"cost", "--real", "--project", "proj-p1", "--billing-view", "p1.b.v", "--json"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	var rep struct {
		Total struct {
			Jobs  int      `json:"jobs"`
			Error *float64 `json:"error"`
		} `json:"total"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || rep.Total.Jobs != 1 || rep.Total.Error == nil || f.q.BillingView != "p1.b.v" {
		t.Errorf("json %v %s", err, out.String())
	}
	for _, args := range [][]string{
		{"cost", "--project", "proj-p1", "--by", "job"},
		{"cost", "--project", "proj-p1", "--real", "--billing-table", "p.d.t"},
	} {
		if code, err := run(context.Background(), args, &bytes.Buffer{}); err == nil || code != 2 {
			t.Errorf("%v: code %d err %v", args, code, err)
		}
	}
}
