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
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/textcut"
)

var reposUsage = docsurl.Links(`usage: jobvm repos --project P [--canary hide|show] [--json]
       jobvm repos show OWNER/NAME --project P [--canary hide|show]
                  [--ignore-markers all|ID,...] [--json]

  The repositories with a job in the last 7 days: the jobs, the failed jobs,
  the run time and the cost. "show" gives the causes, the frequent errors, the
  workflows of one repository, and which of them became slower or faster. It is the same data as the page
  Repositories of the console. The data comes from the console of the
  controller (enable_console = true). The canary jobs that JobVM starts to
  test the install are hidden, but a failed one is not. --canary show adds
  them.
`)

// reposCmd is "jobvm repos".
func reposCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "show" {
		repo := "OWNER/NAME" // for the help only
		if args = args[1:]; len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			repo, args = args[0], args[1:]
		} else if len(args) == 0 || !slices.Contains([]string{"-h", "-help", "--help"}, args[0]) {
			return 2, fmt.Errorf("repos show: give a repository, %s", repo)
		}
		return featureCmd(ctx, "repos show", reposUsage, consoleapi.RepoSpec, map[string]string{"repo": repo}, args, out, printRepo)
	}
	return featureCmd(ctx, "repos", reposUsage, consoleapi.ReposSpec, nil, args, out, printRepos)
}

// jobUSD is a cost with the count of the jobs whose cost is not known.
func jobUSD(usd float64, known, all int) string {
	if known == 0 {
		return "-"
	}
	s := fmt.Sprintf("%.2f USD", usd)
	if known < all {
		s += fmt.Sprintf(" (%d of %d jobs)", known, all)
	}
	return s
}

// repoUSD is the cost of a repository.
func repoUSD(usd *float64) string {
	if usd == nil {
		return "not known"
	}
	return fmt.Sprintf("%.2f USD", *usd)
}

// costNote tells how many jobs have no cost.
func costNote(none int) string {
	s := "The cost is an estimate for these jobs"
	if none > 0 {
		s += fmt.Sprintf(", without %d jobs whose cost is not known", none)
	}
	return s + "."
}

func printRepos(out io.Writer, c common, r consoleapi.Repos) {
	canaryNote(out, r.HiddenCanary)
	days := fmt.Sprintf("%d days", r.Days)
	if len(r.Repos) == 0 {
		if len(r.Errors) == 0 {
			fmt.Fprintf(out, "No repository had a job in the last %s.\n", cmp.Or(r.Covers, days))
			coversNote(out, r.Covers, days, r.CoversWhy)
		}
		return
	}
	fmt.Fprintf(out, "Repositories of install %s, last %s\n", c.name, cmp.Or(r.Covers, days))
	coversNote(out, r.Covers, days, r.CoversWhy)
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "REPOSITORY\tJOBS\tFAILED\tMEDIAN RUN\tCOST\tLAST JOB (UTC)")
	none := 0
	for _, t := range r.Repos {
		none += t.NoCost
		fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\t%s\n", dash(t.Repo), t.Jobs, t.Failed, jobTime(t.RunMS), repoUSD(t.CostUSD), t.LastAt.UTC().Format("01-02 15:04"))
	}
	tw.Flush()
	fmt.Fprintf(out, "\n%s\n", costNote(none))
	if r.NoRepo > 0 {
		fmt.Fprintf(out, "\n%d jobs are not in the list, because their repository is not known.\n", r.NoRepo)
	}
	fmt.Fprintf(out, "\n%s gives the causes and the frequent errors.\n", c.cmd("\"jobvm repos show OWNER/NAME\""))
}

func printRepo(out io.Writer, _ common, r consoleapi.Repo) {
	canaryNote(out, r.HiddenCanary)
	if r.Jobs == 0 {
		if r.CoversWhy != "" && len(r.Errors) == 0 {
			fmt.Fprintf(out, "%s: no job in the last %s. %s.\n", dash(r.Repo), r.Covers, textcut.Printable(r.CoversWhy))
		}
		return // the read failed: featureCmd printed the error
	}
	days := fmt.Sprintf("%d days", r.Days)
	fmt.Fprintf(out, "%s: %d of %d jobs failed in the last %s\n", dash(r.Repo), r.Failed, r.Jobs, cmp.Or(r.Covers, days))
	coversNote(out, r.Covers, days, r.CoversWhy)
	for _, k := range consoleapi.JobCauses {
		if n := r.Causes[k]; n > 0 {
			fmt.Fprintf(out, "  %s: %d\n", causeWord(k), n)
		}
	}
	fmt.Fprintf(out, "Waiting %d, running %d, slow %s\n", r.Waiting, r.Running, slowText(r.Slow, r.SlowWhy))
	slowNote(out, r.SlowWhy)
	fmt.Fprintf(out, "Median run time: %s. Cost: %s. %s\n", jobTime(r.RunMS), repoUSD(r.CostUSD), costNote(r.NoCost))
	if len(r.Frequent) > 0 {
		fmt.Fprintln(out, "\nFrequent errors (list the jobs with \"jobvm jobs --since 7d --view failed --error SIGNATURE\"):")
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, e := range r.Frequent {
			fmt.Fprintf(tw, "  %d\t%s\t%s\t%s\n", e.Jobs, e.Sig, e.LastAt.UTC().Format(time.DateOnly), dash(e.Shape))
		}
		tw.Flush()
	}
	if len(r.Workflows) > 0 {
		fmt.Fprintln(out)
		tw := texttable.New(out, 0)
		fmt.Fprintln(tw, "WORKFLOW\tJOBS\tFAILED\tMEDIAN RUN\tLAST JOB (UTC)")
		for _, t := range r.Workflows {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\n", dash(t.Workflow), t.Jobs, t.Failed, jobTime(t.RunMS), t.LastAt.UTC().Format("01-02 15:04"))
		}
		tw.Flush()
	}
	if r.WorkflowsLeft > 0 {
		fmt.Fprintf(out, "%d more workflows are not in the list.\n", r.WorkflowsLeft)
	}
	printRunChanges(out, r.Changes, false)
	if r.URL != "" {
		fmt.Fprintf(out, "\n%s\n", textcut.Printable(r.URL))
	}
}
