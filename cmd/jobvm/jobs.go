// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/plural"
	"github.com/jobvm/cli/internal/textcut"
)

var jobsUsage = docsurl.Links(`usage: jobvm jobs --project P [--view waiting|running|failed|slow|all] [--since 24h] [--repo NAME] [--json]
       jobvm jobs show ID --project P [--attempt N] [--json]
       jobvm jobs rerun ID --project P [--what job|failed --attempt N] [--json]

  The jobs that wait, run, failed or were slow, and why: the same data as
  the Jobs page and the Job page of the console. "show" explains one job, and
  "rerun" starts a failed job again: jobvm jobs show -h, jobvm jobs rerun -h.
  The data comes from the console of the controller (enable_console = true).
  With the console off, use "jobvm status" and "jobvm logs JOB": they read the
  cloud with your credentials.

  --from and --to are full UTC days, for example 2026-01-05: the list then has
  the jobs that ended on these days. The canary jobs that JobVM starts to test
  the install are hidden, but a failed one is not. --canary show adds them.

  --since today and --since yesterday are one UTC day: --from and --to with
  this day. "--since 24h" counts back from now.

  --json has at most --limit jobs. The number of all jobs that match is in
  "total", not the length of the list.

  Examples:
    jobvm jobs --project my-project --view failed --since 7d
    jobvm jobs --project my-project --view failed --since today
    jobvm jobs --project my-project --view failed --json | jq .total
`)

const jobsShowUsage = `usage: jobvm jobs show ID --project P [--attempt N] [--json]

  One job: the cause, the next step, the start phases, the steps and the usual
  values. The data comes from the console (enable_console = true). With the
  console off, use "jobvm logs ID".

  Example:
    jobvm jobs show 12345678901 --project my-project
`

const jobsRerunUsage = `usage: jobvm jobs rerun ID --project P [--what job|failed --attempt N] [--json]

  Without --what, it shows what a re-run of a failed GitHub job does, and
  starts nothing. With --what and the --attempt that it shows, it starts the
  re-run: job is this job, failed is all failed jobs of the run. An operator
  must set console_actions = true (Terraform) first.

  Example:
    jobvm jobs rerun 12345678901 --project my-project
`

// coversNote tells that the numbers are for a shorter period.
func coversNote(out io.Writer, covers, asked, why string) {
	if covers != "" && why != "" {
		fmt.Fprintf(out, "%s. The numbers are complete for the last %s.\n", textcut.Printable(why), covers)
	} else if covers != "" {
		fmt.Fprintf(out, "This install has too many jobs to show all of the last %s. The numbers are complete for the last %s.\n", asked, covers)
	}
}

// slowText is the number of the slow jobs.
func slowText(n int, why string) string {
	if why != "" {
		return "?"
	}
	return strconv.Itoa(n)
}

func slowNote(out io.Writer, why string) {
	if why != "" {
		fmt.Fprintf(out, "%s. A slow job can have no mark yet. Try again in some minutes.\n", textcut.Printable(why))
	}
}

// canaryNote tells how many canary jobs the numbers do not have.
func canaryNote(out io.Writer, n int) {
	if n > 0 {
		fmt.Fprintf(out, "Hidden canary jobs: %d. Show them with --canary show.\n", n)
	}
}

// jobsPeriod is the period of a list of jobs in words: what it covers, and
// what the command asked for.
func jobsPeriod(covers, since, from, to string) (last, asked string) {
	if from != "" {
		return cmp.Or(covers, from+" to "+to) + " (UTC)", ""
	}
	asked = consoleapi.PeriodOf(consoleapi.Periods, since, 0, consoleapi.Hours24).Text()
	return "last " + cmp.Or(covers, asked), asked
}

// jobsCmd is "jobvm jobs".
func jobsCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "rerun" {
		return rerunCmd(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "show" {
		id := "ID"
		if args = args[1:]; len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			id, args = args[0], args[1:]
		}
		return featureCmd(ctx, "jobs show", jobsShowUsage, consoleapi.JobSpec, map[string]string{"id": id}, args, out, printJob)
	}
	return featureCmd(ctx, "jobs", jobsUsage, consoleapi.JobsSpec, nil, sinceDay(args, time.Now()), out, func(out io.Writer, c common, r consoleapi.Jobs) {
		printJobs(out, c, r)
		if len(r.Jobs) == 0 && len(r.Errors) == 0 && slices.ContainsFunc(args, func(a string) bool { return flagName(a) == "repo" }) {
			fmt.Fprintf(out, "Is the name of the repository correct? %s lists the names.\n", c.cmd("\"jobvm repos\""))
		}
	})
}

// flagName is the name of a flag of the command line: --since=7d is since.
func flagName(arg string) string {
	if !strings.HasPrefix(arg, "-") {
		return ""
	}
	s, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
	return s
}

