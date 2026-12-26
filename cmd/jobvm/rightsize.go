// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/plural"
	"github.com/jobvm/cli/internal/rightsize"
	"github.com/jobvm/cli/internal/span30"
	"github.com/jobvm/cli/providers/gcp/machine"
)

var rightsizeUsage = docsurl.Links(`usage: jobvm rightsize --project P [--name jobvm] [--since 14d] [--repo owner/name] [--all] [--json]
       jobvm rightsize --console --project P [--ignore-markers all|ID,ID] [--repo owner/name] [--all] [--json]

  Shape suggestions from the measured CPU and memory use of the jobs
  (docs/rightsizing.md). For each repository, workflow, job name and
  vCPU count: the p95 CPU and memory use against the VM shape, and a
  smaller vCPU count when the use fits with headroom, with the saving
  from the price catalog and the job times. A group with few runs, or with
  runs on one day only, has "not enough data yet". An OOM kill in the
  period keeps the memory. It reads the events job.usage and job.failure
  from Cloud Logging with your credentials (roles/logging.viewer). It
  never changes a shape: you change the runs-on labels.

  The report has the full period of --since, also when the install has
  change markers. --console prints the report of the console, which starts
  at the markers; --ignore-markers leaves some or all of them out.
`)

// rightsizePrices is the price catalog. Tests replace it.
var rightsizePrices rightsize.Prices = machine.TypePrice

// rightsizeReport is the JSON output of jobvm rightsize.
type rightsizeReport struct {
	Install   string    `json:"install"`
	Since     time.Time `json:"since"`
	Repos     []string  `json:"repos,omitempty"`
	Truncated bool      `json:"truncated"`
	PriceDate string    `json:"price_date"`
	// With --console.
	consoleapi.MarkerUse
	Errors []string `json:"errors,omitempty"`
	rightsize.Report
}

// rightsizeNow is the clock of the command; a test sets it.
var rightsizeNow = time.Now

// rightsizeCmd is "jobvm rightsize".
func rightsizeCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("rightsize", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { printHelp(out, fs, rightsizeUsage) }
	var c common
	c.bind(fs)
	since := fs.String("since", "14d", "period: days (14d) or a duration (36h)")
	all := fs.Bool("all", false, "also print the groups without a suggestion")
	asJSON := fs.Bool("json", false, "print JSON")
	max := fs.Int("max", 100000, "the most events of one type to read")
	con := bindConsoleReport(fs)
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	d, err := cost.ParseSince(*since)
	if err != nil {
		return 2, err
	}
	if *max < 1 {
		return 2, fmt.Errorf("--max must be 1 or more")
	}
	if con.on() {
		if err := con.check(c); err != nil {
			return 2, err
		}
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if con.on() {
		v, err := readConsoleReport[consoleapi.Sizes](ctx, c, con, consoleapi.SizesSpec)
		if err != nil {
			return targetCode(err), err
		}
		rep := rightsizeReport{Install: c.name, Repos: c.repos, Since: v.ReadAt.AddDate(0, 0, -v.Days), PriceDate: v.PriceDate, Truncated: v.Part != "", MarkerUse: v.MarkerUse, Errors: v.Errors, Report: v.Report}
		if *asJSON {
			return min(1, len(v.Errors)), writeIndented(out, rep)
		}
		printMarkerUse(out, v.MarkerUse)
		code := printQuality(out, v.Read)
		printRightsize(out, rep, *all)
		return code, nil
	}
	win := span30.Last(rightsizeNow(), d)
	from := win.Since
	if c.provider == "gcp" {
		setFaster(ctx, c.cmd("Faster, for the last 14 days and with the console on: jobvm rightsize --console"))
	}
	reads, err := readTwo(ctx, c, from, *max,
		readSpec{events.JobUsage, rightsize.JobDetails()}, readSpec{events.JobFailure, rightsize.KillDetails})
	if err != nil {
		return 1, err
	}
	rs, cut, failed, cutFailed := reads[0].rs, reads[0].cut, reads[1].rs, reads[1].cut
	rep := rightsizeReport{Install: c.name, Repos: c.repos, Since: from.UTC().Truncate(time.Second), Truncated: cut || cutFailed,
		PriceDate: machine.PriceDate, Report: rightsize.Analyze(append(rs, failed...), cutWindow(win, rs, cut), rightsizePrices)}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(rep)
	}
	printRightsize(out, rep, *all)
	return 0, nil
}

