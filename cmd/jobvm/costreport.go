// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// "jobvm cost report" and "jobvm trends": the data of the pages Cost and
// Trends.

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/textcut"
)

var costReportUsage = docsurl.Links(`usage: jobvm cost report --project P [--since yesterday|7d|14d|30d|90d] [--by repo|workflow|machine|spot|day] [--repo owner/name] [--limit N] [--json]

  What the jobs cost in the last full UTC days, the change to the days
  before with the largest causes, and the spend limits: the same data as the
  page Cost of the console. --since yesterday is the last full UTC day. It comes from the console of the controller
  (enable_console = true). With the console off, use "jobvm cost" and "jobvm
  spend status": they read the cloud with your credentials.
`)

var trendsUsage = docsurl.Links(`usage: jobvm trends --project P [--since 7d|14d|30d] [--ignore-markers all|ID,...] [--json]

  The start time, the run time, the failed jobs and the preemptions of each
  day, against the days before. The start time is from the creation of a job
  to its start: each job that started counts, as in "jobvm overview". Then the workflows that became slower or
  faster: the same data as the page Trends of the console. Jobs before a
  change marker with "measure from here" do not count in the list of the
  workflows; --ignore-markers counts them. It comes from the console of the
  controller (enable_console = true). With the console off, use "jobvm
  timeline" and "jobvm events".
`)

func costReportCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "cost report", costReportUsage, consoleapi.CostSpec, nil, args, out, printCostReport)
}

func trendsCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "trends", trendsUsage, consoleapi.TrendsSpec, nil, args, out, printTrends)
}

func daysText(n int) string {
	if n == 1 {
		return "The day"
	}
	return fmt.Sprintf("The %d days", n)
}

func signedUSD(v *float64) string {
	if v == nil {
		return "not known"
	}
	return fmt.Sprintf("%+.2f", *v)
}

func printPeriod(out io.Writer, what string, c common, r consoleapi.PeriodRead) {
	if days := fmt.Sprintf("%s to %s (%d full UTC days)", r.From, r.To, r.Days); r.Days != 1 {
		fmt.Fprintf(out, "%s of install %s: %s\n", what, c.name, days)
	} else {
		fmt.Fprintf(out, "%s of install %s: %s (one full UTC day)\n", what, c.name, r.To)
	}
	if r.Covers != "" && r.Part == "" {
		fmt.Fprintf(out, "Note: you asked for %s. JobVM has complete numbers for the last %s: %s.\n", r.Since, r.Covers, textcut.Printable(r.CoversWhy))
	}
	if r.More {
		fmt.Fprintln(out, "Note: the controller has not read all days yet. Run the command again in one minute.")
	}
}