// sinceDay changes "--since today" and "--since yesterday" to the UTC day in
// --from and --to.
func sinceDay(args []string, now time.Time) []string {
	for i, a := range args {
		if flagName(a) != "since" {
			continue
		}
		_, v, one := strings.Cut(a, "=")
		rest := args[i+1:]
		if !one && len(rest) > 0 {
			v, rest = rest[0], rest[1:]
		}
		day := now.UTC()
		switch v {
		case "today":
		case "yesterday":
			day = day.AddDate(0, 0, -1)
		default:
			return args
		}
		d := day.Format(time.DateOnly)
		return slices.Concat(args[:i], []string{"--from", d, "--to", d}, rest)
	}
	return args
}

func jobTime(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	return (time.Duration(ms) * time.Millisecond).Round(time.Second).String()
}

// printHold tells first that no new job starts, and how to change it.
func printHold(out io.Writer, h *consoleapi.Hold) {
	if h == nil {
		return
	}
	fmt.Fprintln(out, h.Text())
	if s := h.SetText(); s != "" {
		fmt.Fprintf(out, "%s Reason: %s\n", textcut.Printable(s), dash(textcut.Printable(h.Reason)))
	}
	fmt.Fprintf(out, "To start new jobs again: %s\n\n", textcut.Printable(h.Resume))
}

