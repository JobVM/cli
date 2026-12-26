// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/textcut"
)

// rerunCmd is "jobvm jobs rerun ID": the plan, and with --what the re-run.
func rerunCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	id := "ID"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	fixed := map[string]string{"id": id}
	// --what selects the change, which has its own parameters. The help shows
	// the flags of the change.
	if slices.ContainsFunc(args, func(a string) bool {
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		return strings.HasPrefix(a, "-") && slices.Contains([]string{"what", "attempt", "h", "help"}, name)
	}) {
		return featureCmd(ctx, "jobs rerun", jobsRerunUsage, consoleapi.RerunSpec, fixed, args, out, printRerun)
	}
	return featureCmd(ctx, "jobs rerun", jobsRerunUsage, consoleapi.RerunPlanSpec, fixed, args, out, printRerunPlan)
}

func printRerunPlan(out io.Writer, c common, p consoleapi.RerunPlan) {
	fmt.Fprintf(out, "Job %s: %s", p.JobID, dash(p.Repo))
	for _, s := range []string{p.Workflow, p.JobName} {
		if s != "" {
			fmt.Fprintf(out, " / %s", textcut.Printable(s))
		}
	}
	if p.Conclusion != "" {
		fmt.Fprintf(out, ", %s, attempt %d of run %s", textcut.Printable(p.Conclusion), p.Attempt, p.RunID)
	}
	fmt.Fprintln(out)
	switch {
	case p.Asked != "":
		fmt.Fprintln(out, textcut.Printable(p.Asked))
	case p.Why != "":
		fmt.Fprintf(out, "No re-run is possible here. %s\n", textcut.Printable(p.Why))
	case !p.ActionsOn:
		fmt.Fprintln(out, "The console cannot start a re-run: its actions are off (Terraform console_actions). Use the GitHub CLI:")
		for _, x := range p.Commands {
			fmt.Fprintf(out, "  %s\n", textcut.Printable(x))
		}
	default:
		if p.Held != "" {
			fmt.Fprintf(out, "This install is %s: the new jobs wait until you resume.\n", p.Held)
		}
		fmt.Fprintf(out, "Failed jobs of the run: %d. %s\n", p.FailedCount, textcut.Printable(strings.Join(p.Failed, ", ")))
		if p.OtherRunners > 0 {
			fmt.Fprintf(out, "%d of them did not run on JobVM. GitHub starts them again on their own runners.\n", p.OtherRunners)
		}
		fmt.Fprintln(out, "GitHub starts the jobs again with the same commit. They use VM time, and a deploy step can run again.")
		fmt.Fprintf(out, "  Event: %s\n  Branch or tag: %s\n  Commit: %s", dash(p.Event), dash(p.Branch), dash(p.Commit))
		if !p.CommitAt.IsZero() {
			fmt.Fprintf(out, " of %s", p.CommitAt.UTC().Format("2006-01-02 15:04 UTC"))
		}
		fmt.Fprintln(out)
		if p.Fork {
			fmt.Fprintln(out, "  The code is from a fork, or its source repository is gone.")
		}
		fmt.Fprintf(out, "Only this job: %s\n", c.cmd(fmt.Sprintf("jobvm jobs rerun %s --what job --attempt %d", p.JobID, p.Attempt)))
		if p.FailedCount > 1 {
			fmt.Fprintf(out, "All failed jobs: %s\n", c.cmd(fmt.Sprintf("jobvm jobs rerun %s --what failed --attempt %d", p.JobID, p.Attempt)))
		}
	}
	if p.URL != "" {
		fmt.Fprintf(out, "GitHub: %s\n", textcut.Printable(p.URL))
	}
}

func printRerun(out io.Writer, _ common, r consoleapi.RerunResult) {
	what := "the job and the jobs that need it"
	if r.What == consoleapi.RerunFailed {
		what = "all failed jobs of the run"
	}
	if r.Result == "already" {
		fmt.Fprintf(out, "The console started a re-run of attempt %d before. Nothing new started.\n", r.Attempt)
	} else {
		fmt.Fprintf(out, "GitHub starts %s again (%s, run %s, after attempt %d).\n", what, dash(r.Repo), r.RunID, r.Attempt)
	}
	fmt.Fprintf(out, "GitHub: %s\n", textcut.Printable(r.URL))
}

var auditUsage = docsurl.Links(`usage: jobvm audit --project P [--kind mode|rerun|finding|login|tool|config|marker] [--since 24h|7d|14d] [--q TEXT] [--limit N] [--offset N] [--json]

  Who changed something in the install in the last 14 days: the same rows
  as the Audit page of the console. The console token is shared: for a
  session with the token or a passkey, no name is known. The data comes
  from the console of the controller (enable_console = true).

  Google Cloud knows the person of a deployment. The command that shows the
  person is below the table.

  Example:
    jobvm audit --project my-project --kind config --since 7d
`)

// auditCmd is "jobvm audit".
func auditCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "audit", auditUsage, consoleapi.AuditSpec, nil, args, out, printAudit)
}

func printAudit(out io.Writer, c common, a consoleapi.Audit) {
	for _, n := range a.Notes {
		fmt.Fprintf(out, "Note: %s\n", textcut.Printable(n))
	}
	if len(a.Rows) == 0 {
		if len(a.Errors) == 0 {
			fmt.Fprintf(out, "No change matches in the last %s.\n", consoleapi.Period(a.Hours()).Text())
		}
		return
	}
	fmt.Fprintf(out, "Changes of install %s, last %s: %d rows\n\n", c.name, consoleapi.Period(a.Hours()).Text(), a.Total)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "TIME (UTC)\tWHAT\tWHO\tREPOSITORY\tDETAIL")
	for _, r := range a.Rows {
		what, detail := r.What, r.Detail
		if r.Count > 1 {
			what += fmt.Sprintf(", %d times", r.Count)
			if detail != "" {
				detail += "; "
			}
			detail += "the first at " + r.FirstAt.UTC().Format("2006-01-02 15:04")
		}
		if r.Unchecked {
			what += " (not checked)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.At.UTC().Format("2006-01-02 15:04"), dash(what), dash(r.Who), dash(r.Repo), dash(detail))
		for _, s := range r.Settings {
			fmt.Fprintf(tw, "\t\t\t\t%s: %s\n", dash(s.Name), dash(s.Change()))
		}
		if r.SettingsLeft > 0 {
			fmt.Fprintf(tw, "\t\t\t\tand %d more settings\n", r.SettingsLeft)
		}
	}
	tw.Flush()
	if s := a.NextPart(); s != "" {
		fmt.Fprintln(out, "\n"+s)
	}
	if a.DeployCommand != "" && slices.ContainsFunc(a.Rows, func(r consoleapi.AuditRow) bool { return r.Kind == "config" }) {
		fmt.Fprintf(out, "\nWho made a deployment? Run this command with your own account:\n  %s\n", textcut.Printable(a.DeployCommand))
	}
}
