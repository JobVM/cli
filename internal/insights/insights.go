// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package insights reads the JobVM BigQuery insights views
// (daily_rollup and regressions) and builds a short ranked report for
// the jobvm CLI. It uses the BigQuery interface so tests run with a fake.
package insights

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jobvm/cli/internal/span30"
)

// Report sources accepted by jobvm insights.
const (
	SourceViews    = "views"
	SourceFindings = "findings"
)

// Default limits and window bounds for view reads.
const (
	DefaultSinceDays = 14
	MaxSinceDays     = 3650
	DefaultLimit     = 10
	MaxLimit         = 200
	// DefaultMaxRows is the limit: BigQuery bills the bytes of the scan, not
	// the rows of the answer, so a small default saves nothing.
	DefaultMaxRows        = MaxRowsLimit
	MaxRowsLimit          = 10000
	DefaultMaxBytesBilled = int64(50 << 30) // 50 GiB
	// MinuteUSD weights one saved or lost minute against USD when ranking
	// items, matching internal/optimize.MinuteUSD.
	MinuteUSD = 0.05

	RegressionBaseDays   = 14
	RegressionRecentDays = 3

	cacheMissMinLookups = 5
	cacheMissMaxHitRate = 0.5
	minFailureUSD       = 0.01
	minFailureCount     = 2
	minUnusedVMUSD      = 0.01
)

// Ranked item kinds emitted from the insights views.
const (
	KindRegression   = "regression"
	KindFlaky        = "flaky"
	KindPreemption   = "preemption"
	KindOOM          = "oom"
	KindInfraFailure = "infra_failure"
	KindFailure      = "failure"
	KindUnusedVM     = "unused_vm"
	KindCacheMiss    = "cache_miss"
)

// View names queried by Read.
const (
	ViewDailyRollup = "daily_rollup"
	ViewRegressions = "regressions"
)

var knownKinds = []string{
	KindRegression,
	KindFlaky,
	KindPreemption,
	KindOOM,
	KindInfraFailure,
	KindFailure,
	KindUnusedVM,
	KindCacheMiss,
}

// KnownKinds returns a copy of the valid item kinds for filtering.
func KnownKinds() []string { return slices.Clone(knownKinds) }

// KnownKind reports whether k is a valid item kind.
func KnownKind(k string) bool { return slices.Contains(knownKinds, k) }

// Param is a named GoogleSQL query parameter.
type Param struct {
	Name  string
	Type  string // TIMESTAMP, STRING or INT64
	Value string
}

// Query is one read-only parameterized GoogleSQL query.
type Query struct {
	Name           string // short label, for example "daily_rollup"
	SQL            string
	Params         []Param
	MaxBytesBilled int64 // 0: DefaultMaxBytesBilled
}

// Row is one result row keyed by column name. SQL NULL values are omitted.
type Row map[string]string

// Result holds the rows and byte counts of one query.
type Result struct {
	Rows           []Row
	BytesProcessed int64
	BytesBilled    int64
}

// BigQuery runs read-only parameterized SQL queries against a project.
// Production uses the BigQuery REST API; tests use a fake.
type BigQuery interface {
	Query(ctx context.Context, project string, q Query) (Result, error)
}

var datasetRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9:-]|\.[a-z0-9])*\.[A-Za-z0-9_]+$`)

// ValidDataset reports whether s has the form PROJECT.DATASET using
// characters allowed in a BigQuery project ID and dataset ID.
func ValidDataset(s string) bool { return datasetRe.MatchString(s) }

// ValidRepo reports whether s has the form owner/name.
func ValidRepo(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	return ok && owner != "" && name != "" && !strings.Contains(name, "/")
}

// DefaultDataset returns the default insights dataset name created by
// Terraform for project and install: PROJECT.<install>_insights with
// hyphens replaced by underscores.
func DefaultDataset(project, install string) string {
	if install == "" {
		install = "jobvm"
	}
	return project + "." + strings.ReplaceAll(install, "-", "_") + "_insights"
}

// DailyRollupSQL returns the GoogleSQL query that sums daily_rollup by
// repository, workflow and job name. It uses @since, @until (TIMESTAMP),
// @repo (STRING) and @max (INT64).
func DailyRollupSQL(dataset string) string {
	return fmt.Sprintf(`-- JobVM insights: job totals from daily_rollup.
