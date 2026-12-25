// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/jobend"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/textcut"
)

var timelineUsage = docsurl.Links(`usage: jobvm timeline --project P [--name jobvm] [--since 24h] [--repo owner/name] [--json]

  The start timeline of the jobs (docs/start-time.md): p50 and p95 of
  each phase, from the job creation on GitHub to the delete of the VM,
  the failure classes with the infrastructure failure rate, and the
  pressure and network values of the jobs with the eBPF plugin. It reads
  the events job.timeline and job.failure from Cloud Logging with your
  credentials (roles/logging.viewer).
`)

// timelineReport is the JSON output of jobvm timeline.
type timelineReport struct {
	Install   string    `json:"install"`
	Since     time.Time `json:"since"`
	Repos     []string  `json:"repos,omitempty"`
	Truncated bool      `json:"truncated"`
	jobend.Report
}

// timelineCmd is "jobvm timeline".
func timelineCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("timeline", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { printHelp(out, fs, timelineUsage) }
	var c common
	c.bind(fs)
	since := fs.String("since", "24h", "period: days (7d) or a duration (36h)")
	asJSON := fs.Bool("json", false, "print JSON")
	max := fs.Int("max", 50000, "the most events of each name to read")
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
	rep := timelineReport{Install: c.name, Repos: c.repos, Since: from.UTC().Truncate(time.Second)}
	// The two reads run at the same time, with one progress line.
	ctx, _ = progress.Reading(ctx, "reads job events")
	names := []events.Name{events.JobTimeline, events.JobFailure}
	reads := make([]struct {
		rs  []events.Record
		cut bool
		err error
	}, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			r := &reads[i]
			r.rs, r.cut, r.err = readEvents(ctx, c, from, string(name), *max, jobend.ReportDetails...)
		})
	}
	wg.Wait()
	var all []events.Record
	for _, r := range reads {
		if r.err != nil {
			return 1, r.err
		}
		rep.Truncated = rep.Truncated || r.cut
		all = append(all, r.rs...)
	}
	rep.Report = jobend.Summarize(all)
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(rep)
	}
	printTimeline(out, rep)
	return 0, nil
}

// printHealthStats prints the spread of the pressure and network values
// of the jobs (docs/ebpf.md, "Pressure and network health").
func printHealthStats(out io.Writer, rep timelineReport) {
	if rep.HealthJobs == 0 {
		return
	}
	fmt.Fprintln(out)
	fmt.Fprintf(out, "Pressure and network health (eBPF plugin): %d of %d jobs. The value of a job is its p95 or rate.\n", rep.HealthJobs, rep.Jobs)
	if rep.StepsCutJobs > 0 {
		fmt.Fprintf(out, "Note: The report of %d jobs does not have all steps (size limit). See %s\n", rep.StepsCutJobs, docsurl.URL("docs/ebpf.md#job-facts"))
		var jobs []string
		for _, j := range rep.StepsCut {
			s := textcut.Printable(j.JobID)
			if j.StepsDropped > 0 {
				s += fmt.Sprintf(" (%d steps missing)", j.StepsDropped)
			}
			jobs = append(jobs, s)
		}
		if n := rep.StepsCutJobs - len(jobs); n > 0 && len(jobs) > 0 {
			jobs = append(jobs, fmt.Sprintf("and %d more", n))
		}
		if len(jobs) > 0 {
			fmt.Fprintf(out, "The jobs: %s\n", strings.Join(jobs, ", "))
		}
	}
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "VALUE\tJOBS\tMEDIAN\tP95")
	for _, h := range rep.Health {
		fmt.Fprintf(tw, "%s\t%d\t%.1f\t%.1f\n", h.Key, h.N, h.P50, h.P95)
	}
	tw.Flush()
}

func seconds(ms int64) string { return fmt.Sprintf("%.1f", float64(ms)/1000) }

func printTimeline(out io.Writer, rep timelineReport) {
	fmt.Fprintf(out, "Start timeline of install %s%s since %s: %d jobs (%d with all phases)\n",
		rep.Install, ofRepos(rep.Repos), rep.Since.Format(time.RFC3339), rep.Jobs, rep.Complete)
	if rep.Truncated {
		fmt.Fprintln(out, "Note: the read stopped at the --max limit (the newest events). Use --max or a shorter --since.")
	}
	if rep.Jobs == 0 && len(rep.Repos) > 0 {
		fmt.Fprintln(out, noDataOf("job.timeline", rep.Repos))
		return
	}
	if rep.Jobs == 0 {
		fmt.Fprintln(out, docsurl.Links("No job.timeline events. The controller writes them from the release with the start timeline (docs/start-time.md)."))
		return
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "PHASE\tJOBS\tMEDIAN (S)\tP95 (S)")
	for _, p := range rep.Phases {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", p.Phase, p.N, seconds(p.P50MS), seconds(p.P95MS))
	}
	tw.Flush()
	printHealthStats(out, rep)
	fmt.Fprintln(out)
	fmt.Fprintf(out, "Infrastructure failure rate: %.2f %% (%d of %d jobs)\n", 100*rep.InfraRate, rep.InfraFailures, rep.Jobs)
	if n := rep.SizeFailures(); n > 0 {
		fmt.Fprintf(out, "Of these failures, %d are out of memory or a full disk: the job, or a VM that is too small, is often the cause.\n", n)
	}
	if len(rep.Failures) == 0 {
		fmt.Fprintln(out, "No failed or cancelled jobs.")
		return
	}
	tw = texttable.New(out, 0)
	fmt.Fprintln(tw, "CLASS\tKIND\tJOBS")
	for _, f := range rep.Failures {
		fmt.Fprintf(tw, "%s\t%s\t%d\n", f.Class, f.Kind(), f.N)
	}
	tw.Flush()
}
