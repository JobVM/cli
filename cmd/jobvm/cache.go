// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/internal/cachehealth"
	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/internal/events"
)

const cacheUsage = `usage: jobvm cache report --project P [--name jobvm] [--since 7d] [--json]

  The cache report (docs/cache-health.md): for each repository and cache
  key family, the hit rate, the bytes restored and saved, the restore and
  upload times, and the key churn. Findings with a fix and the expected
  minutes saved, from the measured job, restore and upload times. It
  reads the events cache.op and job.timeline from Cloud Logging with your
  credentials (roles/logging.viewer). The keyless cache (the default)
  writes the events. It changes nothing.
`

// cacheReport is the JSON output of jobvm cache report.
type cacheReport struct {
	Install   string    `json:"install"`
	Since     time.Time `json:"since"`
	Truncated bool      `json:"truncated"`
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
	fs.Usage = func() { fmt.Fprint(out, cacheUsage); fs.PrintDefaults() }
	var c common
	c.bind(fs)
	since := fs.String("since", "7d", "period: days (7d) or a duration (36h)")
	asJSON := fs.Bool("json", false, "print JSON")
	max := fs.Int("max", 100000, "the most events of each name to read")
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
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	from := time.Now().Add(-d)
	ops, err := eventSource(ctx, c, from, string(events.CacheOp), *max)
	if err != nil {
		return 1, err
	}
	jobs, err := eventSource(ctx, c, from, string(events.JobTimeline), *max)
	if err != nil {
		return 1, err
	}
	rep := cacheReport{Install: c.name, Since: from.UTC().Truncate(time.Second),
		Truncated: len(ops) >= *max || len(jobs) >= *max, Report: cachehealth.Analyze(append(ops, jobs...), d)}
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

func printCacheReport(out io.Writer, rep cacheReport) {
	fmt.Fprintf(out, "Cache report of install %s since %s: %d cache events, %d job times, %d key families\n",
		rep.Install, rep.Since.Format(time.RFC3339), rep.Ops, rep.Jobs, len(rep.Groups))
	if rep.Truncated {
		fmt.Fprintln(out, "Note: the read stopped at the --max limit (the newest events). Use --max or a shorter --since.")
	}
	if len(rep.Groups) == 0 {
		fmt.Fprintln(out, "No cache.op events with a key. The keyless cache of this release writes them (docs/cache-health.md).")
		return
	}
	fmt.Fprintln(out)
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tFAMILY\tLOOKUPS\tHIT %\tEXACT\tPARTIAL\tMISS\tSAVES\tKEYS\tRESTORED MIB\tSAVED MIB\tRESTORE S\tUPLOAD S\tMISS COST S")
	for _, g := range rep.Groups {
		mc := "-"
		if g.MissCostKnown {
			mc = msText(g.MissCostMS)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%.0f\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%s\n", g.Repo, g.Family, g.Lookups, 100*g.HitRate,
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
		fmt.Fprintf(out, "\n%d. %s  %s  %s  saves about %.1f min (%s)\n   %s\n   Fix: %s\n",
			i+1, f.Kind, f.Repo, f.Family, f.MinutesSaved, f.Basis, f.Detail, f.Fix)
	}
	fmt.Fprintf(out, "\nTotal: about %.1f minutes of job time in the period (the largest finding of each family, plus duplicates).\n", rep.MinutesSaved)
	fmt.Fprintln(out, "measured: from the measured job, restore and upload times. upper_bound: the fix can give less. no_data: the times are not known.")
}