-- Filtered by day for partition pruning. days has the values of each day
-- that the report scales to 30 days: day, jobs, flaky_est_usd,
-- flaky_wait_minutes, preempted_est_usd, unused_vm_usd, failed_est_usd.
SELECT
  IFNULL(repo, '') AS repo,
  IFNULL(workflow, '') AS workflow,
  IFNULL(job_name, '') AS job_name,
  SUM(jobs) AS jobs,
  SUM(successes) AS successes,
  SUM(failures) AS failures,
  SUM(cancelled) AS cancelled,
  SUM(infra_failures) AS infra_failures,
  SUM(no_runner) AS no_runner,
  SUM(preempted_jobs) AS preempted_jobs,
  SUM(oom_jobs) AS oom_jobs,
  SUM(IFNULL(job_minutes, 0)) AS job_minutes,
  SUM(IFNULL(est_usd, 0)) AS est_usd,
  SUM(real_cost_usd) AS real_cost_usd,
  SUM(IFNULL(github_usd, 0)) AS github_usd,
  SUM(IFNULL(failed_est_usd, 0)) AS failed_est_usd,
  SUM(IFNULL(cancelled_est_usd, 0)) AS cancelled_est_usd,
  SUM(IFNULL(unused_vm_usd, 0)) AS unused_vm_usd,
  SUM(IFNULL(preempted_est_usd, 0)) AS preempted_est_usd,
  SUM(IFNULL(cache_hits, 0)) AS cache_hits,
  SUM(IFNULL(cache_misses, 0)) AS cache_misses,
  SUM(IFNULL(cache_restore_s, 0)) AS cache_restore_s,
  SUM(IFNULL(cache_upload_s, 0)) AS cache_upload_s,
  SUM(IFNULL(rerun_attempts, 0)) AS rerun_attempts,
  SUM(IFNULL(flaky_attempts, 0)) AS flaky_attempts,
  SUM(IFNULL(flaky_wait_minutes, 0)) AS flaky_wait_minutes,
  SUM(IFNULL(flaky_est_usd, 0)) AS flaky_est_usd,
  STRING_AGG(FORMAT('%%t|%%t|%%t|%%t|%%t|%%t|%%t', day, IFNULL(jobs, 0), IFNULL(flaky_est_usd, 0), IFNULL(flaky_wait_minutes, 0),
    IFNULL(preempted_est_usd, 0), IFNULL(unused_vm_usd, 0), IFNULL(failed_est_usd, 0)), ',' ORDER BY day) AS days
FROM `+"`%s.daily_rollup`"+`
WHERE day BETWEEN DATE(@since) AND DATE(@until)
  AND (@repo = '' OR repo = @repo)
GROUP BY 1, 2, 3
ORDER BY est_usd DESC, job_minutes DESC, repo, workflow, job_name
LIMIT @max`, dataset)
}

// RegressionsSQL returns the GoogleSQL query for active regressions
// (last 3 UTC days against the prior 14 UTC days). It uses @repo
// (STRING) and @max (INT64).
func RegressionsSQL(dataset string) string {
	return fmt.Sprintf(`-- JobVM insights: active regressions (last 3 UTC days vs prior 14 UTC days).
-- Scalar columns only; suspects are joined with commas.
SELECT
  IFNULL(repo, '') AS repo,
  IFNULL(workflow, '') AS workflow,
  IFNULL(job_name, '') AS job_name,
  IFNULL(step_name, '') AS step_name,
  IFNULL(step_key, '') AS step_key,
  IFNULL(recent_step, '') AS recent_step,
  IFNULL(step, '') AS step,
  IFNULL(machine_type, '') AS machine_type,
  IFNULL(metric, '') AS metric,
  base_n,
  base_median,
  recent_n,
  recent_median,
  change,
  change_share,
  score,
  jobs_30d,
  minutes_30d,
  usd_30d,
  ARRAY_TO_STRING(suspects, ',') AS suspects
