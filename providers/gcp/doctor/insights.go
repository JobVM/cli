// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The doctor check gcp.insights-coverage: the share of the jobs that have
// each insights record, from the view coverage_daily
// (terraform/insights/coverage_daily.sql). See
// the design notes.

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// CoverageDays is the period of the doctor check gcp.insights-coverage:
// the last complete day and the days before it as the baseline.
const CoverageDays = 8

const (
	// CoverageTimelineWarn: a share of job.timeline lines for each
	// completed webhook below this warns (lost lines).
	CoverageTimelineWarn = 95.0
	// CoverageDropWarn: a drop of a share by this many points against
	// the median of the days before warns.
	CoverageDropWarn = 20.0
	// coverageMinJobs: a day with fewer jobs gives no warning (noise).
	coverageMinJobs = 10
)

var datasetRe = regexp.MustCompile(`^[a-z0-9:.-]+\.[A-Za-z0-9_]+$`)

// CoverageDay is one row of the view coverage_daily.
type CoverageDay struct {
	Day                                           string
	Webhook, Timeline, VM                         int
	Usage, Health, Cost, RealCost, Steps, Profile int
	// StepsCut is the count of the health reports without all steps.
	StepsCut int
	// OldView: the row is from a view older than 1.2.1. Its profile count
	// is the count of health.top, which a large report does not have. It
	// is not the count of the profiles, so the check does not use it.
	OldView bool
}

// coverageSignal is one record of a VM job, with its count in a day.
type coverageSignal struct {
	name  string
	count func(CoverageDay) int
}

var coverageSignals = []coverageSignal{
	{"usage", func(d CoverageDay) int { return d.Usage }},
	{"health", func(d CoverageDay) int { return d.Health }},
	{"cost", func(d CoverageDay) int { return d.Cost }},
	{"real cost", func(d CoverageDay) int { return d.RealCost }},
	{"steps", func(d CoverageDay) int { return d.Steps }},
	{"profile", func(d CoverageDay) int { return d.Profile }},
}

// CoverageSQL is the query of the check. tables adds the last day of
// job_facts_table (insights_tables) to each row. steps_cut_jobs is NULL
// for a view older than 1.2.1: a read through TO_JSON does not fail when
// the column does not exist.
func CoverageSQL(dataset string, tables bool) string {
	last := "CAST(NULL AS DATE)"
	if tables {
		last = fmt.Sprintf("(SELECT MAX(day) FROM `%s.job_facts_table`)", dataset)
	}
	return fmt.Sprintf(`SELECT CAST(day AS STRING), webhook_jobs, timeline_jobs, vm_jobs, usage_jobs, health_jobs,
  cost_jobs, real_cost_jobs, steps_jobs, profile_jobs, CAST(%s AS STRING) AS table_last,
  LAX_INT64(TO_JSON(c).steps_cut_jobs) AS steps_cut_jobs
FROM `+"`%s.coverage_daily`"+` AS c
WHERE day >= DATE(@since) AND day < CURRENT_DATE()
ORDER BY day`, last, dataset)
}

// insightsCoverage reads the coverage of the last CoverageDays complete
// UTC days. It never fails: missing insights data does not stop a job.
func (c *Checker) insightsCoverage(ctx context.Context) provider.Result {
	ds := c.F.Get("JOBVM_INSIGHTS_DATASET", "")
	if ds == "" {
		if c.F.Service == nil {
			return skip("controller env unknown")
		}
		return skip("no insights dataset (Terraform insights = false)")
	}
	if !datasetRe.MatchString(ds) {
		return warn("set JOBVM_INSIGHTS_DATASET to PROJECT.DATASET: set the Terraform variable insights = true and run terraform apply", "JOBVM_INSIGHTS_DATASET %q: want project.dataset", ds)
	}
	tables := c.F.Get("JOBVM_INSIGHTS_TABLES", "") == "true"
	now := c.now().UTC()
	src := &CostSource{API: c.API}
	rows, err := src.query(ctx, c.F.Project, CoverageSQL(ds, tables), now.AddDate(0, 0, -CoverageDays))
	if err != nil {
		r := c.apiErr("insights coverage view", err)
		if r.Status == provider.Fail {
			r.Status = provider.Warn
		}
		if strings.Contains(err.Error(), "coverage_daily") {
			r.Fix = "terraform apply: the view coverage_daily is new"
		}
		return r
	}
	var days []CoverageDay
	tableLast := ""
	for _, f := range rows {
		if len(f) < 12 {
			continue
		}
		n := func(i int) int { v, _ := strconv.Atoi(str(f[i])); return v }
		days = append(days, CoverageDay{Day: str(f[0]), Webhook: n(1), Timeline: n(2), VM: n(3), Usage: n(4), Health: n(5),
			Cost: n(6), RealCost: n(7), Steps: n(8), Profile: n(9), StepsCut: n(11), OldView: str(f[11]) == ""})
		tableLast = str(f[10])
	}
	return CoverageResult(days, tables, tableLast, now)
}

func share(n, of int) float64 {
	if of <= 0 {
		return 0
	}
	return 100 * float64(n) / float64(of)
}

