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
	"time"

	"github.com/jobvm/cli/internal/cachehealth"
	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/plural"
	"github.com/jobvm/cli/internal/span30"
	"github.com/jobvm/cli/internal/textcut"
)

var cacheUsage = docsurl.Links(`usage: jobvm cache report --project P [--name jobvm] [--since 14d]
                          [--repo owner/name] [--json]
       jobvm cache report --console --project P
                          [--ignore-markers all|ID,ID]
                          [--repo owner/name] [--json]

  The cache report (docs/cache-health.md): for each repository and cache
  key family, the hit rate, the bytes restored and saved, the restore and
  upload times, and the key churn. Findings with a fix and the expected
  minutes saved, from the measured job, restore and upload times. It
  reads the events cache.op and job.timeline from Cloud Logging with your
  credentials (roles/logging.viewer). The keyless cache (the default)
  writes the events. It changes nothing.

  The report has the full period of --since, also when the install has
  change markers. --console prints the report of the console, which starts
  at the markers; --ignore-markers leaves some or all of them out.
`)

// cacheReport is the JSON output of jobvm cache report.
type cacheReport struct {
	Install   string    `json:"install"`
	Since     time.Time `json:"since"`
	Repos     []string  `json:"repos,omitempty"`
	Truncated bool      `json:"truncated"`
	// With --console.
	consoleapi.MarkerUse
	Errors []string `json:"errors,omitempty"`
	cachehealth.Report
}

// cacheCmd is "jobvm cache".
func cacheCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 || args[0] != "report" {
		fmt.Fprint(out, cacheUsage)
		return 2, nil
	}
	fs := flag.NewFlagSet("cache report", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { printHelp(out, fs, cacheUsage) }
	var c common
	c.bind(fs)
	since := fs.String("since", "14d", "period: days (14d) or a duration (36h)")
	asJSON := fs.Bool("json", false, "print JSON")
	max := fs.Int("max", 100000, "the most events of each name to read")
	con := bindConsoleReport(fs)
	if err := fs.Parse(args[1:]); err != nil {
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
		v, err := readConsoleReport[consoleapi.Cache](ctx, c, con, consoleapi.CacheSpec)
		if err != nil {
			return targetCode(err), err
		}
		rep := cacheReport{Install: c.name, Repos: c.repos, Since: v.ReadAt.AddDate(0, 0, -v.Days), Truncated: v.Part != "", MarkerUse: v.MarkerUse, Errors: v.Errors, Report: v.Report}
		if *asJSON {
			return min(1, len(v.Errors)), writeIndented(out, rep)
		}
		printMarkerUse(out, v.MarkerUse)
		code := printQuality(out, v.Read)
		printCacheReport(out, rep)
		return code, nil
	}
	win := span30.Last(time.Now(), d)
	from := win.Since
	if c.provider == "gcp" {
		setFaster(ctx, c.cmd("Faster, for the last 14 days and with the console on: jobvm cache report --console"))
	}
	reads, err := readTwo(ctx, c, from, *max,
		readSpec{events.CacheOp, cachehealth.OpDetails}, readSpec{events.JobTimeline, cachehealth.JobDetails})
	if err != nil {
		return 1, err
	}
	ops, cutOps, jobs, cutJobs := reads[0].rs, reads[0].cut, reads[1].rs, reads[1].cut
	rep := cacheReport{Install: c.name, Repos: c.repos, Since: from.UTC().Truncate(time.Second),
		Truncated: cutOps || cutJobs, Report: cachehealth.Analyze(append(ops, jobs...), cutWindow(win, ops, cutOps))}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(rep)
	}
	printCacheReport(out, rep)
	return 0, nil
}

func mib(b int64) string { return fmt.Sprintf("%.0f", float64(b)/(1<<20)) }

func msText(ms int64) string {
	if ms == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f", float64(ms)/1000)
}

// daysSuffix is ", from 5 days of data", or "" for no data.
func daysSuffix(s span30.Span) string {
	if t := s.Text(); t != "" {
		return ", " + t
	}
	return ""
}

