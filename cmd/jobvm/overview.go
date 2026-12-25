// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// "jobvm overview", "jobvm github" and "jobvm capacity": the pages of the
// console that had no command. They are clients of the console API
// (consoleclient.go).

import (
	"cmp"
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/internal/textcut"
)

var overviewUsage = docsurl.Links(`usage: jobvm overview --project P [--json]

  Is the install healthy, and what changed: the operator mode, the checks
  that need work, the jobs that wait and run now, and the jobs, the start time and the cost of each of the
  last 14 days. The same data as the Overview page of the console. The cost
  is an estimate. The data comes from the console of the controller
  (enable_console = true). With the console off, use "jobvm doctor".
`)

func overviewCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "overview", overviewUsage, consoleapi.OverviewSpec, nil, args, out, printOverview)
}

func printOverview(out io.Writer, c common, r consoleapi.Overview) {
	fmt.Fprintf(out, "Install %s, version %s, license: %s\n", r.Install.Name, dash(r.Install.Version), dash(r.Install.License))
	if r.ModeText != "" {
		fmt.Fprintf(out, "Mode: %s\n", textcut.Printable(r.ModeText))
	}
	if r.ModeSet != "" {
		fmt.Fprintf(out, "%s\n", textcut.Printable(r.ModeSet))
	}
	n := r.Checks
	if n["PASS"]+n["WARN"]+n["FAIL"]+n["SKIP"] == 0 {
		fmt.Fprintln(out, "Checks: no result")
	} else {
		fmt.Fprintf(out, "Checks (%s UTC): %d FAIL, %d WARN, %d PASS, %d SKIP\n", r.ChecksAt.UTC().Format("2006-01-02 15:04"), n["FAIL"], n["WARN"], n["PASS"], n["SKIP"])
	}
	for _, p := range r.Problems {
		core.Complete(&p) // an older controller sends no headline
		fmt.Fprintf(out, "  %s %s: %s\n", p.Status, p.ID, textcut.Printable(p.Headline))
		for _, l := range core.ProblemLines(p.Result) {
			fmt.Fprintf(out, "    %s\n", textcut.Printable(l))
		}
	}
	if r.More > 0 {
		fmt.Fprintf(out, "  and %d more. %s shows all.\n", r.More, c.cmd("\"jobvm doctor\""))
	}
	if j := r.JobsNow; j != nil && j.Reading {
		fmt.Fprintln(out, "Jobs now: the controller reads them. Run the command again in one minute.")
	} else if j != nil {
		fmt.Fprintf(out, "Jobs now: %s waiting, %s running, %s failed in 24 hours\n", j.Waiting, j.Running, j.Failed)
	}
	if r.JobsNote != "" {
		fmt.Fprintf(out, "%s\n", textcut.Printable(r.JobsNote))
	}
	if len(r.Days) == 0 {
		return
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "DAY (UTC)\tJOBS\tPASSED\tFAILED\tSTART MEDIAN\tSTART P95\tCOST (ESTIMATE)")
	num := func(v *int) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprint(*v)
	}
	ms := func(v *int64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%.1f s", float64(*v)/1000)
	}
	for _, d := range slices.Backward(r.Days) {
		cost, day := "-", d.Day
		if d.CostUSD != nil {
			cost = fmt.Sprintf("%.2f USD", *d.CostUSD)
		}
		if !d.Complete {
			day += " (not complete)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", day, num(d.Jobs), num(d.Passed), num(d.Failed), ms(d.StartP50MS), ms(d.StartP95MS), cost)
	}
	tw.Flush()
	fmt.Fprintln(out, "\"-\" is no data.")
}

var githubUsage = docsurl.Links(`usage: jobvm github --project P [--json]

  The connection to GitHub as the controller sees it: the state of each App
  or token, the rate limits, the failed calls and the last webhooks. It
  also shows if a booster App helps: an extra GitHub App that adds its own
  API budget (docs/github-apps.md). The same data as the page Connection of the console. The data comes from the
  console of the controller (enable_console = true). With the console off,
  use "jobvm doctor --stage github": it calls GitHub from your computer.
`)

func githubCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "github", githubUsage, consoleapi.GitHubSpec, nil, args, out, printGitHub)
}

