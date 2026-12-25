// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The commands alerts and report: clients of the console API, as jobvm jobs.

import (
	"context"
	"fmt"
	"io"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/textcut"
)

var alertsUsage = docsurl.Links(`usage: jobvm alerts --project P [--region R] [--name jobvm] [--json]

  The conditions of the alert policies that are true now, with the next
  step: the same data as the page Alerts of the console. It also tells
  if the alert policies and a notification address exist. The data comes
  from the console of the controller (enable_console = true).
  See docs/observability.md.
`)

var reportUsage = docsurl.Links(`usage: jobvm report --project P [--region R] [--name jobvm] [--json]

  The report of the last 7 complete days (UTC), compared with the 7 days
  before: jobs, failed jobs, cost (an estimate) and the largest savings. It is
  the same data as the page Weekly report of the console. The data
  comes from the console of the controller (enable_console = true).
  See docs/observability.md.
`)

func alertsCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "alerts", alertsUsage, consoleapi.AlertsSpec, nil, args, out, printAlerts)
}

func reportCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "report", reportUsage, consoleapi.WeekSpec, nil, args, out, func(out io.Writer, _ common, w consoleapi.Week) {
		for _, l := range w.Lines() {
			fmt.Fprintln(out, textcut.Printable(l))
		}
	})
}

func printAlerts(out io.Writer, c common, a consoleapi.Alerts) {
	fmt.Fprintf(out, "Alerts of install %s: %d open, %d clear, %d not known\n", c.name, a.Open, a.Clear, a.Unknown)
	switch {
	case a.Policies == consoleapi.Unknown:
		fmt.Fprintln(out, "Messages: not known. JobVM cannot tell if you get a message for an alert.")
	case a.Policies == consoleapi.No:
		fmt.Fprintln(out, "Messages: none. This install has no alert policy.")
	case a.Notify == consoleapi.No:
		fmt.Fprintln(out, "Messages: none. The alert policies exist, but no notification address is set.")
	default:
		fmt.Fprintln(out, "Messages: the alert policies send to a notification address.")
	}
	for _, x := range a.NewJobs {
		word := map[string]string{consoleapi.AlertOpen: "new jobs wait", consoleapi.AlertClear: "new jobs start"}[x.State]
		if word == "" {
			word = "not known"
		}
		fmt.Fprintf(out, "%s: %s. %s.\n", x.Name, word, textcut.Printable(x.Detail))
	}
	if a.Waiting != nil {
		fmt.Fprintf(out, "Jobs that wait now: %s\n", a.Waiting)
	}
	for _, state := range []string{consoleapi.AlertOpen, consoleapi.Unknown} {
		title := "Open:"
		if state == consoleapi.Unknown {
			title = "Not known:"
		}
		for _, x := range a.Alerts {
			if x.State != state {
				continue
			}
			if title != "" {
				fmt.Fprintf(out, "\n%s\n", title)
				title = ""
			}
			fmt.Fprintf(out, "  %s (%s): %s\n", textcut.Printable(x.Name), x.Severity, textcut.Printable(x.Detail))
			if x.Command != "" {
				fmt.Fprintf(out, "    Next step: %s\n", textcut.Printable(x.Command))
			}
		}
	}
}
