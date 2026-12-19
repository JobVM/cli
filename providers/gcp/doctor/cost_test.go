// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/provider"
)

func TestCostFilter(t *testing.T) {
	since := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	f := CostFilter(provider.CostQuery{Name: "jobvm", Since: since, Repo: "acme/web"})
	for _, want := range []string{`resource.labels.service_name=("jobvm-controller" OR "jobvm-tasks")`, `jsonPayload.message="cost: job estimate"`,
		`timestamp>="2026-11-20T12:00:00Z"`, `jsonPayload.repo:"acme/web"`} {
		if !strings.Contains(f, want) {
			t.Errorf("filter %s: no %s", f, want)
		}
	}
}

// TestInsightsCostLinesTasksService fails when the log sink of the
// insights (terraform/insights.tf) does not copy the cost lines of the
// tasks service. With tasks_service = true, the cleanup and janitor
// tasks write them there.
func TestInsightsCostLinesTasksService(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../../terraform/insights.tf")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.Contains(l, `jsonPayload.message=\"cost: job estimate\"`) {
			continue
		}
		found = true
		for _, s := range []string{`\"${var.name}-controller\"`, `\"${var.name}-tasks\"`} {
			if !strings.Contains(l, s) {
				t.Errorf("insights.tf: the cost line filter has no %s: %s", s, strings.TrimSpace(l))
			}
		}
	}
	if !found {
		t.Error("insights.tf: no cost line filter")
	}
}

func TestEstimatesFromLogs(t *testing.T) {
	f := newFake()
	ts := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{
		map[string]any{"timestamp": ts.Format(time.RFC3339), "jsonPayload": map[string]any{
			"message": cost.LogMessage, "job": "42", "repo": "acme/web", "workflow": "ci", "machine_type": "n2d-standard-2",
			"family": "n2d", "spot": true, "seconds": 600.0, "usd": 0.0041, "github_minutes": 9.0, "github_usd": 0.054}},
		map[string]any{"timestamp": ts.Format(time.RFC3339), "textPayload": "plain text"},
		map[string]any{"timestamp": ts.Format(time.RFC3339), "jsonPayload": map[string]any{"message": "vm created"}},
	}})
	src := &CostSource{API: f}
	recs, err := src.Estimates(context.Background(), provider.CostQuery{Project: "p1", Name: "jobvm", Since: ts.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Job != "42" || recs[0].USD != 0.0041 || !recs[0].Spot || !recs[0].Time.Equal(ts) {
		t.Errorf("records %+v", recs)
	}
	// No lines: an empty result, not an error.
	f.set("POST", loggingAPI+"entries:list", map[string]any{})
	recs, err = src.Estimates(context.Background(), provider.CostQuery{Project: "p1", Since: ts})
	if err != nil || len(recs) != 0 {
		t.Errorf("no data: %v %v", recs, err)
	}
}

func TestBillingQuery(t *testing.T) {
	f := newFake()
	f.set("POST", bigqueryAPI+"projects/p1/queries", map[string]any{
		"jobComplete": false, "jobReference": map[string]any{"projectId": "p1", "jobId": "j1", "location": "US"}})
	f.set("GET", bigqueryAPI+"projects/p1/queries/j1", map[string]any{
		"jobComplete": true, "jobReference": map[string]any{"projectId": "p1", "jobId": "j1", "location": "US"},
		"rows": []any{
			map[string]any{"f": []any{map[string]any{"v": "2026-11-20"}, map[string]any{"v": "acme/web"}, map[string]any{"v": "ci"},
				map[string]any{"v": "1.25"}, map[string]any{"v": "USD"}}},
			map[string]any{"f": []any{map[string]any{"v": "2026-11-20"}, map[string]any{"v": "/"}, map[string]any{"v": ""},
				map[string]any{"v": "-0.01"}, map[string]any{"v": "USD"}}},
		}})
	src := &CostSource{API: f}
	q := provider.CostQuery{Project: "p1", Since: time.Now().Add(-24 * time.Hour), BillingTable: "p1.billing.gcp_billing_export_resource_v1_X"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := src.Billing(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Repo != "acme/web" || rows[0].USD != 1.25 || rows[1].Repo != "" {
		t.Errorf("rows %+v", rows)
	}
	q.BillingTable = "p1.billing.t; DROP TABLE x"
	if _, err := src.Billing(ctx, q); err == nil {
		t.Error("bad table name accepted")
	}
	if sql := BillingSQL("p.d.t", "jobvm-byo"); !strings.Contains(sql, "key = 'jobvm-install'), '') IN ('jobvm-byo')") {
		t.Errorf("install filter: %s", sql)
	}
	if sql := BillingSQL("p.d.t", ""); !strings.Contains(sql, "IN ('', 'jobvm')") {
		t.Errorf("default install filter: %s", sql)
	}
	if sql := BillingSQL("p.d.t", ""); !strings.Contains(sql, "`p.d.t`") || !strings.Contains(sql, "@since") || !strings.Contains(sql, "jobvm-workflow") {
		t.Errorf("sql:\n%s", sql)
	}
}

func TestBillingExportCheck(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.billing-export"), provider.Pass, "gcp_billing_export_resource_v1_")

	f.set("GET", bigqueryAPI+"projects/p1/datasets/jobvm_billing/tables", map[string]any{})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.billing-export")
	want(t, r, provider.Warn, "export is not on")
	if !strings.Contains(r.Fix, "Billing export") {
		t.Errorf("fix %q", r.Fix)
	}

	f.set("GET", bigqueryAPI+"projects/p1/datasets/jobvm_billing", &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.billing-export"), provider.Fail, "not found")
}

// An export table in another project (billing_export_table =
// PROJECT.DATASET.TABLE): the check reads that table, not the install
// dataset.
func TestBillingExportCheckOtherProject(t *testing.T) {
	srv := statusServer(t, 200)
	full := "admin-project.billing_export.gcp_billing_export_resource_v1_X"
	tableURL := bigqueryAPI + "projects/admin-project/datasets/billing_export/tables/gcp_billing_export_resource_v1_X"
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_BILLING_TABLE", "value": full})
	// The install dataset has no export table: the check must not read it.
	f.set("GET", bigqueryAPI+"projects/p1/datasets/jobvm_billing/tables", map[string]any{})
	f.set("GET", tableURL, map[string]any{"type": "TABLE", "location": "US"})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.billing-export")
	want(t, r, provider.Pass, full)
	if !strings.Contains(strings.Join(r.Details, "\n"), "location US") {
		t.Errorf("details %q", r.Details)
	}

	f.set("GET", tableURL, &HTTPError{Code: 403})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.billing-export")
	want(t, r, provider.Pass, full)
	if !strings.Contains(strings.Join(r.Details, "\n"), "no read access") {
		t.Errorf("details %q", r.Details)
	}

	f.set("GET", tableURL, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.billing-export"), provider.Fail, "not found")

	// A full name in the install dataset: the old check (list tables).
	f = healthy(srv.URL, map[string]any{"name": "JOBVM_BILLING_TABLE", "value": "p1.jobvm_billing.gcp_billing_export_resource_v1_000000_AAAAAA_000000"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.billing-export"), provider.Pass, "gcp_billing_export_resource_v1_")
}