func printGitHub(out io.Writer, _ common, r consoleapi.GitHub) {
	switch {
	case r.GitLabOnly:
		fmt.Fprintln(out, "This install uses only GitLab.")
	case len(r.Identities) == 0:
		fmt.Fprintln(out, "The controller has no GitHub App and no token.")
	}
	for _, x := range r.Identities {
		fmt.Fprintf(out, "%s %s (%s, from %s): %s\n", x.Status, dash(x.Name), x.Kind, dash(x.Source), textcut.Printable(x.Reason))
		for _, b := range x.Limits {
			low := ""
			if b.Low {
				low = ", LOW"
			}
			fmt.Fprintf(out, "  %s %s: %d of %d left, reset in %s%s\n", textcut.Printable(b.Identity), b.Resource, b.Remaining, b.Limit, b.Reset, low)
		}
		for _, n := range x.Notes {
			fmt.Fprintf(out, "  %s\n", textcut.Printable(n))
		}
	}
	printAppPool(out, r.Pool)
	calls := func(title string, l []consoleapi.GitHubCall) {
		fmt.Fprintf(out, "\n%s: %d\n", title, len(l))
		for _, e := range l {
			status := "no answer"
			if e.Status > 0 {
				status = fmt.Sprint(e.Status)
			}
			fmt.Fprintf(out, "  %s UTC  %s %s  %s  %s\n", e.Time.UTC().Format("01-02 15:04:05"), e.Method, textcut.Printable(e.Path), status, textcut.Printable(e.Error))
		}
	}
	calls("Last webhooks", r.Webhooks)
	calls("Last failed calls", r.Failed)
	var codes []string
	for _, k := range slices.Sorted(maps.Keys(r.Codes)) {
		codes = append(codes, fmt.Sprintf("%s: %d", k, r.Codes[k]))
	}
	if len(codes) > 0 {
		fmt.Fprintf(out, "\nAnswers of GitHub in the last hour: %s\n", strings.Join(codes, ", "))
	}
	fmt.Fprintln(out, "The calls and the webhooks are in the memory of one instance of the controller: a new instance starts with none.")
}

// appAdvice is the text of an advice about the booster Apps.
var appAdvice = map[string]string{
	github.AdviceFine:    "not needed now: the GitHub API budget is fine",
	github.AdviceUnknown: "not known: no budget was read yet",
	github.AdviceInstall: "to do: an App is not installed, so it gives no budget",
	github.AdviceAdd:     "recommended: an account has less than 10 % of its GitHub API budget left",
}

// printAppPool prints the Apps and the budget that is left for each account.
func printAppPool(out io.Writer, p *github.AppPool) {
	if p == nil {
		return
	}
	fmt.Fprintf(out, "\nBooster Apps (extra GitHub Apps with their own API budget): %s\n", cmp.Or(appAdvice[p.Advice], p.Advice))
	for _, o := range p.Owners {
		left := "not known yet"
		if o.Read > 0 {
			left = fmt.Sprintf("%d of %d calls left in %d of %d Apps", o.Remaining, o.Limit, o.Read, o.Apps)
		}
		fmt.Fprintf(out, "  %s: %s\n", textcut.Printable(o.Owner), left)
	}
	for _, a := range p.Apps {
		kind, state := "booster", string(a.Health)
		if a.Primary {
			kind = "primary"
		}
		if a.NotInstalled {
			state = "not installed"
			if a.InstallURL != "" {
				state += ", install it: " + a.InstallURL
			}
		}
		fmt.Fprintf(out, "  App %s (%s): %s\n", textcut.Printable(a.Name), kind, textcut.Printable(state))
		for _, o := range a.Owners {
			switch {
			case o.Installed == github.InstalledNo:
				if !a.NotInstalled {
					fmt.Fprintf(out, "    %s: not installed\n", textcut.Printable(o.Owner))
				}
			case o.Budget != nil:
				fmt.Fprintf(out, "    %s: %d of %d calls left\n", textcut.Printable(o.Owner), o.Budget.Remaining, o.Budget.Limit)
			}
		}
	}
}

var capacityUsage = docsurl.Links(`usage: jobvm capacity --project P [--only-region NAME] [--machine-type NAME] [--limit N] [--json]

  Where the cloud can give spot VMs now, for each region and machine type:
  the score, the price, and the launch failures and preemptions of this
  install in 24 hours. The same data as the page Spot capacity of the
  console. The data comes from the console of the controller
  (enable_console = true).
`)

func capacityCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "capacity", capacityUsage, consoleapi.CapacitySpec, nil, args, out, printCapacity)
}

func printCapacity(out io.Writer, _ common, r consoleapi.Capacity) {
	if !r.Advice {
		fmt.Fprintln(out, "The advice about the spot capacity is off in this install (capacity_advice).")
	}
	if r.Updated != "" {
		fmt.Fprintf(out, "Last read: %s (%s)\n", r.Updated, dash(r.Status))
	}
	if len(r.Rows) == 0 {
		fmt.Fprintln(out, "No region and machine type matches.")
		return
	}
	sum := func(m map[string]int) (n int) {
		for _, v := range m {
			n += v
		}
		return n
	}
	price := func(v float64) string {
		if v == 0 {
			return "-"
		}
		return fmt.Sprintf("%.4f USD", v)
	}
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "REGION\tMACHINE TYPE\tCAPACITY\tSCORE\tSPOT/H\tON DEMAND/H\tLAUNCH FAILURES\tPREEMPTIONS")
	for _, x := range r.Rows {
		fails, stops := "-", "-"
		if x.Own != nil {
			fails, stops = fmt.Sprint(sum(x.Own.LaunchFail)), fmt.Sprint(x.Own.Preemptions)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%.2f\t%s\t%s\t%s\t%s\n", x.Region, x.MachineType, strings.ReplaceAll(x.Class, "_", " "), x.Obtainability, price(x.SpotHour), price(x.OnDemandHour), fails, stops)
	}
	tw.Flush()
	if len(r.Rows) < r.Total {
		fmt.Fprintf(out, "%d of %d rows. Use a filter or --limit.\n", len(r.Rows), r.Total)
	}
}