FROM `+"`%s.regressions`"+`
WHERE (@repo = '' OR repo = @repo)
ORDER BY IFNULL(usd_30d, 0) + 0.05 * IFNULL(minutes_30d, 0) DESC, recent_n DESC, 1, 2, 3, 9, 5
LIMIT @max`, dataset)
}

// Options configures Read and Build.
type Options struct {
	Project        string
	Install        string
	Dataset        string
	Repo           string // optional owner/name filter
	Kind           string // optional kind filter
	Since          time.Time
	Until          time.Time
	Limit          int   // 0: DefaultLimit
	MaxRows        int   // 0: DefaultMaxRows
	MaxBytesBilled int64 // 0: DefaultMaxBytesBilled
}

// RollupRow is one aggregated row returned by DailyRollupSQL.
type RollupRow struct {
	Repo             string
	Workflow         string
	JobName          string
	Jobs             int64
	Successes        int64
	Failures         int64
	Cancelled        int64
	InfraFailures    int64
	NoRunner         int64
	PreemptedJobs    int64
	OOMJobs          int64
	JobMinutes       float64
	EstUSD           float64
	RealCostUSD      *float64
	GitHubUSD        float64
	FailedEstUSD     float64
	CancelledEstUSD  float64
	UnusedVMUSD      float64
	PreemptedEstUSD  float64
	CacheHits        int64
	CacheMisses      int64
	CacheRestoreS    float64
	CacheUploadS     float64
	RerunAttempts    int64
	FlakyAttempts    int64
	FlakyWaitMinutes float64
	FlakyEstUSD      float64
	// Days are the parts of the row that the report scales to 30 days, for
	// each day. Without them, the values of the row are for the full window.
	Days []RollupDay
}

// RollupDay is one day of a RollupRow.
type RollupDay struct {
	Day                           time.Time
	Jobs                          int64
	FlakyEstUSD, FlakyWaitMinutes float64
	PreemptedEstUSD, UnusedVMUSD  float64
	FailedEstUSD                  float64
}

// per30 are the values of a row for 30 days, and their days of data
// (internal/span30: from the first day of this job).
func (r RollupRow) per30(w span30.Window, all span30.Span) (RollupDay, span30.Span) {
	days := r.daysOr(w)
	span := w.Group(all, counts(days))
	var out RollupDay
	for _, d := range days {
		if !span.Has(d.Day) {
			continue
		}
		out.FlakyEstUSD += finite(d.FlakyEstUSD) * span.Scale()
		out.FlakyWaitMinutes += finite(d.FlakyWaitMinutes) * span.Scale()
		out.PreemptedEstUSD += finite(d.PreemptedEstUSD) * span.Scale()
		out.UnusedVMUSD += finite(d.UnusedVMUSD) * span.Scale()
		out.FailedEstUSD += finite(d.FailedEstUSD) * span.Scale()
	}
	return out, span
}

// daysOr are the days of the row. A row without days is one day at the
// start of the window.
func (r RollupRow) daysOr(w span30.Window) []RollupDay {
	days := r.Days
	if len(days) == 0 {
		days = []RollupDay{{Day: w.Since, Jobs: r.Jobs, FlakyEstUSD: r.FlakyEstUSD, FlakyWaitMinutes: r.FlakyWaitMinutes,
			PreemptedEstUSD: r.PreemptedEstUSD, UnusedVMUSD: r.UnusedVMUSD, FailedEstUSD: r.FailedEstUSD}}
	}
	return days
}

// counts are the jobs of each day.
func counts(days []RollupDay) []span30.Count {
	out := make([]span30.Count, len(days))
	for i, d := range days {
		out[i] = span30.Count{At: d.Day, N: max(d.Jobs, 1)}
	}
	return out
}

// RegressionRow is one row returned by RegressionsSQL.
type RegressionRow struct {
	Repo         string
	Workflow     string
	JobName      string
	StepName     string
	StepKey      string
	RecentStep   string
	Step         string
	MachineType  string
	Metric       string
	BaseN        int64
	BaseMedian   float64
	RecentN      int64
	RecentMedian float64
	Change       float64
	ChangeShare  float64
	Score        *float64
	Jobs30d      float64
	Minutes30d   float64
	USD30d       float64
	Suspects     []string
}

// Summary holds window totals across the matching job keys.
type Summary struct {
	Jobs             int64    `json:"jobs"`
	Successes        int64    `json:"successes"`
	Failures         int64    `json:"failures"`
	Cancelled        int64    `json:"cancelled"`
	InfraFailures    int64    `json:"infra_failures"`
	NoRunner         int64    `json:"no_runner"`
	PreemptedJobs    int64    `json:"preempted_jobs"`
	OOMJobs          int64    `json:"oom_jobs"`
	JobGroups        int      `json:"job_groups"`
	JobMinutes       float64  `json:"job_minutes"`
	EstUSD           float64  `json:"est_usd"`
	RealCostUSD      *float64 `json:"real_cost_usd,omitempty"`
	GitHubUSD        float64  `json:"github_usd"`
	SavedVsGitHubUSD float64  `json:"saved_vs_github_usd"`
	FailedEstUSD     float64  `json:"failed_est_usd"`
	CancelledEstUSD  float64  `json:"cancelled_est_usd"`
	UnusedVMUSD      float64  `json:"unused_vm_usd"`
	PreemptedEstUSD  float64  `json:"preempted_est_usd"`
	FlakyAttempts    int64    `json:"flaky_attempts"`
	FlakyWaitMinutes float64  `json:"flaky_wait_minutes"`
	FlakyEstUSD      float64  `json:"flaky_est_usd"`
	CacheHits        int64    `json:"cache_hits"`
	CacheMisses      int64    `json:"cache_misses"`
	CacheHitRatePct  *float64 `json:"cache_hit_rate_pct,omitempty"`
	Regressions      int      `json:"regressions"`
}

// Item is one ranked finding built from the insights views.
type Item struct {
	Rank       int     `json:"rank"`
	Kind       string  `json:"kind"`
	View       string  `json:"view"`
	Repo       string  `json:"repo,omitempty"`
	Workflow   string  `json:"workflow,omitempty"`
	Job        string  `json:"job,omitempty"`
	Step       string  `json:"step,omitempty"`
	Metric     string  `json:"metric,omitempty"`
	Count      int64   `json:"count"`
	USD30d     float64 `json:"usd_30d"`
	Minutes30d float64 `json:"minutes_30d"`
	// DataDays are the days of data of USD30d and Minutes30d; 0: not known
	// (no number, or a regression).
	DataDays float64  `json:"data_days,omitempty"`
	FewRuns  bool     `json:"few_runs,omitempty"` // DataDays are of the install (span30)
	Score    float64  `json:"score"`
	Summary  string   `json:"summary"`
	Suspects []string `json:"suspects,omitempty"`
	Action   string   `json:"action,omitempty"`
}

// Scope returns a short label of the form "repo / workflow / job [step]".
func (it Item) Scope() string {
	var parts []string
	for _, p := range []string{it.Repo, it.Workflow, it.Job} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	out := strings.Join(parts, " / ")
	if out == "" {
		out = "install"
	}
	if it.Step != "" {
		out += " [" + it.Step + "]"
	}
	return out
}

// Report is the ranked output of Read and Build.
type Report struct {
	Source         string    `json:"source"`
	Install        string    `json:"install"`
	Dataset        string    `json:"dataset"`
	Repo           string    `json:"repo,omitempty"`
	Kind           string    `json:"kind,omitempty"`
	Since          time.Time `json:"since"`
	Until          time.Time `json:"until"`
	BytesProcessed int64     `json:"bytes_processed,omitempty"`
	BytesBilled    int64     `json:"bytes_billed,omitempty"`
	Truncated      bool      `json:"truncated"`
	MaxRows        int       `json:"-"` // the row limit of each query
	// DataDays are the days of data that the values for 30 days of
	// daily_rollup come from (internal/span30). When the items have
	// different days, it is the largest, and DataDaysMin is the smallest.
	DataDays    float64 `json:"data_days"`
	DataDaysMin float64 `json:"data_days_min,omitempty"`
	// FewRuns is the count of the items of jobs with less than 10 runs.
	FewRuns int          `json:"few_runs,omitempty"`
	Days    span30.Range `json:"-"`
	Total   int          `json:"total"`
	Limit   int          `json:"limit"`
	Summary Summary      `json:"summary"`
	Items   []Item       `json:"items"`
}

// Read queries daily_rollup and regressions through bq and returns a
// ranked Report.
func Read(ctx context.Context, bq BigQuery, opts Options) (Report, error) {
	if bq == nil {
		return Report{}, errors.New("insights: BigQuery client is required")
	}
	if opts.Project == "" {
		return Report{}, errors.New("insights: project is required")
	}
	if !ValidDataset(opts.Dataset) {
		return Report{}, fmt.Errorf("insights: dataset %q: want PROJECT.DATASET", opts.Dataset)
	}
	if opts.Repo != "" && !ValidRepo(opts.Repo) {
		return Report{}, fmt.Errorf("insights: repo %q: want owner/name", opts.Repo)
	}
	if opts.Kind != "" && !KnownKind(opts.Kind) {
		return Report{}, fmt.Errorf("insights: kind %q: want one of %s", opts.Kind, strings.Join(knownKinds, ", "))
	}
	until := opts.Until.UTC()
	if until.IsZero() {
		until = time.Now().UTC()
	}
	since := opts.Since.UTC()
	if since.IsZero() {
		since = until.AddDate(0, 0, -DefaultSinceDays)
	}
	if !since.Before(until) {
		return Report{}, fmt.Errorf("insights: since %s is not before until %s", since.Format(time.RFC3339), until.Format(time.RFC3339))
	}
	opts.Since, opts.Until = since, until
	maxRows := opts.MaxRows
	if maxRows <= 0 {
		maxRows = DefaultMaxRows
	}
	if maxRows > MaxRowsLimit {
		return Report{}, fmt.Errorf("insights: max rows %d exceeds %d", maxRows, MaxRowsLimit)
	}
	maxBilled := opts.MaxBytesBilled
	if maxBilled <= 0 {
		maxBilled = DefaultMaxBytesBilled
	}
	ts := func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05.999999") + "+00" }

	rollupRes, err := bq.Query(ctx, opts.Project, Query{
		Name:           ViewDailyRollup,
		SQL:            DailyRollupSQL(opts.Dataset),
		MaxBytesBilled: maxBilled,
		Params: []Param{
			{Name: "since", Type: "TIMESTAMP", Value: ts(since)},
			{Name: "until", Type: "TIMESTAMP", Value: ts(until)},
			{Name: "repo", Type: "STRING", Value: opts.Repo},
			{Name: "max", Type: "INT64", Value: strconv.Itoa(maxRows)},
		},
	})
	if err != nil {
		return Report{}, fmt.Errorf("insights: %s: %w", ViewDailyRollup, err)
	}
	rollups := make([]RollupRow, 0, len(rollupRes.Rows))
	for _, row := range rollupRes.Rows {
		r, err := decodeRollup(row)
		if err != nil {
			return Report{}, fmt.Errorf("insights: %s: %w", ViewDailyRollup, err)
		}
		rollups = append(rollups, r)
	}

	regRes, err := bq.Query(ctx, opts.Project, Query{
		Name:           ViewRegressions,
		SQL:            RegressionsSQL(opts.Dataset),
		MaxBytesBilled: maxBilled,
		Params: []Param{
			{Name: "repo", Type: "STRING", Value: opts.Repo},
			{Name: "max", Type: "INT64", Value: strconv.Itoa(maxRows)},
		},
	})
	if err != nil {
		return Report{}, fmt.Errorf("insights: %s: %w", ViewRegressions, err)
	}
	regs := make([]RegressionRow, 0, len(regRes.Rows))
	for _, row := range regRes.Rows {
		r, err := decodeRegression(row)
		if err != nil {
			return Report{}, fmt.Errorf("insights: %s: %w", ViewRegressions, err)
		}
		regs = append(regs, r)
	}

	rep := Build(rollups, regs, opts)
	rep.BytesProcessed = rollupRes.BytesProcessed + regRes.BytesProcessed
	rep.BytesBilled = rollupRes.BytesBilled + regRes.BytesBilled
	rep.MaxRows = maxRows
	rep.Truncated = len(rollups) >= maxRows || len(regs) >= maxRows
	return rep, nil
}

// Build aggregates rollups and regressions into a deterministically
// ranked Report.
func Build(rollups []RollupRow, regressions []RegressionRow, opts Options) Report {
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	until := opts.Until.UTC()
	since := opts.Since.UTC()
	// The view has days: the first one counts in full.
	win := span30.Window{Since: since.Truncate(24 * time.Hour), Until: until}
	var dataDays span30.Range
	var read []span30.Count
	for _, r := range rollups {
		if opts.Repo != "" && r.Repo != opts.Repo {
			continue
		}
		read = append(read, counts(r.daysOr(win))...)
	}
	all := win.Of(read)

	var sum Summary
	var realSum float64
	hasReal := false
	var items []Item

	for _, r := range rollups {
		if opts.Repo != "" && r.Repo != opts.Repo {
			continue
		}
		sum.JobGroups++
		sum.Jobs += r.Jobs
		sum.Successes += r.Successes
		sum.Failures += r.Failures
		sum.Cancelled += r.Cancelled
		sum.InfraFailures += r.InfraFailures
		sum.NoRunner += r.NoRunner
		sum.PreemptedJobs += r.PreemptedJobs
		sum.OOMJobs += r.OOMJobs
		sum.JobMinutes += finite(r.JobMinutes)
		sum.EstUSD += finite(r.EstUSD)
		if r.RealCostUSD != nil && !isBad(*r.RealCostUSD) {
			hasReal = true
			realSum += *r.RealCostUSD
		}
		sum.GitHubUSD += finite(r.GitHubUSD)
		sum.FailedEstUSD += finite(r.FailedEstUSD)
		sum.CancelledEstUSD += finite(r.CancelledEstUSD)
		sum.UnusedVMUSD += finite(r.UnusedVMUSD)
		sum.PreemptedEstUSD += finite(r.PreemptedEstUSD)
		sum.FlakyAttempts += r.FlakyAttempts
		sum.FlakyWaitMinutes += finite(r.FlakyWaitMinutes)
		sum.FlakyEstUSD += finite(r.FlakyEstUSD)
		sum.CacheHits += r.CacheHits
		sum.CacheMisses += r.CacheMisses

		per30, span := r.per30(win, all)
		for _, it := range rollupItems(r, per30) {
			if it.USD30d > 0 || it.Minutes30d > 0 {
				it.DataDays, it.FewRuns = span.Days(), span.Few()
				if opts.Kind == "" || it.Kind == opts.Kind {
					dataDays.Add(span)
				}
			}
			items = append(items, it)
		}
	}

	for _, r := range regressions {
		if opts.Repo != "" && r.Repo != opts.Repo {
			continue
		}
		sum.Regressions++
		items = append(items, regressionItem(r))
	}

	sum.JobMinutes = round1(sum.JobMinutes)
	sum.EstUSD = round2(sum.EstUSD)
	if hasReal {
		v := round2(realSum)
		sum.RealCostUSD = &v
	}
	sum.GitHubUSD = round2(sum.GitHubUSD)
	if sum.GitHubUSD > 0 {
		sum.SavedVsGitHubUSD = round2(sum.GitHubUSD - sum.EstUSD)
	}
	sum.FailedEstUSD = round2(sum.FailedEstUSD)
	sum.CancelledEstUSD = round2(sum.CancelledEstUSD)
	sum.UnusedVMUSD = round2(sum.UnusedVMUSD)
	sum.PreemptedEstUSD = round2(sum.PreemptedEstUSD)
	sum.FlakyWaitMinutes = round1(sum.FlakyWaitMinutes)
	sum.FlakyEstUSD = round2(sum.FlakyEstUSD)
	if lookups := sum.CacheHits + sum.CacheMisses; lookups > 0 {
		pct := round1(100 * float64(sum.CacheHits) / float64(lookups))
		sum.CacheHitRatePct = &pct
	}

	if opts.Kind != "" {
		items = slices.DeleteFunc(items, func(it Item) bool { return it.Kind != opts.Kind })
	}
	for i := range items {
		items[i].USD30d = round2(finite(items[i].USD30d))
		items[i].Minutes30d = round1(finite(items[i].Minutes30d))
		items[i].Score = round2(items[i].USD30d + MinuteUSD*items[i].Minutes30d)
	}
	slices.SortStableFunc(items, compareItems)
	for i := range items {
		items[i].Rank = i + 1
	}
	total := len(items)
	if len(items) > limit {
		items = items[:limit]
	}
	if items == nil {
		items = []Item{}
	}
	install := opts.Install
	if install == "" {
		install = "jobvm"
	}
	daysMin, days := dataDays.Days()
	return Report{
		Source:   SourceViews,
		Install:  install,
		Dataset:  opts.Dataset,
		Repo:     opts.Repo,
		Kind:     opts.Kind,
		Since:    since,
		Until:    until,
		DataDays: days, DataDaysMin: daysMin, FewRuns: dataDays.Few(), Days: dataDays,
		Total:   total,
		Limit:   limit,
		Summary: sum,
		Items:   items,
	}
}

// rollupItems are the items of a row. m has its values for 30 days.
func rollupItems(r RollupRow, m RollupDay) []Item {
	var out []Item
	base := Item{View: ViewDailyRollup, Repo: r.Repo, Workflow: r.Workflow, Job: r.JobName}
	if r.FlakyAttempts > 0 {
		it := base
		it.Kind = KindFlaky
		it.Count = r.FlakyAttempts
		it.USD30d = m.FlakyEstUSD
		it.Minutes30d = m.FlakyWaitMinutes
		it.Summary = fmt.Sprintf("%d flaky attempts (%d reruns, %d jobs)", r.FlakyAttempts, r.RerunAttempts, r.Jobs)
		it.Action = "Stabilize the flaky job or step; inspect rerun_facts."
		out = append(out, it)
	}
	if r.OOMJobs > 0 {
		it := base
		it.Kind = KindOOM
		it.Count = r.OOMJobs
		it.Summary = fmt.Sprintf("%d of %d jobs ran out of memory (OOM kill)", r.OOMJobs, r.Jobs)
		it.Action = "Raise ram= or run jobvm rightsize."
		out = append(out, it)
	}
	if r.PreemptedJobs > 0 {
		it := base
		it.Kind = KindPreemption
		it.Count = r.PreemptedJobs
		it.USD30d = m.PreemptedEstUSD
		it.Summary = fmt.Sprintf("%d of %d jobs preempted (%s est. in window)", r.PreemptedJobs, r.Jobs, usd(r.PreemptedEstUSD))
		it.Action = "Use on-demand (spot=false) or another zone for long jobs."
		out = append(out, it)
	}
	if r.InfraFailures > 0 {
		it := base
		it.Kind = KindInfraFailure
		it.Count = r.InfraFailures
		it.Summary = fmt.Sprintf("%d of %d jobs had an infra failure", r.InfraFailures, r.Jobs)
		if r.NoRunner > 0 {
			it.Summary += fmt.Sprintf(" (%d no_runner)", r.NoRunner)
		}
		it.Action = "Run jobvm doctor and jobvm timeline to inspect failure classes."
		out = append(out, it)
	}
	if finite(r.UnusedVMUSD) >= minUnusedVMUSD {
		it := base
		it.Kind = KindUnusedVM
		it.Count = r.Jobs
		it.USD30d = m.UnusedVMUSD
		it.Summary = fmt.Sprintf("%s in VMs that ran no job (%d jobs)", usd(r.UnusedVMUSD), r.Jobs)
		it.Action = "Inspect launch, swap and vm.deleted events with jobvm events."
		out = append(out, it)
	}
	if r.Failures >= minFailureCount || (r.Failures > 0 && finite(r.FailedEstUSD) >= minFailureUSD) {
		it := base
		it.Kind = KindFailure
		it.Count = r.Failures
		it.USD30d = m.FailedEstUSD
		pct := 0.0
		if r.Jobs > 0 {
			pct = 100 * float64(r.Failures) / float64(r.Jobs)
		}
		it.Summary = fmt.Sprintf("%d of %d jobs failed (%.0f%%, %s est.)", r.Failures, r.Jobs, pct, usd(r.FailedEstUSD))
		it.Action = "Fix recurring failures or fail fast on earlier checks."
		out = append(out, it)
	}
	if lookups := r.CacheHits + r.CacheMisses; lookups >= cacheMissMinLookups {
		rate := float64(r.CacheHits) / float64(lookups)
		if rate < cacheMissMaxHitRate {
			it := base
			it.Kind = KindCacheMiss
			it.Count = r.CacheMisses
			it.Summary = fmt.Sprintf("%.0f%% cache hit rate (%d hits, %d misses)", 100*rate, r.CacheHits, r.CacheMisses)
			it.Action = "Run jobvm cache report to inspect keys and restore times."
			out = append(out, it)
		}
	}
	return out
}

func regressionItem(r RegressionRow) Item {
	step := cmp.Or(r.StepName, r.StepKey, r.RecentStep, r.Step)
	pct := 100 * finite(r.ChangeShare)
	var span string
	if r.Metric == "cost_usd" {
		span = fmt.Sprintf("%s -> %s", usd(r.BaseMedian), usd(r.RecentMedian))
	} else {
		span = fmt.Sprintf("%.1fs -> %.1fs", finite(r.BaseMedian), finite(r.RecentMedian))
	}
	summary := fmt.Sprintf("%s median %s (+%.0f%%, %d runs vs %d base)", r.Metric, span, pct, r.RecentN, r.BaseN)
	if r.MachineType != "" {
		summary += " on " + r.MachineType
	}
	if r.Score != nil && !isBad(*r.Score) {
		summary += fmt.Sprintf(" (z=%.1f)", *r.Score)
	}
	if len(r.Suspects) > 0 {
		summary += "; suspects: " + strings.Join(r.Suspects, ", ")
	}
	return Item{
		Kind:       KindRegression,
		View:       ViewRegressions,
		Repo:       r.Repo,
		Workflow:   r.Workflow,
		Job:        r.JobName,
		Step:       step,
		Metric:     r.Metric,
		Count:      r.RecentN,
		USD30d:     finite(r.USD30d),
		Minutes30d: finite(r.Minutes30d),
		Summary:    summary,
		Suspects:   slices.Clone(r.Suspects),
		Action:     "Check commits and suspects in the last 3 UTC days.",
	}
}

func compareItems(a, b Item) int {
	return cmp.Or(
		cmp.Compare(b.Score, a.Score),
		cmp.Compare(b.Count, a.Count),
		cmp.Compare(a.Kind, b.Kind),
		cmp.Compare(a.Repo, b.Repo),
		cmp.Compare(a.Workflow, b.Workflow),
		cmp.Compare(a.Job, b.Job),
		cmp.Compare(a.Step, b.Step),
		cmp.Compare(a.Metric, b.Metric),
	)
}

// WriteJSON writes rep as indented JSON to out.
func WriteJSON(out io.Writer, rep Report) error {
	if rep.Items == nil {
		rep.Items = []Item{}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

// WriteText writes a short ranked report to out. Untrusted text from
// GitHub names has ASCII control characters replaced with spaces.
func WriteText(out io.Writer, rep Report) {
	fmt.Fprintf(out, "Insights report: install %s (dataset %s)\n", CleanText(rep.Install), CleanText(rep.Dataset))
	days := rep.Until.Sub(rep.Since).Hours() / 24
	win := fmt.Sprintf("%.0fd", math.Round(days))
	if days < 1 {
		win = fmt.Sprintf("%.1fh", rep.Until.Sub(rep.Since).Hours())
	}
	fmt.Fprintf(out, "Window: %s to %s UTC (%s; regressions compare last %dd vs prior %dd)\n",
		rep.Since.UTC().Format("2006-01-02"), rep.Until.UTC().Format("2006-01-02"), win, RegressionRecentDays, RegressionBaseDays)
	if rep.Repo != "" || rep.Kind != "" {
		var fs []string
		if rep.Repo != "" {
			fs = append(fs, "repo="+CleanText(rep.Repo))
		}
		if rep.Kind != "" {
			fs = append(fs, "kind="+rep.Kind)
		}
		fmt.Fprintf(out, "Filters: %s\n", strings.Join(fs, ", "))
	}
	s := rep.Summary
	if rep.Truncated {
		next := "Use a shorter --since or --repo."
		if rep.MaxRows > 0 && rep.MaxRows < MaxRowsLimit {
			next = fmt.Sprintf("Use a larger --max (at most %d), a shorter --since or --repo.", MaxRowsLimit)
		}
		fmt.Fprintln(out, "Note: a BigQuery query reached the --max row limit. The totals and the ranks have only a part of the jobs. "+next)
	}
	costPart := fmt.Sprintf("%s est.", usdText(s.EstUSD))
	if s.RealCostUSD != nil {
		costPart += fmt.Sprintf(", %s real", usdText(*s.RealCostUSD))
	}
	if s.GitHubUSD > 0 {
		costPart += fmt.Sprintf(" (%s GitHub, %s saved)", usdText(s.GitHubUSD), usdText(s.SavedVsGitHubUSD))
	}
	fmt.Fprintf(out, "Summary: %d jobs (%d ok, %d failed, %d cancelled), %.1f min, %s\n",
		s.Jobs, s.Successes, s.Failures, s.Cancelled, s.JobMinutes, costPart)

	var waste []string
	if s.FailedEstUSD > 0 {
		waste = append(waste, "failed "+usdText(s.FailedEstUSD))
	}
	if s.CancelledEstUSD > 0 {
		waste = append(waste, "cancelled "+usdText(s.CancelledEstUSD))
	}
	if s.UnusedVMUSD > 0 {
		waste = append(waste, "unused VMs "+usdText(s.UnusedVMUSD))
	}
	if s.PreemptedJobs > 0 || s.PreemptedEstUSD > 0 {
		waste = append(waste, fmt.Sprintf("preempted %s (%d)", usdText(s.PreemptedEstUSD), s.PreemptedJobs))
	}
	if s.FlakyAttempts > 0 {
		waste = append(waste, fmt.Sprintf("flaky %s (%d, %.1f min)", usdText(s.FlakyEstUSD), s.FlakyAttempts, s.FlakyWaitMinutes))
	}
	if s.OOMJobs > 0 {
		waste = append(waste, fmt.Sprintf("OOM %d", s.OOMJobs))
	}
	if s.InfraFailures > 0 {
		waste = append(waste, fmt.Sprintf("infra %d", s.InfraFailures))
	}
	if len(waste) > 0 {
		fmt.Fprintf(out, "Waste: %s\n", strings.Join(waste, ", "))
	} else {
		fmt.Fprintln(out, "Waste: none")
	}
	if s.CacheHitRatePct != nil {
		fmt.Fprintf(out, "Cache: %.0f%% hit rate (%d hits, %d misses)\n", *s.CacheHitRatePct, s.CacheHits, s.CacheMisses)
	}
	if rep.BytesBilled > 0 {
		fmt.Fprintf(out, "Query: %s billed (%s processed)\n", FormatBytes(rep.BytesBilled), FormatBytes(rep.BytesProcessed))
	} else if rep.BytesProcessed > 0 {
		fmt.Fprintf(out, "Query: 0 B billed (%s processed)\n", FormatBytes(rep.BytesProcessed))
	}
	if len(rep.Items) == 0 {
		fmt.Fprintln(out)
		if s.Jobs == 0 && s.Regressions == 0 && rep.Repo != "" {
			fmt.Fprintf(out, "No job data of %s in this time. Check the name (OWNER/REPO, with the same upper and lower case as on GitHub), or use a longer --since.\n", CleanText(rep.Repo))
		} else if s.Jobs == 0 && s.Regressions == 0 {
			fmt.Fprintln(out, "No jobs in this window. Check --dataset, --since, or that Terraform insights = true.")
		} else {
			fmt.Fprintln(out, "No ranked findings in this window.")
		}
		return
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "RANK\tKIND\tSCOPE\tCOUNT\tUSD/30D\tMIN/30D\tDETAIL")
	for _, it := range rep.Items {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%.2f\t%s\t%s\n",
			it.Rank, it.Kind, CleanText(it.Scope()), it.Count, it.USD30d, fmtMin(it.Minutes30d), textUSD(CleanText(it.Summary)))
	}
	tw.Flush()
	fmt.Fprintln(out)
	if t := rep.Days.Text(); t != "" {
		fmt.Fprintf(out, "Source of the values for 30 days: %s. The regressions compare the last 3 days.\n", t)
	}
	if rep.Total > len(rep.Items) {
		fmt.Fprintf(out, "Showing %d of %d ranked items (score = USD/30d + %.2f * min/30d). Use --limit or --json for more.\n",
			len(rep.Items), rep.Total, MinuteUSD)
	} else {
		fmt.Fprintf(out, "Showing %d ranked items (score = USD/30d + %.2f * min/30d). Use --json for machine-readable output.\n",
			len(rep.Items), MinuteUSD)
	}
}

// CleanText replaces control and non-printable characters (including C1
// controls and bidi overrides) with spaces so untrusted names cannot break
// terminal columns or inject escape sequences.
func CleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}

// FormatBytes formats a byte count using binary units (B, KiB, MiB, GiB, TiB).
func FormatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

func fmtMin(v float64) string {
	if v > 0 && v < 10 {
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.0f", v)
}

func usd(v float64) string {
	if isBad(v) {
		return "$0.00"
	}
	if v < 0 {
		return fmt.Sprintf("-$%.2f", -v)
	}
	return fmt.Sprintf("$%.2f", v)
}

// usdText is an amount in the text output, as in the other commands. The
// summary of an item (usd) is a value of --json, so it keeps its form there.
func usdText(v float64) string { return textUSD(usd(v)) }

var reDollar = regexp.MustCompile(`\$(\d+\.\d\d)`)

// textUSD writes each amount of a text as "3.52 USD".
func textUSD(s string) string { return reDollar.ReplaceAllString(s, "$1 USD") }

func isBad(v float64) bool { return math.IsNaN(v) || math.IsInf(v, 0) }
func finite(v float64) float64 {
	if isBad(v) {
		return 0
	}
	return v
}
func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }

func rowInt(row Row, k string) (int64, error) {
	s, ok := row[k]
	if !ok {
		return 0, nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("column %s: %q", k, s)
	}
	return v, nil
}

func rowFloat(row Row, k string) (float64, error) {
	s, ok := row[k]
	if !ok {
		return 0, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("column %s: %q", k, s)
	}
	return v, nil
}

func rowFloatPtr(row Row, k string) (*float64, error) {
	if _, ok := row[k]; !ok {
		return nil, nil
	}
	v, err := rowFloat(row, k)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func decodeRollup(row Row) (RollupRow, error) {
	var err error
	setI := func(dst *int64, k string) {
		if err == nil {
			*dst, err = rowInt(row, k)
		}
	}
	setF := func(dst *float64, k string) {
		if err == nil {
			*dst, err = rowFloat(row, k)
		}
	}
	r := RollupRow{Repo: row["repo"], Workflow: row["workflow"], JobName: row["job_name"]}
	setI(&r.Jobs, "jobs")
	setI(&r.Successes, "successes")
	setI(&r.Failures, "failures")
	setI(&r.Cancelled, "cancelled")
	setI(&r.InfraFailures, "infra_failures")
	setI(&r.NoRunner, "no_runner")
	setI(&r.PreemptedJobs, "preempted_jobs")
	setI(&r.OOMJobs, "oom_jobs")
	setF(&r.JobMinutes, "job_minutes")
	setF(&r.EstUSD, "est_usd")
	if err == nil {
		r.RealCostUSD, err = rowFloatPtr(row, "real_cost_usd")
	}
	setF(&r.GitHubUSD, "github_usd")
	setF(&r.FailedEstUSD, "failed_est_usd")
	setF(&r.CancelledEstUSD, "cancelled_est_usd")
	setF(&r.UnusedVMUSD, "unused_vm_usd")
	setF(&r.PreemptedEstUSD, "preempted_est_usd")
	setI(&r.CacheHits, "cache_hits")
	setI(&r.CacheMisses, "cache_misses")
	setF(&r.CacheRestoreS, "cache_restore_s")
	setF(&r.CacheUploadS, "cache_upload_s")
	setI(&r.RerunAttempts, "rerun_attempts")
	setI(&r.FlakyAttempts, "flaky_attempts")
	setF(&r.FlakyWaitMinutes, "flaky_wait_minutes")
	setF(&r.FlakyEstUSD, "flaky_est_usd")
	if v := row["days"]; v != "" && err == nil {
		r.Days, err = decodeDays(v)
	}
	return r, err
}

// decodeDays reads the column days of DailyRollupSQL.
func decodeDays(v string) ([]RollupDay, error) {
	var out []RollupDay
	for s := range strings.SplitSeq(v, ",") {
		f := strings.Split(s, "|")
		bad := fmt.Errorf("column days: want a day and 6 numbers, got %q", s)
		if len(f) != 7 {
			return nil, bad
		}
		var d RollupDay
		var err error
		if d.Day, err = time.Parse(time.DateOnly, f[0]); err != nil {
			return nil, bad
		}
		if d.Jobs, err = strconv.ParseInt(f[1], 10, 64); err != nil {
			return nil, bad
		}
		for i, dst := range []*float64{&d.FlakyEstUSD, &d.FlakyWaitMinutes, &d.PreemptedEstUSD, &d.UnusedVMUSD, &d.FailedEstUSD} {
			if *dst, err = strconv.ParseFloat(f[i+2], 64); err != nil {
				return nil, bad
			}
		}
		out = append(out, d)
	}
	return out, nil
}

func decodeRegression(row Row) (RegressionRow, error) {
	var err error
	setI := func(dst *int64, k string) {
		if err == nil {
			*dst, err = rowInt(row, k)
		}
	}
	setF := func(dst *float64, k string) {
		if err == nil {
			*dst, err = rowFloat(row, k)
		}
	}
	r := RegressionRow{
		Repo:        row["repo"],
		Workflow:    row["workflow"],
		JobName:     row["job_name"],
		StepName:    row["step_name"],
		StepKey:     row["step_key"],
		RecentStep:  row["recent_step"],
		Step:        row["step"],
		MachineType: row["machine_type"],
		Metric:      row["metric"],
	}
	setI(&r.BaseN, "base_n")
	setF(&r.BaseMedian, "base_median")
	setI(&r.RecentN, "recent_n")
	setF(&r.RecentMedian, "recent_median")
	setF(&r.Change, "change")
	setF(&r.ChangeShare, "change_share")
	if err == nil {
		r.Score, err = rowFloatPtr(row, "score")
	}
	setF(&r.Jobs30d, "jobs_30d")
	setF(&r.Minutes30d, "minutes_30d")
	setF(&r.USD30d, "usd_30d")
	if s := strings.TrimSpace(row["suspects"]); s != "" {
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				r.Suspects = append(r.Suspects, p)
			}
		}
	}
	return r, err
}