func printCostReport(out io.Writer, c common, r consoleapi.CostReport) {
	printPeriod(out, "Cost", c, r.PeriodRead)
	if r.DataFrom.IsZero() {
		if len(r.Errors) == 0 {
			fmt.Fprintln(out, "No cost line: the controller writes one when it deletes the VM of a job.")
		}
		return
	}
	fmt.Fprintf(out, "Total: %.2f USD (estimate), %d jobs, %.1f VM hours\n", r.Total.USD, r.Total.Jobs, r.Total.VMHours)
	if r.Total.Before != nil {
		fmt.Fprintf(out, "%s before: %.2f USD, change %s USD\n", daysText(r.Days), r.Total.Before.USD, signedUSD(r.Total.ChangeUSD))
	} else if n := r.NoComparison; n != nil {
		fmt.Fprintln(out, n.Text())
		if n.Since != "" {
			fmt.Fprintf(out, "A period with a comparison: --since %s\n", n.Since)
		}
	} else {
		fmt.Fprintf(out, "%s before: not known\n", daysText(r.Days))
	}
	tw := texttable.New(out, 0)
	// A table has the columns CHANGE and WHY only when a row has a change.
	changed := func(gs []consoleapi.CostGroup) bool {
		return slices.ContainsFunc(gs, func(g consoleapi.CostGroup) bool { return g.ChangeUSD != nil })
	}
	rows := func(gs []consoleapi.CostGroup) {
		with := changed(gs)
		for _, g := range gs {
			if !with {
				fmt.Fprintf(tw, "%s\t%.2f\t%d\t%.1f\n", dash(g.Key), g.USD, g.Jobs, g.VMHours)
				continue
			}
			fmt.Fprintf(tw, "%s\t%.2f\t%s\t%d\t%.1f\t%s\n", dash(g.Key), g.USD, signedUSD(g.ChangeUSD), g.Jobs, g.VMHours, dash(g.Why))
		}
		tw.Flush()
	}
	if len(r.Causes) > 0 {
		fmt.Fprintln(out, "\nLargest causes of the change:")
		fmt.Fprintln(tw, "WORKFLOW\tUSD\tCHANGE\tJOBS\tVM HOURS\tWHY")
		rows(r.Causes)
	}
	fmt.Fprintln(out)
	if r.By == consoleapi.CostByDay {
		fmt.Fprintln(tw, "DAY (UTC)\tUSD\tJOBS\tVM HOURS\tSTATE")
		for _, d := range r.Daily {
			switch {
			case d.NoData:
				fmt.Fprintf(tw, "%s\t-\t-\t-\tno data\n", d.Day)
			case d.Open:
				fmt.Fprintf(tw, "%s\t%.2f\t%d\t%.1f\tnot complete\n", d.Day, d.USD, d.Jobs, d.VMHours)
			default:
				fmt.Fprintf(tw, "%s\t%.2f\t%d\t%.1f\tcomplete\n", d.Day, d.USD, d.Jobs, d.VMHours)
			}
		}
		tw.Flush()
	} else {
		if changed(r.Groups) {
			fmt.Fprintf(tw, "%s\tUSD\tCHANGE\tJOBS\tVM HOURS\tWHY\n", strings.ToUpper(r.By))
		} else {
			fmt.Fprintf(tw, "%s\tUSD\tJOBS\tVM HOURS\n", strings.ToUpper(r.By))
		}
		rows(r.Groups)
		if len(r.Groups) < r.GroupsTotal {
			fmt.Fprintf(out, "%d of %d rows. More rows: --limit %d.\n", len(r.Groups), r.GroupsTotal, min(r.GroupsTotal, consoleapi.CostMaxGroups))
		}
	}
	if s := r.Spend; s != nil {
		fmt.Fprintf(out, "\nSpend state: %s. Until now (UTC): today %.2f USD, this month %.2f USD.\n", s.State, s.Totals.DayUSD, s.Totals.MonUSD)
		for _, x := range s.Reasons {
			fmt.Fprintf(out, "  %s\n", textcut.Printable(x))
		}
	}
	if u := r.Database; u != nil {
		price := "price not known"
		if u.USD != nil && u.MaxUSD30 != nil {
			price = fmt.Sprintf("%.2f USD today, at most %.2f USD in 30 days", *u.USD, *u.MaxUSD30)
		}
		fmt.Fprintf(out, "\nConsole database (not in the estimate): %s. Today %d of %d writes and %d of %d reads.\n", price, u.Writes, u.MaxWrites, u.Reads, u.MaxReads)
		if u.Refused > 0 {
			fmt.Fprintf(out, "  Refused jobs of public repositories today, not in the lists: %d.\n", u.Refused)
		}
		if u.Note != "" {
			fmt.Fprintf(out, "  %s\n", textcut.Printable(u.Note))
		}
	}
	fmt.Fprintf(out, "\nNot in the estimate: %s.\n", strings.Join(r.NotInEstimate, ", "))
}

