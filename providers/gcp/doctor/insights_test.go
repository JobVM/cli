// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

func covRow(day string, n ...int) map[string]any {
	f := []any{map[string]any{"v": day}}
	for _, v := range n {
		f = append(f, map[string]any{"v": strconv.Itoa(v)})
	}
	return map[string]any{"f": f}
}

func covRows(table string, days ...[]int) map[string]any {
	var rows []any
	for i, d := range days {
		r := covRow(fmt.Sprintf("2026-11-%d", 13+i), d...)
		r["f"] = append(r["f"].([]any), map[string]any{"v": table})
		rows = append(rows, r)
	}
	return map[string]any{"jobComplete": true, "jobReference": map[string]any{"projectId": "p1", "jobId": "c1"}, "rows": rows}
}

func TestInsightsCoverageCheck(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage"), provider.Skip, "insights = false")

	f = healthy(srv.URL, map[string]any{"name": "JOBVM_INSIGHTS_DATASET", "value": "p1.jobvm_insights"},
		map[string]any{"name": "JOBVM_INSIGHTS_TABLES", "value": "true"})
	// webhook, timeline, vm, usage, health, cost, real cost, steps, profile
	good := []int{100, 100, 90, 90, 0, 90, 0, 0, 0}
	f.set("POST", bigqueryAPI+"projects/p1/queries", covRows("2026-11-20", good, good, good, good, good, good, good, good))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage")
	want(t, r, provider.Pass, "2026-11-20: 100 jobs, timeline 100%")
	want(t, r, provider.Pass, "no record in 8 days: health, real cost, steps, profile")

	// Lost timelines on the last day.
	lost := []int{100, 80, 72, 72, 0, 72, 0, 0, 0}
	f.set("POST", bigqueryAPI+"projects/p1/queries", covRows("2026-11-20", good, good, good, good, good, good, good, lost))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage"), provider.Warn, "job.timeline for 80 of 100 jobs")

	// The cost record drops from 100 % to 50 % of the VM jobs.
	drop := []int{100, 100, 90, 90, 0, 45, 0, 0, 0}
	f.set("POST", bigqueryAPI+"projects/p1/queries", covRows("2026-11-20", good, good, good, good, good, good, good, drop))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage"), provider.Warn, "cost for 50% of the VM jobs, 100% before")

	// The scheduled query stopped: the table ends 5 days ago.
	f.set("POST", bigqueryAPI+"projects/p1/queries", covRows("2026-11-16", good, good, good, good, good, good, good, good))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage"), provider.Warn, "the scheduled query did not run")

	// No jobs.
	f.set("POST", bigqueryAPI+"projects/p1/queries", map[string]any{"jobComplete": true, "jobReference": map[string]any{"projectId": "p1", "jobId": "c2"}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage"), provider.Skip, "no jobs")
}

func TestCoverageSQL(t *testing.T) {
	sql := CoverageSQL("p.d", true)
	for _, s := range []string{"`p.d.coverage_daily`", "`p.d.job_facts_table`", "day >= DATE(@since)", "day < CURRENT_DATE()"} {
		if !strings.Contains(sql, s) {
			t.Errorf("sql has no %q:\n%s", s, sql)
		}
	}
	if strings.Contains(CoverageSQL("p.d", false), "job_facts_table") {
		t.Error("tables off: the query must not read job_facts_table")
	}
}

// TestCoverageSQLMatchesView checks that the columns of the check exist
// in terraform/insights/coverage_daily.sql.
func TestCoverageSQLMatchesView(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../../terraform/insights/coverage_daily.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"day", "webhook_jobs", "timeline_jobs", "vm_jobs", "usage_jobs", "health_jobs", "cost_jobs",
		"real_cost_jobs", "steps_jobs", "profile_jobs"} {
		if !strings.Contains(string(b), " AS "+col) && col != "day" {
			t.Errorf("view has no column %s", col)
		}
		if !strings.Contains(CoverageSQL("p.d", false), col) {
			t.Errorf("query does not read %s", col)
		}
	}
}
