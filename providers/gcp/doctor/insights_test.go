// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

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
		// The columns after profile_jobs: table_last, then steps_cut_jobs.
		// A row with no tenth count is a row of the view of 1.2.0 or older.
		var cut any
		if len(d) > 9 {
			cut = strconv.Itoa(d[9])
			r = covRow(fmt.Sprintf("2026-11-%d", 13+i), d[:9]...)
		}
		r["f"] = append(r["f"].([]any), map[string]any{"v": table}, map[string]any{"v": cut})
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
	// webhook, timeline, vm, usage, health, cost, real cost, steps, profile, steps cut
	good := []int{100, 100, 90, 90, 0, 90, 0, 0, 0, 0}
	f.set("POST", bigqueryAPI+"projects/p1/queries", covRows("2026-11-20", good, good, good, good, good, good, good, good))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage")
	want(t, r, provider.Pass, "2026-11-20: 100 jobs, timeline 100%")
	want(t, r, provider.Pass, "no record in 8 days: health, real cost, steps, profile")

	// Lost timelines on the last day.
	lost := []int{100, 80, 72, 72, 0, 72, 0, 0, 0, 0}
	f.set("POST", bigqueryAPI+"projects/p1/queries", covRows("2026-11-20", good, good, good, good, good, good, good, lost))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage"), provider.Warn, "job.timeline for 80 of 100 jobs")

	// The cost record drops from 100 % to 50 % of the VM jobs.
	drop := []int{100, 100, 90, 90, 0, 45, 0, 0, 0, 0}
	f.set("POST", bigqueryAPI+"projects/p1/queries", covRows("2026-11-20", good, good, good, good, good, good, good, drop))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage"), provider.Warn, "cost for 50% of the VM jobs, 100% before")

	// The scheduled query stopped: the table ends 5 days ago.
	f.set("POST", bigqueryAPI+"projects/p1/queries", covRows("2026-11-16", good, good, good, good, good, good, good, good))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage"), provider.Warn, "the scheduled query did not run")

	// No jobs.
	f.set("POST", bigqueryAPI+"projects/p1/queries", map[string]any{"jobComplete": true, "jobReference": map[string]any{"projectId": "p1", "jobId": "c2"}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage"), provider.Skip, "no jobs")
}

// The view of 1.2.0 or older counts health.top as the profile. Many steps
// push health.top out of the report, so its profile count drops with no
// lost profile. The check does not use this count.
func TestInsightsCoverageOldView(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_INSIGHTS_DATASET", "value": "p1.jobvm_insights"},
		map[string]any{"name": "JOBVM_INSIGHTS_TABLES", "value": "true"})
	check := func(days ...[]int) provider.Result {
		t.Helper()
		f.set("POST", bigqueryAPI+"projects/p1/queries", covRows("2026-11-20", days...))
		return runCheck(t, checker(t, f, srv, nil), "gcp.insights-coverage")
	}
	// webhook, timeline, vm, usage, health, cost, real cost, steps, profile
	good, drop := []int{100, 100, 90, 90, 90, 90, 90, 90, 90}, []int{100, 100, 90, 90, 90, 90, 90, 90, 41}
	r := check(good, good, good, drop)
	want(t, r, provider.Pass, "profile: not checked")
	want(t, r, provider.Pass, "terraform apply")
	if s := fmt.Sprint(r.Details); strings.Contains(s, "profile 46%") || strings.Contains(s, "profile 100%") {
		t.Errorf("a wrong profile share in the details: %s", s)
	}

	// The new view: a drop of the profile count is a real loss.
	good, drop = append(good, 0), append(drop, 26)
	r = check(good, good, good, drop)
	want(t, r, provider.Warn, "profile for 46% of the VM jobs, 100% before")
	want(t, r, provider.Warn, "2026-11-16: 26 health reports do not have all steps")
	r = check(good, good, good, good)
	want(t, r, provider.Pass, "profile 100%")
	if s := fmt.Sprint(r.Details); strings.Contains(s, "not checked") || strings.Contains(s, "all steps") {
		t.Errorf("details of a good install: %s", s)
	}
}

// The text of a PASS shows no details, so it says itself what the check
// did not do. It shows no share above 100%.
func TestCoveragePassText(t *testing.T) {
	now := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)
	day := CoverageDay{Day: "2026-12-21", Webhook: 81, Timeline: 82, VM: 80, Usage: 80, Cost: 80, OldView: true}
	r := CoverageResult([]CoverageDay{day}, false, "", now)
	if r.Status != provider.Pass || !strings.Contains(r.Reason, "profile not checked: the view coverage_daily is older than 1.2.1") {
		t.Errorf("%s %s", r.Status, r.Reason)
	}
	text := r.Reason + "\n" + strings.Join(r.Details, "\n")
	if strings.Contains(text, "101%") || !strings.Contains(r.Reason, "81 jobs with a completed webhook, 82 with a timeline") {
		t.Errorf("%s", text)
	}
	if !strings.Contains(text, "can end near midnight UTC") {
		t.Errorf("no reason for more timelines than webhooks:\n%s", text)
	}
	// No webhook at all: "timeline 0%" is false.
	day.Webhook, day.OldView = 0, false
	r = CoverageResult([]CoverageDay{day}, false, "", now)
	if text = r.Reason + strings.Join(r.Details, "\n"); strings.Contains(text, "timeline 0%") || strings.Contains(text, "profile not checked") {
		t.Errorf("%s", text)
	}
}

func TestCoverageSQL(t *testing.T) {
	sql := CoverageSQL("p.d", true)
	for _, s := range []string{"`p.d.coverage_daily`", "`p.d.job_facts_table`", "day >= DATE(@since)", "day < CURRENT_DATE()",
		// An older view does not have this column: a direct read fails.
		"LAX_INT64(TO_JSON(c).steps_cut_jobs)"} {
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
		"real_cost_jobs", "steps_jobs", "profile_jobs", "steps_cut_jobs"} {
		if !strings.Contains(string(b), " AS "+col) && col != "day" {
			t.Errorf("view has no column %s", col)
		}
		if !strings.Contains(CoverageSQL("p.d", false), col) {
			t.Errorf("query does not read %s", col)
		}
	}
}

// profile_jobs must count the job profile. health.top is another record,
// and the plugin drops it first when the report is too large.
func TestCoverageViewCountsProfile(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../../terraform/insights/coverage_daily.sql")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "COUNTIF(vm IS NOT NULL AND profile IS NOT NULL) AS profile_jobs") || strings.Contains(string(b), "$.top") {
		t.Error("coverage_daily.sql: profile_jobs does not count the job profile")
	}
	if !strings.Contains(string(b), "COUNTIF(vm IS NOT NULL AND LAX_BOOL(health.steps_cut)) AS steps_cut_jobs") {
		t.Error("coverage_daily.sql: steps_cut_jobs does not count the reports with steps_cut")
	}
}
