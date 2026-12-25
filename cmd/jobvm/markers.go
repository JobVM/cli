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
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/textcut"
)

var markersUsage = docsurl.Links(`usage: jobvm markers [list] --project P [--repo OWNER/NAME] [--limit N] [--json]
       jobvm markers show ID --project P [--json]
       jobvm markers add TEXT --project P [--at "2026-12-24 15:30"] [--link URL] [--repo OWNER/NAME [--workflow W] [--job J]] [--measure=false]
       jobvm markers remove ID --project P
       jobvm markers ignore ID...|--all --project P
       jobvm markers use ID...|--all --project P

  A change marker tells that something changed at a time (docs/optimize.md,
  "Change markers"): a workflow, code, a dependency, or a thing outside of
  JobVM. With "measure from here" (the default), VM sizes, Cache and the
  findings use only the jobs after it. The time is UTC, at most 60 days ago;
  no --at: now. "show" compares the jobs before and after the marker.
  "ignore" keeps the marker, and the numbers do not start again there, for
  each person; "use" ends this. No command deletes data. The data comes from
  the console of the controller (enable_console = true).
`)

// only is a spec with some of its parameters: the help of a command shows no
// flag that has no effect.
func only(s consoleapi.Spec, names ...string) consoleapi.Spec {
	s.Params = slices.DeleteFunc(slices.Clone(s.Params), func(p consoleapi.Param) bool { return !slices.Contains(names, p.Name) })
	return s
}

// markersCmd is "jobvm markers".
func markersCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	verb := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, args = args[0], args[1:]
	}
	var words []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		words, args = append(words, args[0]), args[1:]
	}
	help := slices.ContainsFunc(args, func(a string) bool { return slices.Contains([]string{"-h", "-help", "--help"}, a) })
	wrong := func(want string) (int, error) {
		fmt.Fprint(out, markersUsage)
		return 2, fmt.Errorf("markers %s: want %s", verb, want)
	}
	name, change := "markers "+verb, consoleapi.MarkerChangeSpec
	switch verb {
	case "list":
		if len(words) > 0 {
			return wrong("no argument")
		}
		return featureCmd(ctx, name, markersUsage, consoleapi.MarkersSpec, nil, args, out, printMarkers)
	case "show":
		if len(words) != 1 && !help {
			return wrong("one marker ID")
		}
		return featureCmd(ctx, name, markersUsage, consoleapi.MarkerSpec, map[string]string{"id": strings.Join(words, "")}, args, out, printMarker)
	case "add":
		if len(words) != 1 && !help {
			return wrong("one text in quotes, for example \"new runner image\"")
		}
		return featureCmd(ctx, name, markersUsage, only(change, "do", "text", "at", "link", "repo", "workflow", "job", "measure"), map[string]string{"do": consoleapi.MarkerAdd, "text": strings.Join(words, "")}, args, out, printMarkerChange)
	case "remove":
		if len(words) != 1 && !help {
			return wrong("one marker ID")
		}
		return featureCmd(ctx, name, markersUsage, only(change, "do", "id"), map[string]string{"do": consoleapi.MarkerRemove, "id": strings.Join(words, "")}, args, out, printMarkerChange)
	case "ignore", "use":
		n := len(args)
		args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--all" || a == "-all" })
		if all := len(args) < n; all == (len(words) > 0) && !help {
			return wrong("marker IDs, or --all")
		} else if all {
			words = []string{"all"}
		}
		usage := markersUsage
		if help { // --all is not a flag of the API
			usage += "\n  -all\n    \tall markers, in place of the IDs\n"
		}
		return featureCmd(ctx, name, usage, only(change, "do", "id", "measure"), map[string]string{"do": consoleapi.MarkerMeasure, "id": strings.Join(words, ","), "measure": fmt.Sprint(verb == "use")}, args, out, printMarkerChange)
	}
	fmt.Fprint(out, markersUsage)
	return 2, fmt.Errorf("markers: unknown command %q", verb)
}

const markerTime = "2006-01-02 15:04"

func printMarkers(out io.Writer, c common, l consoleapi.Markers) {
	if len(l.Markers) == 0 {
		fmt.Fprintln(out, "No change marker.")
		return
	}
	fmt.Fprintf(out, "Change markers of install %s: %d\n\n", c.name, l.Total)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "ID\tTIME (UTC)\tWHAT CHANGED\tSCOPE\tEFFECT")
	for _, m := range l.Markers {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", m.ID, m.At.UTC().Format(markerTime), dash(m.Text), dash(m.Scope()), m.State())
	}
	tw.Flush()
	if last := l.Offset + len(l.Markers); last < l.Total {
		fmt.Fprintf(out, "\n%d of %d markers. The next ones: --offset %d.\n", len(l.Markers), l.Total, last)
	}
}

func printMarkerLine(out io.Writer, m consoleapi.Marker) {
	fmt.Fprintf(out, "%s: %s\n  Time: %s UTC\n  Scope: %s\n  Effect: %s\n", m.ID, textcut.Printable(m.Text), m.At.UTC().Format(markerTime), textcut.Printable(m.Scope()), m.State())
	for _, x := range [][2]string{{"Link", m.Link}, {"By", m.Who}, {"Finding", m.Finding}} {
		if x[1] != "" {
			fmt.Fprintf(out, "  %s: %s\n", x[0], textcut.Printable(x[1]))
		}
	}
}

func printMarker(out io.Writer, _ common, d consoleapi.MarkerDetail) {
	printMarkerLine(out, d.Marker)
	fmt.Fprintln(out)
	if d.Comparison == nil {
		fmt.Fprintln(out, textcut.Printable(d.NoComparison))
		return
	}
	printComparison(out, d.Comparison)
}

func printComparison(out io.Writer, c *optimizewire.MarkerComparison) {
	fmt.Fprintf(out, "Compared: %s.\n", c.Period())
	if s := c.FewJobs(); s != "" {
		fmt.Fprintln(out, s)
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "VALUE\tBEFORE\tAFTER\tRESULT")
	fmt.Fprintf(tw, "Jobs\t%d\t%d\t-\n", c.JobsBefore, c.JobsAfter)
	for _, r := range c.Rows {
		b, a := r.Texts()
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Name, b, a, dash(r.ResultText()))
	}
	tw.Flush()
}

func printMarkerChange(out io.Writer, c common, r consoleapi.MarkerChange) {
	if r.Marker != nil {
		printMarkerLine(out, *r.Marker)
	}
	for _, m := range r.Markers {
		fmt.Fprintf(out, "%s: %s, %s\n", m.ID, textcut.Printable(m.Text), m.State())
	}
	fmt.Fprintln(out, textcut.Printable(r.Text))
	if r.Removable() {
		fmt.Fprintf(out, "To remove it: %s\n", c.cmd("jobvm markers remove "+r.Marker.ID))
	}
}

// printMarkerNote prints the change marker of an applied finding.
func printMarkerNote(out io.Writer, c common, n *optimizewire.MarkerNote) {
	if n != nil {
		fmt.Fprintln(out, textcut.Printable(c.cmd(n.Text)))
	}
}