func printTrends(out io.Writer, c common, r consoleapi.TrendReport) {
	printPeriod(out, "Trends", c, r.PeriodRead)
	secs := func(n int, v float64) string {
		if n == 0 {
			return "-"
		}
		return time.Duration(v * float64(time.Second)).Round(time.Second).String()
	}
	of := func(no bool, n int, pct float64) string {
		if no {
			return "-"
		}
		return fmt.Sprintf("%d (%.1f%%)", n, pct)
	}
	tw := texttable.New(out, 0)
	star := false
	row := func(name string, s consoleapi.TrendStat) {
		jobs := fmt.Sprint(s.Jobs)
		if s.NoJobs {
			jobs = "-"
		} else if s.VMJobs && !r.AllVMJobs() {
			jobs, star = jobs+" *", true
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", name, jobs, secs(s.Started, s.StartP50Seconds), secs(s.Started, s.StartP95Seconds),
			secs(s.Ran, s.RunP50Seconds), secs(s.Ran, s.RunP95Seconds), of(s.NoFailures || s.NoJobs, s.Failed, s.FailedPct), of(s.NoPreempted || s.NoJobs, s.Preempted, s.PreemptPct))
	}
	fmt.Fprintln(out)
	fmt.Fprintln(tw, "PERIOD (UTC)\tJOBS\tSTART MEDIAN\tSTART P95\tRUN MEDIAN\tRUN P95\tFAILED\tPREEMPTED")
	row("this period", r.Now)
	row("before", r.Before)
	for _, d := range r.Daily {
		name := d.Day
		if d.Open {
			name += " (not complete)"
		}
		row(name, d.TrendStat)
	}
	tw.Flush()
	fmt.Fprintln(out, "\n\"-\": not known, or no job. "+startTimeText)
	if star {
		fmt.Fprintln(out, "\"*\": only the jobs with a VM, for this day or for some days of the period.")
	}
	for _, t := range r.NotAllJobs() {
		fmt.Fprintln(out, t)
	}
	printRunChanges(out, r.Changes, true)
}

// printChangedFacts prints what changed at the same time as each job.
func printChangedFacts(out io.Writer, l []consoleapi.RunChange) {
	head := false
	for _, x := range l {
		if len(x.Changed) == 0 && x.ChangedNote == "" { // an older controller
			continue
		}
		if !head {
			head = true
			fmt.Fprintln(out, "\nChanged at the same time (this is no proof of the cause):")
		}
		fmt.Fprintf(out, "  %s, %s, job %s\n", dash(x.Repo), dash(x.Workflow), dash(x.Job))
		for _, f := range x.Changed {
			fmt.Fprintf(out, "    %s\n", textcut.Printable(f.Text()))
		}
		if x.ChangedNote != "" {
			fmt.Fprintf(out, "    %s.\n", textcut.Printable(x.ChangedNote))
		}
	}
	if head {
		fmt.Fprintln(out)
	}
}

// printRunChanges prints the workflows that became slower or faster.
func printRunChanges(out io.Writer, r *consoleapi.RunChanges, repo bool) {
	if r == nil { // an error of the answer tells why
		return
	}
	fmt.Fprintf(out, "\nWorkflows that became slower or faster, %s to %s against %s to %s:\n", r.From, r.To, r.BeforeFrom, r.BeforeTo)
	printMarkerUse(out, r.MarkerUse)
	if r.Missing != "" {
		fmt.Fprintf(out, "%s.\n", textcut.Printable(r.Missing))
		return
	}
	secs := func(v float64) string {
		return time.Duration(v * float64(time.Second)).Round(100 * time.Millisecond).String()
	}
	if len(r.Workflows) == 0 {
		fmt.Fprintln(out, "None.")
	} else {
		tw := texttable.New(out, 0)
		head := "WORKFLOW\tJOB\tBEFORE\tNOW\tCHANGE\tJOBS BEFORE\tJOBS NOW"
		if repo {
			head = "REPOSITORY\t" + head
		}
		fmt.Fprintln(tw, head)
		for _, x := range r.Workflows {
			if repo {
				fmt.Fprintf(tw, "%s\t", dash(x.Repo))
			}
			job := dash(x.Job)
			if x.MoreJobs > 0 {
				job += fmt.Sprintf(" (+%d)", x.MoreJobs)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%+.0f%%\t%d\t%d\n", dash(x.Workflow), job, secs(x.BeforeSeconds), secs(x.NowSeconds), x.ChangePercent, x.JobsBefore, x.JobsNow)
		}
		tw.Flush()
		printChangedFacts(out, r.Workflows)
	}
	fmt.Fprintf(out, "BEFORE and NOW are medians of the passed jobs with the same job name; (+N): N more jobs of the workflow changed. Not in the list: %d with no change", r.Same)
	if r.Left > 0 {
		fmt.Fprintf(out, ", %d with a smaller change", r.Left)
	}
	fmt.Fprintf(out, ", %d with too few jobs", r.TooFew)
	if r.ByMarker > 0 {
		fmt.Fprintf(out, ", %d with too few jobs after a change marker", r.ByMarker)
	}
	fmt.Fprintf(out, ". A change is 10 %%, 10 s and 10 jobs in each period or more.\n")
}
