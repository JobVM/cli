// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package insights

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

type fakeCall struct {
	project string
	q       Query
}

type fakeBQ struct {
	calls []fakeCall
	res   map[string]Result
	errs  map[string]error
}

func (f *fakeBQ) Query(_ context.Context, project string, q Query) (Result, error) {
	f.calls = append(f.calls, fakeCall{project: project, q: q})
	if err := f.errs[q.Name]; err != nil {
		return Result{}, err
	}
	return f.res[q.Name], nil
}

func TestDatasetAndRepoValidation(t *testing.T) {
	if got := DefaultDataset("acme-ci", "my-ci"); got != "acme-ci.my_ci_insights" {
		t.Errorf("DefaultDataset = %q", got)
	}
	if got := DefaultDataset("acme-ci", ""); got != "acme-ci.jobvm_insights" {
		t.Errorf("DefaultDataset empty install = %q", got)
	}
	for _, ok := range []string{"p.d", "acme-ci-123.jobvm_insights", "example.com:acme-ci.My_DS2"} {
		if !ValidDataset(ok) {
			t.Errorf("ValidDataset(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "nodot", ".d", "p.", "p..a.d", "p.d-1", "p.d;DROP", "P.d", "p.`d`", "p.d e"} {
		if ValidDataset(bad) {
			t.Errorf("ValidDataset(%q) = true, want false", bad)
		}
	}
	for _, ok := range []string{"acme/web", "a/b"} {
		if !ValidRepo(ok) {
			t.Errorf("ValidRepo(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "acme", "/web", "acme/", "a/b/c"} {
		if ValidRepo(bad) {
			t.Errorf("ValidRepo(%q) = true, want false", bad)
		}
	}
}

func TestReadAndRank(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC) // 15 days -> scale 2.0
	bq := &fakeBQ{
		res: map[string]Result{
			ViewDailyRollup: {
				BytesProcessed: 20 << 20,
				BytesBilled:    10 << 20,
				Rows: []Row{
					{
						"repo": "acme/web", "workflow": "ci", "job_name": "test",
						"jobs": "100", "successes": "85", "failures": "10", "cancelled": "5",
						"infra_failures": "2", "no_runner": "1", "preempted_jobs": "4", "oom_jobs": "3",
						"job_minutes": "250.5", "est_usd": "3.00", "real_cost_usd": "2.80", "github_usd": "10.00",
						"failed_est_usd": "0.50", "cancelled_est_usd": "0.10", "unused_vm_usd": "0.20", "preempted_est_usd": "0.40",
						"cache_hits": "4", "cache_misses": "16",
						"rerun_attempts": "6", "flaky_attempts": "5", "flaky_wait_minutes": "20", "flaky_est_usd": "1.00",
					},
					{
						"repo": "acme/api", "workflow": "build", "job_name": "lint",
						"jobs": "50", "successes": "49", "failures": "1", "cancelled": "0",
						"job_minutes": "100", "est_usd": "1.00", "github_usd": "4.00",
						"failed_est_usd": "0.005", // below minFailureUSD and minFailureCount
						"cache_hits":     "8", "cache_misses": "2",
					},
				},
			},
			ViewRegressions: {
				BytesProcessed: 5 << 20,
				BytesBilled:    10 << 20,
				Rows: []Row{
					{
						"repo": "acme/web", "workflow": "ci", "job_name": "test",
						"step_name": "Run unit tests", "step_key": "gh:123", "machine_type": "n2d-standard-4",
						"metric": "step_s", "base_n": "20", "base_median": "40", "recent_n": "10", "recent_median": "100",
						"change": "60", "change_share": "1.5", "score": "5.2",
						"jobs_30d": "100", "minutes_30d": "100", "usd_30d": "0",
						"suspects": "image, cache",
					},
					{
						"repo": "acme/web", "workflow": "ci", "job_name": "deploy",
						"metric": "cost_usd", "base_n": "12", "base_median": "0.10", "recent_n": "6", "recent_median": "0.20",
						"change": "0.10", "change_share": "1.0",
						"jobs_30d": "60", "minutes_30d": "0", "usd_30d": "6.00",
					},
				},
			},
		},
	}

	rep, err := Read(context.Background(), bq, Options{
		Project: "billing-proj",
		Install: "my-ci",
		Dataset: "data-proj.my_ci_insights",
		Since:   since,
		Until:   until,
		Limit:   5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bq.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(bq.calls))
	}
	if bq.calls[0].project != "billing-proj" || !strings.Contains(bq.calls[0].q.SQL, "`data-proj.my_ci_insights.daily_rollup`") {
		t.Errorf("bad first call: %+v", bq.calls[0])
	}
	if bq.calls[0].q.MaxBytesBilled != DefaultMaxBytesBilled {
		t.Errorf("MaxBytesBilled = %d", bq.calls[0].q.MaxBytesBilled)
	}
	if rep.BytesBilled != 20<<20 || rep.BytesProcessed != 25<<20 || rep.Truncated {
		t.Errorf("stats mismatch: billed=%d proc=%d trunc=%v", rep.BytesBilled, rep.BytesProcessed, rep.Truncated)
	}
	s := rep.Summary
	if s.Jobs != 150 || s.JobGroups != 2 || s.EstUSD != 4.00 || s.GitHubUSD != 14.00 || s.SavedVsGitHubUSD != 10.00 || s.Regressions != 2 {
		t.Errorf("summary = %+v", s)
	}
	if s.RealCostUSD == nil || *s.RealCostUSD != 2.80 {
		t.Errorf("RealCostUSD = %v, want 2.80", s.RealCostUSD)
	}
	// Cache: 12 hits / 30 lookups = 40%.
	if s.CacheHitRatePct == nil || *s.CacheHitRatePct != 40 {
		t.Errorf("CacheHitRatePct = %v, want 40", s.CacheHitRatePct)
	}
	// Expected items (9 total):
	// 1. regression deploy cost_usd: usd=6.00, min=0 -> score 6.00
	// 2. regression test step_s: usd=0, min=100 -> score 5.00
	// 3. flaky test: usd=2.00, min=40 -> score 4.00
	// 4. failure test: usd=1.00, min=0 -> score 1.00
	// 5. preemption test: usd=0.80, min=0 -> score 0.80
	// 6. unused_vm test: usd=0.40, min=0 -> score 0.40
	// 7. cache_miss test: score 0, count 16
	// 8. oom test: score 0, count 3
	// 9. infra_failure test: score 0, count 2
	if rep.Total != 9 || len(rep.Items) != 5 {
		t.Fatalf("total=%d len=%d, want 9 and 5", rep.Total, len(rep.Items))
	}
	wantOrder := []struct {
		kind  string
		score float64
	}{
		{KindRegression, 6.00},
		{KindRegression, 5.00},
		{KindFlaky, 4.00},
		{KindFailure, 1.00},
		{KindPreemption, 0.80},
	}
	for i, w := range wantOrder {
		it := rep.Items[i]
		if it.Rank != i+1 || it.Kind != w.kind || it.Score != w.score {
			t.Errorf("item[%d] = rank %d %s score %.2f, want rank %d %s score %.2f",
				i, it.Rank, it.Kind, it.Score, i+1, w.kind, w.score)
		}
	}
	if got := strings.Join(rep.Items[1].Suspects, ","); got != "image,cache" {
		t.Errorf("suspects = %q", got)
	}
	if rep.Items[1].Step != "Run unit tests" {
		t.Errorf("step = %q", rep.Items[1].Step)
	}

	var buf bytes.Buffer
	WriteText(&buf, rep)
	txt := buf.String()
	for _, want := range []string{
		"Insights report: install my-ci (dataset data-proj.my_ci_insights)",
		"2026-12-01 to 2026-12-16 UTC (15d; regressions compare last 3d vs prior 14d)",
		"150 jobs (134 ok, 11 failed, 5 cancelled)",
		"4.00 USD est., 2.80 USD real (14.00 USD GitHub, 10.00 USD saved)",
		"OOM 3", "infra 2",
		"Cache: 40% hit rate (12 hits, 18 misses)",
		"Query: 20.0 MiB billed (25.0 MiB processed)",
		"Run unit tests",
		"suspects: image, cache",
		"Showing 5 of 9 ranked items",
	} {
		if !strings.Contains(txt, want) {
			t.Errorf("text missing %q:\n%s", want, txt)
		}
	}

	var jbuf bytes.Buffer
	if err := WriteJSON(&jbuf, rep); err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(jbuf.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Total != 9 || len(decoded.Items) != 5 || decoded.Source != SourceViews {
		t.Errorf("decoded JSON mismatch: %+v", decoded)
	}
}

func TestReadFiltersEmptyAndTruncation(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	// Empty dataset renders items: [] and RealCostUSD nil.
	empty := &fakeBQ{res: map[string]Result{}}
	rep, err := Read(context.Background(), empty, Options{
		Project: "p", Dataset: "p.jobvm_insights", Since: since, Until: until,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Summary.RealCostUSD != nil || rep.Summary.CacheHitRatePct != nil {
		t.Errorf("expected nil nullable summary fields: %+v", rep.Summary)
	}
	var jbuf bytes.Buffer
	if err := WriteJSON(&jbuf, rep); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jbuf.String(), `"items": []`) {
		t.Errorf("expected empty JSON array: %s", jbuf.String())
	}
	var tbuf bytes.Buffer
	WriteText(&tbuf, rep)
	if !strings.Contains(tbuf.String(), "No jobs in this window.") || !strings.Contains(tbuf.String(), "Waste: none") {
		t.Errorf("unexpected empty text:\n%s", tbuf.String())
	}

	// Kind filter + truncation + zero real cost distinct from nil.
	bq := &fakeBQ{res: map[string]Result{
		ViewDailyRollup: {Rows: []Row{
			{"repo": "acme/web", "workflow": "ci", "job_name": "a", "jobs": "10", "oom_jobs": "2", "failures": "5", "real_cost_usd": "0"},
			{"repo": "acme/web", "workflow": "ci", "job_name": "b", "jobs": "10", "oom_jobs": "1"},
		}},
	}}
	rep, err = Read(context.Background(), bq, Options{
		Project: "p", Dataset: "p.jobvm_insights", Repo: "acme/web", Kind: KindOOM,
		Since: since, Until: until, MaxRows: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Truncated {
		t.Error("expected Truncated = true when rows == MaxRows")
	}
	if rep.Summary.RealCostUSD == nil || *rep.Summary.RealCostUSD != 0 {
		t.Errorf("RealCostUSD = %v, want 0", rep.Summary.RealCostUSD)
	}
	if rep.Total != 2 || len(rep.Items) != 2 || rep.Items[0].Job != "a" || rep.Items[1].Job != "b" {
		t.Errorf("filtered items: %+v", rep.Items)
	}
	tbuf.Reset()
	WriteText(&tbuf, rep)
	if !strings.Contains(tbuf.String(), "Filters: repo=acme/web, kind=oom") || !strings.Contains(tbuf.String(), "reached the --max row limit") {
		t.Errorf("unexpected text:\n%s", tbuf.String())
	}

	// Non-zero jobs with no ranked items.
	clean := Build([]RollupRow{{Repo: "acme/web", Workflow: "ci", JobName: "ok", Jobs: 5, Successes: 5}}, nil,
		Options{Dataset: "p.d", Since: since, Until: until})
	tbuf.Reset()
	WriteText(&tbuf, clean)
	if !strings.Contains(tbuf.String(), "No ranked findings in this window.") {
		t.Errorf("unexpected clean text:\n%s", tbuf.String())
	}
}

func TestReadErrorsAndSanitization(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	bq := &fakeBQ{}

	for _, opts := range []Options{
		{Dataset: "p.d", Since: since, Until: until},
		{Project: "p", Dataset: "bad", Since: since, Until: until},
		{Project: "p", Dataset: "p.d", Repo: "bad", Since: since, Until: until},
		{Project: "p", Dataset: "p.d", Kind: "nope", Since: since, Until: until},
		{Project: "p", Dataset: "p.d", Since: until, Until: since},
		{Project: "p", Dataset: "p.d", Since: since, Until: until, MaxRows: MaxRowsLimit + 1},
	} {
		if _, err := Read(context.Background(), bq, opts); err == nil {
			t.Errorf("Read(%+v): want error", opts)
		}
	}
	if _, err := Read(context.Background(), nil, Options{Project: "p", Dataset: "p.d", Since: since, Until: until}); err == nil {
		t.Error("nil bq: want error")
	}

	sentinel := errors.New("boom")
	for _, view := range []string{ViewDailyRollup, ViewRegressions} {
		ebq := &fakeBQ{errs: map[string]error{view: sentinel}}
		_, err := Read(context.Background(), ebq, Options{Project: "p", Dataset: "p.d", Since: since, Until: until})
		if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), view) {
			t.Errorf("view %s error = %v", view, err)
		}
	}

	// Bad column value.
	badRow := &fakeBQ{res: map[string]Result{ViewDailyRollup: {Rows: []Row{{"jobs": "abc"}}}}}
	if _, err := Read(context.Background(), badRow, Options{Project: "p", Dataset: "p.d", Since: since, Until: until}); err == nil {
		t.Error("bad int: want error")
	}
	badReg := &fakeBQ{res: map[string]Result{ViewRegressions: {Rows: []Row{{"usd_30d": "xyz"}}}}}
	if _, err := Read(context.Background(), badReg, Options{Project: "p", Dataset: "p.d", Since: since, Until: until}); err == nil {
		t.Error("bad float: want error")
	}

	// Control characters and NaN/Inf safety.
	nan := math.NaN()
	rep := Build(nil, []RegressionRow{{
		Repo: "acme/web", Workflow: "ci\x1b[31m", JobName: "t\nest", StepName: "s\t1",
		Metric: "job_s", BaseN: 10, RecentN: 5, Score: &nan, Minutes30d: math.Inf(1),
	}}, Options{Dataset: "p.d", Since: since, Until: until})
	if rep.Items[0].Score != 0 {
		t.Errorf("expected non-finite score clamped to 0, got %v", rep.Items[0].Score)
	}
	var buf bytes.Buffer
	WriteText(&buf, rep)
	if strings.ContainsAny(buf.String(), "\x1b\r") {
		t.Errorf("control character leaked: %q", buf.String())
	}
	if !strings.Contains(buf.String(), "ci [31m / t est [s 1]") {
		t.Errorf("sanitized scope missing:\n%s", buf.String())
	}
}

func TestFormatHelpers(t *testing.T) {
	if got := FormatBytes(512); got != "512 B" {
		t.Errorf("FormatBytes(512) = %q", got)
	}
	if got := FormatBytes(1536); got != "1.5 KiB" {
		t.Errorf("FormatBytes(1536) = %q", got)
	}
	if got := usdText(-1.25); got != "-1.25 USD" {
		t.Errorf("text of a negative amount: %s", got)
	}
	if got := usd(-1.25); got != "-$1.25" {
		t.Errorf("usd(-1.25) = %q", got)
	}
}

// TestScaleUsesDaysOfTheJob: the values for 30 days use the days of each
// job in a window of 14 days, not the days of the install.
func TestScaleUsesDaysOfTheJob(t *testing.T) {
	until := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	day := func(d, jobs int, failedUSD float64) string {
		return fmt.Sprintf("2026-12-%02d|%d|0|0|0|0|%g", d, jobs, failedUSD)
	}
	days := func(from int, failedUSD float64) string {
		var out []string
		for d := from; d < 16; d++ {
			out = append(out, day(d, 40, failedUSD))
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct {
		name, days     string
		usd, from, min float64
	}{
		{"14 days", days(2, 1.6), 48, 14, 0},
		{"5 days", days(11, 1.6), 48, 5, 0},
		{"2 days", days(14, 1.6), 32, 2, 0}, // the shortest span is 3 days
		{"one old job, then 2 days", day(2, 1, 100) + "," + days(14, 1.6), 32, 2, 0},
	} {
		bq := &fakeBQ{res: map[string]Result{ViewDailyRollup: {Rows: []Row{
			{"repo": "acme/web", "jobs": "100", "failures": "5", "failed_est_usd": "1", "days": c.days},
			{"repo": "acme/old", "jobs": "100", "failures": "0", "days": days(2, 0)}}}}}
		opts := Options{Project: "p", Dataset: "p.d", Since: until.AddDate(0, 0, -14), Until: until}
		rep, err := Read(context.Background(), bq, opts)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Items) != 1 || math.Abs(rep.Items[0].USD30d-c.usd) > 0.01 || rep.Items[0].DataDays != c.from || rep.DataDays != c.from || rep.DataDaysMin != c.min {
			t.Errorf("%s: report %+v, want %v USD from %v days", c.name, rep, c.usd, c.from)
		}
		for _, bad := range []string{"x", "2026-12-02|1|0|0|0|0", "x|1|0|0|0|0|0", "2026-12-02|x|0|0|0|0|0", "2026-12-02|1|0|0|0|0|x"} {
			bq.res[ViewDailyRollup].Rows[0]["days"] = bad
			if _, err := Read(context.Background(), bq, opts); err == nil {
				t.Errorf("days %q gives no error", bad)
			}
		}
	}
}

// The default reads all rows that the limit allows: the cost is the same,
// because BigQuery bills the scan. A cut read says so above the totals.
func TestCutReadIsFirst(t *testing.T) {
	if DefaultMaxRows != MaxRowsLimit {
		t.Errorf("default %d, limit %d", DefaultMaxRows, MaxRowsLimit)
	}
	var b strings.Builder
	WriteText(&b, Report{Truncated: true, Summary: Summary{Jobs: 5}})
	i, j := strings.Index(b.String(), "reached the --max row limit"), strings.Index(b.String(), "Summary: ")
	if i < 0 || i > j || !strings.Contains(b.String(), "only a part of the jobs") {
		t.Errorf("the note is not above the totals:\n%s", b.String())
	}
	// A larger --max is no advice at the maximum.
	for rows, larger := range map[int]bool{MaxRowsLimit: false, 500: true} {
		b.Reset()
		WriteText(&b, Report{Truncated: true, MaxRows: rows})
		if s := b.String(); !strings.Contains(s, "shorter --since") || strings.Contains(s, "larger --max") != larger {
			t.Errorf("--max %d:\n%s", rows, s)
		}
	}
}
