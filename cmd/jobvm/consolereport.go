// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// jobvm rightsize and jobvm cache report read the log themselves, so they use
// the full period and no change marker. With --console or --ignore-markers,
// they print the report of the console page, which starts at the markers.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/textcut"
)

// consoleReport has the flags of a report that the console has too.
type consoleReport struct {
	fs          *flag.FlagSet
	use         *bool
	ignore, url *string
}

func bindConsoleReport(fs *flag.FlagSet) consoleReport {
	return consoleReport{fs: fs,
		use:    fs.Bool("console", false, "print the report of the console (14 days), which starts at the change markers; without it, the full period of --since counts"),
		ignore: fs.String("ignore-markers", "", "the report of the console without these change markers: all, or marker IDs with commas between them; nothing is stored"),
		url:    fs.String("console-url", "", "with --console: the controller URL (default: JOBVM_CONSOLE_URL, or the Cloud Run service URL)")}
}

func (r consoleReport) on() bool { return *r.use || *r.ignore != "" }

// check refuses the flags that have no effect on the report of the console.
func (r consoleReport) check(c common) (err error) {
	r.fs.Visit(func(f *flag.Flag) {
		if f.Name == "since" || f.Name == "max" {
			err = fmt.Errorf("--%s is not for the report of the console, which has 14 days", f.Name)
		}
	})
	if err == nil && len(c.repos) > 1 {
		err = errors.New("the report of the console takes one --repo")
	}
	if err == nil && *r.ignore != "" && !consoleapi.ValidMarkerIDs(*r.ignore) {
		err = errors.New("--ignore-markers: want all, or marker IDs with commas between them (jobvm markers list)")
	}
	return err
}

// readConsoleReport reads a feature of the console for a report.
func readConsoleReport[T consoleapi.Result](ctx context.Context, c common, r consoleReport, s consoleapi.Spec) (v T, err error) {
	in := map[string][]string{"limit": {"200"}}
	if *r.ignore != "" {
		in["ignore_markers"] = []string{*r.ignore}
	}
	if len(c.repos) == 1 {
		in["repo"] = []string{c.repos[0]}
	}
	q, err := s.Parse(in)
	if err != nil {
		return v, err
	}
	a, err := optimizeTarget(ctx, c, *r.url)
	if err != nil {
		return v, err
	}
	env, err := a.feature(ctx, s, q, "cli")
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(env.Data, &v); err != nil {
		return v, fmt.Errorf("%s: bad answer data: %w", consoleAPIName, err)
	}
	return v, nil
}

// printMarkerUse prints which change markers a result uses. It is the first
// part of the output.
func printMarkerUse(out io.Writer, u consoleapi.MarkerUse) {
	if s := u.IgnoredText(); s != "" {
		fmt.Fprintln(out, s)
	}
	for _, m := range u.MarkersUsed {
		fmt.Fprintf(out, "Uses data since the marker of %s UTC: %s (%s, %s)\n", m.At.UTC().Format(markerTime), textcut.Printable(m.Text), textcut.Printable(m.Scope()), m.ID)
	}
}

// printQuality prints the failed reads of a report. The result is the exit
// code.
func printQuality(out io.Writer, r consoleapi.Read) int {
	for _, e := range r.Errors {
		fmt.Fprintf(out, "Error: %s. The output is not complete: a value that is not here is not known.\n", textcut.Printable(e))
	}
	if r.Part != "" {
		fmt.Fprintf(out, "Note: %s.\n", textcut.Printable(r.Part))
	}
	return min(1, len(r.Errors))
}