// printFindings prints the pressure and network findings of all groups
// (rightsize/findings.go).
func printFindings(out io.Writer, rep rightsizeReport) {
	n := 0
	for _, s := range rep.Suggestions {
		if len(s.Findings) == 0 {
			continue
		}
		if n == 0 {
			fmt.Fprintln(out)
			fmt.Fprintf(out, docsurl.Links("Findings from the pressure and network health (%d jobs with the eBPF plugin; docs/rightsizing.md):\n"), rep.HealthJobs)
		}
		n++
		fmt.Fprintf(out, "%s %s %s (%d vCPUs):\n", dash(s.Repo), dash(s.Workflow), dash(s.JobName), s.VCPUs)
		for _, f := range s.Findings {
			fmt.Fprintf(out, "  %s: %s p95 %.1f %s (limit %g %s). %s\n", f.Code, f.Key, f.Value, f.Unit, f.Limit, f.Unit, f.Advice)
		}
	}
}

// inParens is " (s)", or "" for an empty text.
func inParens(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

func printRightsize(out io.Writer, rep rightsizeReport, all bool) {
	fmt.Fprintf(out, "Right-sizing of install %s%s since %s: %s in %s (list prices of %s)\n",
		rep.Install, ofRepos(rep.Repos), rep.Since.Format(time.RFC3339), plural.N(rep.Jobs, "sampled job", "sampled jobs"), plural.N(rep.Groups, "group", "groups"), rep.PriceDate)
	if rep.Truncated {
		fmt.Fprintf(out, "Note: there are more events than --max, so the values come only from the newest ones%s. Use a larger --max or a shorter --since.\n", inParens(rep.DaysText()))
	}
	if rep.Jobs == 0 && len(rep.Repos) > 0 {
		fmt.Fprintln(out, noDataOf("job.usage", rep.Repos))
		return
	}
	if rep.Jobs == 0 {
		fmt.Fprintln(out, docsurl.Links("No job.usage events. The controller writes them from the release with right-sizing (docs/rightsizing.md); GCE VMs only."))
		return
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "REPO\tWORKFLOW\tJOB\tRUNS\tTYPE\tCPU P95\tMEM P95\tMEM MAX\tUSD/MONTH\tSUGGESTION\tSAVES USD/MONTH\tNOTES\tDATA")
	shown := 0
	for _, s := range rep.Suggestions {
		if s.SuggestCPU == 0 && !all {
			continue
		}
		shown++
		sug := s.Change()
		if s.NotEnough {
			sug = "not enough data yet"
		} else if sug == "" {
			sug = "keep"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%.1f of %d (%.0f %%)\t%.1f of %.0f GB (%.0f %%)\t%.1f GB\t%s\t%s\t%s\t%s\t%s\n",
			dash(s.Repo), dash(s.Workflow), dash(s.JobName), s.DataNote(), dash(s.MachineType),
			s.CoresP95, s.VCPUs, s.CPUP95Pct, s.MemP95GB, s.MemGB, s.MemP95Pct, s.MemMaxGB, s.CostText(), sug, s.SaveText(), dash(strings.Join(s.Notes, ",")), dash(s.Span.Text()))
	}
	tw.Flush()
	if shown == 0 {
		fmt.Fprintln(out, "No suggestion: no group fits a smaller shape. --all prints all groups.")
	}
	printFindings(out, rep)
	fmt.Fprintln(out)
	if rep.NoSuggestion() {
		if shown > 0 {
			fmt.Fprintln(out, "No suggestion: no group fits a smaller shape.")
		}
	} else if rep.NotMeasured() {
		fmt.Fprintln(out, "Total saving of the suggestions: not measured, a list price is not known.")
	} else {
		about := "about"
		if rep.AtLeast() {
			about = "at least"
		}
		fmt.Fprintf(out, "Total saving of the suggestions: %s %.2f USD per 30 days, if the job times stay the same%s.\n", about, rep.SaveUSDMonth, inParens(rep.DaysText()))
		if rep.Note != "" {
			fmt.Fprintf(out, "Note: %s.\n", rep.Note)
		}
	}
	if rep.NotEnough > 0 {
		fmt.Fprintf(out, "Not enough data yet: %s. --all prints them.\n", plural.N(rep.NotEnough, "group", "groups"))
	}
	fmt.Fprintf(out, "Rule: the p95 CPU use is at most %.0f %% of the new vCPUs, the p95 peak memory at most %.0f %% and the highest peak at most %.0f %% of the new memory; %d runs or more on %d days or more. An OOM kill stops the suggestion.\n",
		100*rightsize.TargetCPU, 100*rightsize.TargetMem, 100*rightsize.MaxMem, rightsize.MinJobs, rightsize.MinDays)
	fmt.Fprintln(out, "JobVM changes no shape. Change the runs-on label (for example cpu=4) and compare the job times.")
}
