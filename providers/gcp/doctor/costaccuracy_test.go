// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/provider"
)

func TestRealCostQuery(t *testing.T) {
	f := newFake()
	f.set("POST", bigqueryAPI+"projects/p1/queries", map[string]any{
		"jobComplete": true, "jobReference": map[string]any{"projectId": "p1", "jobId": "j2"},
		"rows": []any{
			map[string]any{"f": []any{map[string]any{"v": "42"}, map[string]any{"v": "acme/web"}, map[string]any{"v": "ci"},
				map[string]any{"v": "1.7637696E9"}, map[string]any{"v": "1.7637732E9"}, map[string]any{"v": "0.0123"},
				map[string]any{"v": "0.0462"}, map[string]any{"v": "PLN"}, map[string]any{"v": "1763790000.5"}}},
			map[string]any{"f": []any{map[string]any{"v": ""}, map[string]any{"v": "/"}, map[string]any{"v": ""},
				map[string]any{"v": nil}, map[string]any{"v": nil}, map[string]any{"v": "0.5"},
				map[string]any{"v": "1.9"}, map[string]any{"v": "PLN"}, map[string]any{"v": nil}}},
		}})
	src := &CostSource{API: f}
	q := provider.CostQuery{Project: "p1", Name: "jobvm", Since: time.Now().Add(-7 * 24 * time.Hour), BillingView: "p1.jobvm_billing.jobvm_job_cost"}
	rows, err := src.RealCosts(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Job != "42" || rows[0].USD != 0.0123 || rows[0].Currency != "PLN" ||
		!rows[0].Start.Equal(time.Unix(1763769600, 0)) || rows[0].LastExport.Unix() != 1763790000 || rows[1].Repo != "" || !rows[1].Start.IsZero() {
		t.Errorf("rows %+v", rows)
	}
	q.BillingView = "p1.d.v; DROP"
	if _, err := src.RealCosts(context.Background(), q); err == nil {
		t.Error("bad view name accepted")
	}
	sql := RealSQL("p.d.v", "jobvm-byo")
	for _, s := range []string{"`p.d.v`", "export_partition >= @since", "install IN ('jobvm-byo')", "GROUP BY job_id"} {
		if !strings.Contains(sql, s) {
			t.Errorf("sql has no %q:\n%s", s, sql)
		}
	}
	if !strings.Contains(RealSQL("p.d.v", ""), "install IN ('', 'jobvm')") {
		t.Error("default install filter")
	}
}

// TestRealSQLMatchesView checks that the columns of the CLI query exist
// in the view of terraform/job_cost_view.sql.
func TestRealSQLMatchesView(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../../terraform/job_cost_view.sql")
	if err != nil {
		t.Fatal(err)
	}
	var cols []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSuffix(strings.TrimSpace(l), ",")
		if i := strings.LastIndex(l, " AS "); i >= 0 && !strings.HasPrefix(l, "--") {
			cols = append(cols, l[i+4:])
		} else if l != "" && !strings.ContainsAny(l, " ()'`-") {
			cols = append(cols, l) // a column without AS: cost, currency, export_time
		}
	}
	have := strings.Join(cols, " ") + " "
	for _, col := range []string{"export_partition", "install", "job_id", "repo", "workflow", "usage_start", "usage_end",
		"net_cost_usd", "net_cost", "currency", "export_time"} {
		if !strings.Contains(" "+have, " "+col+" ") {
			t.Errorf("view has no column %s (columns %v)", col, cols)
		}
		if !strings.Contains(RealSQL("p.d.v", ""), col) {
			t.Errorf("query does not use %s", col)
		}
	}
	for _, label := range []string{provider.LabelJob, provider.LabelInstall, "jobvm-owner", "jobvm-repo", "jobvm-workflow"} {
		if !strings.Contains(string(b), "'"+label+"'") {
			t.Errorf("view does not read the label %s", label)
		}
	}
}

func TestCostAccuracyCheck(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cost-accuracy"), provider.Skip, "billing_export_table")

	f = healthy(srv.URL, map[string]any{"name": "JOBVM_BILLING_VIEW", "value": "p1.jobvm_billing.jobvm_job_cost"})
	export := now.Add(-3 * time.Hour)
	end := now.Add(-48 * time.Hour)
	f.set("POST", bigqueryAPI+"projects/p1/queries", map[string]any{
		"jobComplete": true, "jobReference": map[string]any{"projectId": "p1", "jobId": "j3"},
		"rows": []any{map[string]any{"f": []any{map[string]any{"v": "42"}, map[string]any{"v": "acme/web"}, map[string]any{"v": "ci"},
			map[string]any{"v": fmt.Sprint(end.Add(-time.Hour).Unix())}, map[string]any{"v": fmt.Sprint(end.Unix())}, map[string]any{"v": "0.010"},
			map[string]any{"v": "0.037"}, map[string]any{"v": "PLN"}, map[string]any{"v": fmt.Sprint(export.Unix())}}}}})
	line := func(usd float64) {
		f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{
			map[string]any{"timestamp": end.Format(time.RFC3339), "jsonPayload": map[string]any{
				"message": cost.LogMessage, "job": "42", "repo": "acme/web", "workflow": "ci", "usd": usd}}}})
	}
	line(0.011)
	r := runCheck(t, checker(t, f, srv, nil), "gcp.cost-accuracy")
	want(t, r, provider.Pass, "+10.0%")
	want(t, r, provider.Pass, "2026-11-19: 1 jobs")
	line(0.02)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cost-accuracy"), provider.Warn, "+100.0%")

	// No rows: the export is late.
	f.set("POST", bigqueryAPI+"projects/p1/queries", map[string]any{"jobComplete": true, "jobReference": map[string]any{"projectId": "p1", "jobId": "j4"}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cost-accuracy"), provider.Warn, "no billing rows")
}