// jobsText is the job count of a day and the share of the timelines. With
// more timelines than completed webhooks it gives the two counts: a share
// above 100% tells nothing.
func (d CoverageDay) jobsText() string {
	if d.Timeline > d.Webhook {
		return fmt.Sprintf("%d jobs with a completed webhook, %d with a timeline", d.Webhook, d.Timeline)
	}
	return fmt.Sprintf("%d jobs, timeline %.0f%%", d.Webhook, share(d.Timeline, d.Webhook))
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// CoverageResult turns the rows of coverage_daily (oldest first, complete
// days only) into the doctor result. tableLast is the last day of
// job_facts_table ("" when the table is empty or off).
func CoverageResult(days []CoverageDay, tables bool, tableLast string, now time.Time) provider.Result {
	var problems []string
	fix := ""
	if tables {
		yesterday := now.UTC().AddDate(0, 0, -1).Format("2006-01-02")
		stale := now.UTC().AddDate(0, 0, -2).Format("2006-01-02")
		switch {
		case tableLast == "" && len(days) > 0:
			problems = append(problems, "job_facts_table is empty: the scheduled query has not run")
			fix = "BigQuery > Scheduled queries > NAME-insights-tables: check the run history, or run it now"
		case tableLast != "" && tableLast < stale:
			problems = append(problems, fmt.Sprintf("job_facts_table ends on %s, want %s: the scheduled query did not run", tableLast, yesterday))
			fix = "BigQuery > Scheduled queries > NAME-insights-tables: check the run history"
		}
	}
	var last *CoverageDay
	for i := len(days) - 1; i >= 0; i-- {
		if days[i].Webhook > 0 || days[i].Timeline > 0 {
			last = &days[i]
			break
		}
	}
	if last == nil {
		if len(problems) > 0 {
			r := warn(fix, "%s", strings.Join(problems, "; "))
			r.Items = core.FactItems(provider.Low, problems...)
			return r
		}
		return skip("no jobs in the last %d days", CoverageDays)
	}
	enough := last.Webhook >= coverageMinJobs || last.Timeline >= coverageMinJobs
	tl := share(last.Timeline, last.Webhook)
	if enough && last.Webhook > 0 && tl < CoverageTimelineWarn {
		problems = append(problems, fmt.Sprintf("%s: job.timeline for %d of %d jobs (%.0f%%)", last.Day, last.Timeline, last.Webhook, tl))
		if fix == "" {
			fix = "jobvm doctor --only gcp.errors; check the log sink NAME-insights and the controller logs of the jobs without a timeline"
		}
	}
	var never []string
	for _, s := range coverageSignals {
		if s.name == "profile" && last.OldView {
			continue
		}
		var before []float64
		seen := s.count(*last) > 0
		for i := range days {
			d := days[i]
			if d.Day == last.Day || d.VM < coverageMinJobs {
				if s.count(d) > 0 {
					seen = true
				}
				continue
			}
			before = append(before, share(s.count(d), d.VM))
			if s.count(d) > 0 {
				seen = true
			}
		}
		if !seen {
			never = append(never, s.name)
			continue
		}
		base := median(before)
		cur := share(s.count(*last), last.VM)
		if enough && last.VM >= coverageMinJobs && len(before) > 0 && base-cur >= CoverageDropWarn {
			problems = append(problems, fmt.Sprintf("%s: %s for %.0f%% of the VM jobs, %.0f%% before", last.Day, s.name, cur, base))
			if fix == "" {
				fix = "compare the jobs with and without the record (view job_facts)"
			}
		}
	}
	var res provider.Result
	if len(problems) > 0 {
		res = warn(fix, "%s", strings.Join(problems, "; "))
		res.Items = core.FactItems(provider.Low, problems...)
	} else {
		res = pass("%s: %s, usage %.0f%%, cost %.0f%% of the VM jobs", last.Day, last.jobsText(),
			share(last.Usage, last.VM), share(last.Cost, last.VM))
		if last.OldView {
			// The text output of a PASS shows no details.
			res.Reason += "; profile not checked: the view coverage_daily is older than 1.2.1 (run terraform apply with the module 1.2.1 or newer)"
		}
	}
	if len(never) > 0 {
		res.Details = append(res.Details, fmt.Sprintf("no record in %d days: %s (a source that is off: eBPF plugin, billing export in the insights location)",
			CoverageDays, strings.Join(never, ", ")))
	}
	if last.OldView {
		res.Details = append(res.Details, "profile: not checked. The view coverage_daily is older than 1.2.1 and does not count the job profiles. Set the module version to 1.2.1 or newer and run terraform apply")
	}
	if last.Timeline > last.Webhook {
		res.Details = append(res.Details, last.Day+": more timelines than completed webhooks. A job can end near midnight UTC: then its two records are on two days. Or a completed webhook did not arrive (check gh.deliveries)")
	}
	for _, d := range days {
		line := fmt.Sprintf("%s: %s; of %d VM jobs: usage %.0f%%, health %.0f%%, cost %.0f%%, real cost %.0f%%, steps %.0f%%",
			d.Day, d.jobsText(), d.VM, share(d.Usage, d.VM), share(d.Health, d.VM), share(d.Cost, d.VM),
			share(d.RealCost, d.VM), share(d.Steps, d.VM))
		if !d.OldView {
			line += fmt.Sprintf(", profile %.0f%%", share(d.Profile, d.VM))
		}
		res.Details = append(res.Details, line)
	}
	if last.StepsCut > 0 {
		res.Details = append(res.Details, fmt.Sprintf("%s: %d health reports do not have all steps (size limit)", last.Day, last.StepsCut))
	}
	if tables && tableLast != "" {
		res.Details = append(res.Details, "job_facts_table: last day "+tableLast)
	}
	return res
}