func printJobs(out io.Writer, c common, r consoleapi.Jobs) {
	printHold(out, r.Hold)
	n := r.Counts
	last, _ := jobsPeriod(r.Covers, r.Since, r.From, r.To)
	fmt.Fprintf(out, "Jobs of install %s, %s: %d waiting, %d running, %d failed, %s slow, %d in total\n", c.name, last, n.Waiting, n.Running, n.Failed, slowText(n.Slow, r.SlowWhy), n.All)
	slowNote(out, r.SlowWhy)
	if r.From == "" {
		coversNote(out, r.Covers, r.Since, r.CoversWhy)
	} else if r.CoversWhy != "" && r.Covers != "" {
		fmt.Fprintf(out, "%s. This list does not have all days from %s to %s.\n", textcut.Printable(r.CoversWhy), r.From, r.To)
	} else if r.Covers != "" {
		fmt.Fprintf(out, "JobVM does not have the jobs of all days from %s to %s.\n", r.From, r.To)
	}
	canaryNote(out, r.HiddenCanary)
	if r.NoEnd > 0 {
		fmt.Fprintf(out, "Jobs with no known end, not in this list: %d. See them with --view all --since 24h.\n", r.NoEnd)
	}
	if len(r.AtLeast) > 0 {
		fmt.Fprintf(out, "Note: these numbers can be too low: %s.\n", strings.Join(r.AtLeast, ", "))
		if r.AtLeastWhy != "" {
			fmt.Fprintf(out, "%s.\n", textcut.Printable(r.AtLeastWhy))
		}
	}
	if r.SlowWhy != "" {
		r.Unknown = slices.DeleteFunc(r.Unknown, func(s string) bool { return s == "slow" })
	}
	if len(r.Unknown) > 0 {
		fmt.Fprintf(out, "Could not load: %s. A 0 there means \"not known\".\n", strings.Join(r.Unknown, ", "))
	}
	var causes []string
	for _, k := range consoleapi.JobCauses {
		if n := r.Causes[k]; n > 0 {
			causes = append(causes, fmt.Sprintf("%s %d", causeWord(k), n))
		}
	}
	if len(causes) > 0 {
		fmt.Fprintf(out, "Causes of the failed jobs: %s\n", strings.Join(causes, ", "))
	}
	if r.CostJobs > 0 {
		fmt.Fprintf(out, "Cost of the %d jobs of this list (estimate): %s\n", r.Total, jobUSD(r.CostUSD, r.CostJobs, r.Total))
	}
	if len(r.Jobs) == 0 {
		if len(r.Errors) == 0 && len(r.Unknown) == 0 {
			fmt.Fprintln(out, "No job matches.")
		}
		return
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "JOB\tRESULT\tREPOSITORY\tNAME\tSTART\tRUN\tCOST\tCHANGED (UTC)\tWHY")
	for _, j := range r.Jobs {
		at := j.EndedAt
		for _, t := range []time.Time{j.StartedAt, j.QueuedAt} {
			if at.IsZero() {
				at = t
			}
		}
		when := "-"
		if !at.IsZero() {
			when = at.UTC().Format("01-02 15:04")
		}
		res := j.Result
		if j.Slow {
			res += ", slow (usually " + jobTime(j.NormalMS) + ")"
		}
		cost := "-"
		if j.CostUSD != nil {
			cost = fmt.Sprintf("%.3f USD", *j.CostUSD)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", dash(j.JobID), dash(res), dash(j.Repo), dash(j.Name), jobTime(j.StartMS), jobTime(j.RunMS), cost, when, dash(j.Why))
	}
	tw.Flush()
	if s := r.NextPart(); s != "" {
		fmt.Fprintln(out, "\n"+s)
	}
	fmt.Fprintf(out, "\n%s gives the cause and the next step of one job.\n", c.cmd("\"jobvm jobs show ID\""))
}

// usualText is one comparison of a job for a person.
func usualText(u consoleapi.JobUsual) (name, this, usual string) {
	if u.Name == "memory_mib" {
		return "memory", fmt.Sprintf("%d MiB", u.Value), fmt.Sprintf("%d MiB", u.Usual)
	}
	return map[string]string{"run_ms": "run time", "start_ms": "start time"}[u.Name], jobTime(u.Value), jobTime(u.Usual)
}

// causeWord is a value of JobCauses for a person.
func causeWord(k string) string {
	if k == "vm_size" {
		return "VM size"
	}
	return strings.ReplaceAll(k, "_", " ")
}

func printJob(out io.Writer, c common, j consoleapi.Job) {
	printHold(out, j.Hold)
	printMarkerUse(out, j.MarkerUse)
	fmt.Fprintf(out, "Job %s: %s\n", j.JobID, textcut.Printable(j.Result))
	if j.Cause != "" {
		fmt.Fprintf(out, "Cause: %s", textcut.Printable(j.Cause))
		if j.Code != "" {
			fmt.Fprintf(out, " (%s)", j.Code)
		}
		fmt.Fprintln(out)
	}
	if j.Unchecked {
		fmt.Fprintln(out, "Not checked: a VM of the project can write the event of this cause.")
	}
	if j.Next != "" && j.Hold == nil {
		fmt.Fprintf(out, "Next step: %s\n", textcut.Printable(j.Next))
	}
	fmt.Fprintf(out, "%s / %s / %s", dash(j.Repo), dash(j.Workflow), dash(j.Name))
	if j.Attempt > 0 {
		fmt.Fprintf(out, ", attempt %d", j.Attempt)
	}
	if j.Branch != "" || j.Commit != "" {
		fmt.Fprintf(out, ", %s", textcut.Printable(strings.TrimSpace(j.Branch+" "+j.Commit)))
	}
	if j.Ended != "" {
		fmt.Fprintf(out, ", ended %s", j.Ended)
	}
	fmt.Fprintln(out)
	for _, l := range j.Links {
		fmt.Fprintf(out, "%s: %s\n", l.Text, textcut.Printable(l.URL))
	}
	printFacts(out, "", j.Numbers)
	if len(j.Usual) > 0 {
		fmt.Fprintf(out, "\nThis run against the usual (the median of the passed runs):\n")
		for _, u := range j.Usual {
			name, this, usual := usualText(u)
			more := ""
			if u.Higher {
				more = ", much more than usual"
			}
			fmt.Fprintf(out, "  %s: %s, usual %s%s\n", name, this, usual, more)
		}
	} else if j.UsualMissing != "" {
		fmt.Fprintf(out, "No usual values: %s\n", textcut.Printable(j.UsualMissing))
	}
	if j.SameError > 0 {
		fmt.Fprintf(out, "%s of this repository had this error in the last %d days: %s\n", plural.N(j.SameError, "other job", "other jobs"), j.SameDays,
			c.cmd(fmt.Sprintf("jobvm jobs --since 14d --view failed --repo %s --error %s", shellWord(textcut.Printable(j.Repo)), shellWord(textcut.Printable(j.ErrorSig)))))
	}
	for _, n := range j.Notes {
		fmt.Fprintf(out, "%s.\n", textcut.Printable(strings.TrimSuffix(n, ".")))
	}
	if len(j.Steps) > 0 {
		fmt.Fprintln(out, "\nSteps:")
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, s := range j.Steps {
			fmt.Fprintf(tw, "  %s\t%s\texit %s\tmemory %d MiB\n", dash(s.Name), dash(s.Time), dash(s.Exit), s.PeakMB)
		}
		tw.Flush()
	}
	if len(j.Phases) > 0 {
		fmt.Fprintln(out, "\nPhases:")
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, p := range j.Phases {
			fmt.Fprintf(tw, "  %s\t%.1f s\n", p.Phase, float64(p.MS)/1000)
		}
		tw.Flush()
	}
	if len(j.Events) > 0 {
		fmt.Fprintln(out, "\nEvents:")
		for _, e := range j.Events {
			fmt.Fprintf(out, "  %s  %s %s  %s\n", e.At, e.Event, e.Reason, e.Text)
		}
	}
	printFacts(out, "\nMachine:\n", j.Machine)
	printFacts(out, "\nUsage:\n", j.Usage)
	if len(j.Missing) > 0 {
		fmt.Fprintf(out, "\nNo data: %s.\n", strings.Join(j.Missing, ", "))
	}
}

func printFacts(out io.Writer, title string, fs []consoleapi.Fact) {
	if len(fs) == 0 {
		return
	}
	fmt.Fprint(out, title)
	for _, f := range fs {
		fmt.Fprintf(out, "  %s: %s\n", f.Name, textcut.Printable(f.Value))
	}
}