func printCacheReport(out io.Writer, rep cacheReport) {
	fmt.Fprintf(out, "Cache report of install %s%s since %s: %s, %s, %s\n",
		rep.Install, ofRepos(rep.Repos), rep.Since.Format(time.RFC3339), plural.N(rep.Ops, "cache event", "cache events"), plural.N(rep.Jobs, "job time", "job times"), plural.N(len(rep.Groups), "key family", "key families"))
	if rep.Truncated {
		fmt.Fprintf(out, "Note: there are more events than --max, so the values come only from the newest ones%s. Use a larger --max or a shorter --since.\n", inParens(rep.DaysText()))
	}
	if rep.Ops+rep.Jobs == 0 && len(rep.Repos) > 0 {
		fmt.Fprintln(out, noDataOf("cache.op", rep.Repos))
		return
	}
	if len(rep.Groups) == 0 {
		fmt.Fprintln(out, docsurl.Links("No cache.op events with a key. The keyless cache of this release writes them (docs/cache-health.md)."))
		return
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "REPO\tFAMILY\tLOOKUPS\tHIT %\tEXACT\tPARTIAL\tMISS\tSAVES\tKEYS\tRESTORED MIB\tSAVED MIB\tRESTORE S\tUPLOAD S\tMISS COST S")
	for _, g := range rep.Groups {
		mc := "-"
		if g.MissCostKnown {
			mc = msText(g.MissCostMS)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%.0f\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%s\n", dash(g.Repo), dash(g.Family), g.Lookups, 100*g.HitRate,
			g.Hits, g.Partial, g.Misses, g.Saves, g.KeysSaved, mib(g.BytesRestored), mib(g.BytesSaved),
			msText(g.RestoreP50MS), msText(g.UploadP50MS), mc)
	}
	tw.Flush()
	fmt.Fprintln(out)
	if len(rep.Findings) == 0 {
		fmt.Fprintln(out, "No findings.")
		return
	}
	fmt.Fprintln(out, "Findings (largest saving first):")
	for i, f := range rep.Findings {
		saves := "saving not measured"
		switch {
		case f.NotEnough:
			saves = fmt.Sprintf("not enough data yet (%s on %s)", plural.N(f.Events, "cache event", "cache events"), plural.N(f.EventDays, "day", "days"))
		case f.PartlyKnown:
			saves = fmt.Sprintf("saves at least %.1f min per 30 days (partly measured%s)", f.Minutes30d, daysSuffix(f.Span))
		case f.NoSaving():
			saves = "no saving" + inParens(f.Span.Text())
		case f.Basis != cachehealth.BasisNoData:
			about := "about "
			if f.Minutes30d < 0.05 {
				about = ""
			}
			saves = fmt.Sprintf("saves %s%s min per 30 days (%s%s)", about, cachehealth.MinutesText(f.Minutes30d), f.Basis, daysSuffix(f.Span))
		}
		// A cache key is text of a user: a line feed in it must not make a
		// line of the report (dash, textcut.Printable).
		fmt.Fprintf(out, "\n%d. %s  %s  %s  %s\n   %s\n", i+1, f.Kind, dash(f.Repo), dash(f.Family), saves, textcut.Printable(f.Detail))
		if len(f.Keys) > 0 {
			fmt.Fprintln(out, "   --json has the list of the keys.")
		}
		fmt.Fprintf(out, "   Fix: %s\n", textcut.Printable(f.Fix))
	}
	if rep.NotMeasured() {
		fmt.Fprintln(out, "\nTotal: not measured.")
	} else if rep.NoSaving() {
		more := ""
		if rep.SomeNotMeasured() {
			more = " Some savings are not measured."
		}
		fmt.Fprintf(out, "\nTotal: no saving in the measured times%s.%s\n", inParens(rep.DaysText()), more)
	} else {
		about, partly := "about ", ""
		if rep.Minutes30d < 0.05 {
			about = ""
		}
		if rep.AtLeast() {
			about = "at least "
		} else if rep.PartlyKnown {
			partly = " Some savings are only partly measured."
		}
		fmt.Fprintf(out, "\nTotal: %s%s minutes of job time per 30 days%s: the largest finding of each family, plus duplicates.%s\n", about, cachehealth.MinutesText(rep.Minutes30d), inParens(rep.DaysText()), partly)
		if rep.Note != "" {
			fmt.Fprintf(out, "Note: %s.\n", rep.Note)
		}
	}
	fmt.Fprintln(out, "measured: from the measured job, restore and upload times. upper_bound: the fix can give less. partly measured: some of the times are not known, so the saving can be more. not measured: a time that the saving needs is not known.")
}
