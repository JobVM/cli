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
	"strings"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/textcut"
)

var costReportUsage = docsurl.Links(`usage: jobvm cost report --project P [--since 7d|14d|30d|90d] [--by repo|workflow|machine|spot|day] [--repo owner/name] [--limit N] [--json]

  What the jobs cost in the last full UTC days, the change to the days
  before with the largest causes, and the spend limits: the same data as the
  page Cost of the console. It comes from the console of the controller
  (enable_console = true). With the console off, use "jobvm cost" and "jobvm
  spend status": they read the cloud with your credentials.
`)

var trendsUsage = docsurl.Links(`usage: jobvm trends --project P [--since 7d|14d|30d] [--json]

  The start time, the run time, the failed jobs and the preemptions of each
  day, against the days before: the same data as the page Trends of the
  console. It comes from the console of the controller (enable_console =
  true). With the console off, use "jobvm timeline" and "jobvm events".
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
	fmt.Fprintf(out, "%s of install %s: %s to %s (%d full UTC days)\n", what, c.name, r.From, r.To, r.Days)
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
	} else {
		fmt.Fprintf(out, "%s before: not known\n", daysText(r.Days))
	}
	tw := texttable.New(out, 0)
	rows := func(gs []consoleapi.CostGroup) {
		for _, g := range gs {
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
		fmt.Fprintf(tw, "%s\tUSD\tCHANGE\tJOBS\tVM HOURS\tWHY\n", strings.ToUpper(r.By))
		rows(r.Groups)
		if len(r.Groups) < r.GroupsTotal {
			fmt.Fprintf(out, "%d of %d rows. More rows: --limit %d.\n", len(r.Groups), r.GroupsTotal, min(r.GroupsTotal, consoleapi.CostMaxGroups))
		}
	}
	if s := r.Spend; s != nil {
		fmt.Fprintf(out, "\nSpend state: %s. Today %.2f USD, this month %.2f USD.\n", s.State, s.Totals.DayUSD, s.Totals.MonUSD)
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
	row := func(name string, s consoleapi.TrendStat) {
		jobs := fmt.Sprint(s.Jobs)
		if s.NoJobs {
			jobs = "-"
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
	fmt.Fprintln(out, "\n\"-\": not known, or no job.")
}
