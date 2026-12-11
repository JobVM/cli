// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/rightsize"
	"github.com/jobvm/cli/providers/gcp/machine"
)

const rightsizeUsage = `usage: jobvm rightsize --project P [--name jobvm] [--since 14d] [--all] [--json]

  Shape suggestions from the measured CPU and memory use of the jobs
  (docs/rightsizing.md). For each repository, workflow, job name and
  vCPU count: the p95 CPU and memory use against the VM shape, and a
  smaller vCPU count when the p95 use fits with headroom, with the saving
  from the price catalog and the job times. It reads the event job.usage
  from Cloud Logging with your credentials (roles/logging.viewer). It
  never changes a shape: you change the runs-on labels.
`

// rightsizePrices is the price catalog. Tests replace it.
var rightsizePrices rightsize.Prices = machine.TypePrice

// rightsizeReport is the JSON output of jobvm rightsize.
type rightsizeReport struct {
	Install   string    `json:"install"`
	Since     time.Time `json:"since"`
	Truncated bool      `json:"truncated"`
	PriceDate string    `json:"price_date"`
	rightsize.Report
}

// rightsizeCmd is "jobvm rightsize".
func rightsizeCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("rightsize", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, rightsizeUsage); fs.PrintDefaults() }
	var c common
	c.bind(fs)
	since := fs.String("since", "14d", "period: days (14d) or a duration (36h)")
	all := fs.Bool("all", false, "also print the groups without a suggestion")
	asJSON := fs.Bool("json", false, "print JSON")
	max := fs.Int("max", 100000, "the most job.usage events to read")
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
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	from := time.Now().Add(-d)
	rs, err := eventSource(ctx, c, from, string(events.JobUsage), *max)
	if err != nil {
		return 1, err
	}
	rep := rightsizeReport{Install: c.name, Since: from.UTC().Truncate(time.Second), Truncated: len(rs) >= *max,
		PriceDate: machine.PriceDate, Report: rightsize.Analyze(rs, d, rightsizePrices)}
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
			fmt.Fprintf(out, "Findings from the pressure and network health (%d jobs with the eBPF plugin; docs/rightsizing.md):\n", rep.HealthJobs)
		}
		n++
		fmt.Fprintf(out, "%s %s %s (%d vCPUs):\n", dash(s.Repo), dash(s.Workflow), dash(s.JobName), s.VCPUs)
		for _, f := range s.Findings {
			fmt.Fprintf(out, "  %s: %s p95 %.1f %s (limit %g %s). %s\n", f.Code, f.Key, f.Value, f.Unit, f.Limit, f.Unit, f.Advice)
		}
	}
}

func printRightsize(out io.Writer, rep rightsizeReport, all bool) {
	fmt.Fprintf(out, "Right-sizing of install %s since %s: %d sampled jobs in %d groups (list prices of %s)\n",
		rep.Install, rep.Since.Format(time.RFC3339), rep.Jobs, rep.Groups, rep.PriceDate)
	if rep.Truncated {
		fmt.Fprintln(out, "Note: the read stopped at the --max limit (the newest events). Use --max or a shorter --since.")
	}
	if rep.Jobs == 0 {
		fmt.Fprintln(out, "No job.usage events. The controller writes them from the release with right-sizing (docs/rightsizing.md); GCE VMs only.")
		return
	}
	fmt.Fprintln(out)
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tWORKFLOW\tJOB\tJOBS\tTYPE\tCPU P95\tMEM P95\tUSD/MONTH\tSUGGESTION\tSAVES USD/MONTH\tNOTES")
	shown := 0
	for _, s := range rep.Suggestions {
		if s.SuggestCPU == 0 && !all {
			continue
		}
		shown++
		sug, save := s.Change(), fmt.Sprintf("%.2f", s.SaveUSDMonth)
		if sug == "" {
			sug, save = "keep", "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%.1f of %d (%.0f %%)\t%.1f of %.0f GB (%.0f %%)\t%.2f\t%s\t%s\t%s\n",
			dash(s.Repo), dash(s.Workflow), dash(s.JobName), s.Jobs, s.MachineType,
			s.CoresP95, s.VCPUs, s.CPUP95Pct, s.MemP95GB, s.MemGB, s.MemP95Pct, s.USDMonth, sug, save, dash(strings.Join(s.Notes, ",")))
	}
	tw.Flush()
	if shown == 0 {
		fmt.Fprintln(out, "No suggestion: no group fits a smaller shape. --all prints all groups.")
	}
	printFindings(out, rep)
	fmt.Fprintln(out)
	fmt.Fprintf(out, "Total saving of the suggestions: about %.2f USD per 30 days, if the job times stay the same.\n", rep.SaveUSDMonth)
	fmt.Fprintf(out, "Rule: the p95 CPU use is at most %.0f %% of the new vCPUs, and the p95 peak memory at most %.0f %% of the new memory; %d jobs or more.\n",
		100*rightsize.TargetCPU, 100*rightsize.TargetMem, rightsize.MinJobs)
	fmt.Fprintln(out, "JobVM changes no shape. Change the runs-on label (for example cpu=4) and compare the job times.")
}
