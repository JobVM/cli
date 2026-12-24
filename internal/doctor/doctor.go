// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package doctor runs provider checks and the provider-neutral GitHub
// checks, and prints the results in a short, phone-friendly form.
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/quantile"
	"github.com/jobvm/cli/internal/reqwork"
	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/provider"
)

// Report is one check with its result.
type Report struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	provider.Result
	Duration time.Duration `json:"-"`
}

// Run runs the checks in parallel (at most par at a time) and returns the
// results in the order of the checks. A check that panics or runs longer
// than timeout gets FAIL.
func Run(ctx context.Context, checks []provider.Check, par int, timeout time.Duration) []Report {
	if par < 1 {
		par = 1
	}
	out := make([]Report, len(checks))
	ctx, step := progress.Begin(ctx, "runs the checks", len(checks))
	sem := make(chan struct{}, par)
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = runOne(ctx, c, timeout)
			step.Add(1)
		}()
	}
	wg.Wait()
	return out
}

func runOne(ctx context.Context, c provider.Check, timeout time.Duration) (r Report) {
	r = Report{ID: c.ID, Title: c.Title}
	start := time.Now()
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan provider.Result, 1)
	go func() {
		var res provider.Result
		if err := reqwork.Catch("the check "+c.ID, func() error { res = c.Run(cctx); return nil }); err != nil {
			res = provider.Result{Status: provider.Fail, Reason: err.Error()}
		}
		done <- res
	}()
	select {
	case res := <-done:
		r.Result = res
	case <-cctx.Done():
		r.Result = provider.Result{Status: provider.Fail, Reason: "timeout after " + timeout.String()}
	}
	r.Duration = time.Since(start)
	return r
}

// Counts returns the number of results per status.
func Counts(rs []Report) map[provider.Status]int {
	m := map[provider.Status]int{}
	for _, r := range rs {
		m[r.Status]++
	}
	return m
}

// maxTextDetails is the number of detail lines of one check in the text
// output without -v; FAIL lines and read errors are always there. A phone shows about 45 characters in a row.
const maxTextDetails = 8

// WriteText prints the reports: FAIL first, then WARN, SKIP and PASS, each
// in the order of the checks. Fix lines follow WARN, FAIL and SKIP
// results: a SKIP fix tells how to run the check. Without verbose, a WARN
// or a FAIL has at most maxTextDetails details (textDetails), and a
// line tells how many are hidden. A PASS or a SKIP
// has only its read errors. verbose prints each detail, also of PASS
// results. The JSON output does not change with these rules.
func WriteText(w io.Writer, header string, rs []Report, verbose bool) {
	if header != "" {
		fmt.Fprintln(w, header)
	}
	sorted := slices.Clone(rs)
	slices.SortStableFunc(sorted, func(a, b Report) int { return rank(b.Status) - rank(a.Status) })
	for _, r := range sorted {
		reason := r.Reason
		if !verbose && r.Brief != "" {
			reason = r.Brief
		}
		fmt.Fprintf(w, "%s %s: %s\n", r.Status, r.ID, reason)
		bad := r.Status == provider.Warn || r.Status == provider.Fail
		lines, note := r.Details, ""
		switch {
		case verbose:
		case bad:
			lines, note = textDetails(r.Result)
		default:
			lines = readErrorLines(r.Result)
		}
		for _, d := range lines {
			fmt.Fprintf(w, "  - %s\n", d)
		}
		if note != "" {
			fmt.Fprintf(w, "  (%s: add -v)\n", note)
		}
		if (bad || r.Status == provider.Skip) && r.Fix != "" {
			fmt.Fprintf(w, "  fix: %s\n", r.Fix)
		}
	}
	c := Counts(rs)
	fmt.Fprintf(w, "%d pass, %d warn, %d fail, %d skip\n", c[provider.Pass], c[provider.Warn], c[provider.Fail], c[provider.Skip])
}

// readErrorLines returns the details that tell about a failed read.
func readErrorLines(r provider.Result) (out []string) {
	for _, d := range r.Details {
		if slices.Contains(r.ReadErrors, d) {
			out = append(out, d)
		}
	}
	return out
}

// textDetails returns the details for the short text output. First come
// the FAIL lines and the read errors (all of them), then the lines that the
// fix names, then the others. The lines that say ok, PASS or INFO are
// hidden, and so is each line after maxTextDetails. note tells what is
// hidden, or is empty.
func textDetails(r provider.Result) (lines []string, note string) {
	details := r.Details
	var named, rest []string
	for _, d := range details {
		switch {
		case hasPrefix(d, "FAIL "), slices.Contains(r.ReadErrors, d):
			lines = append(lines, d)
		case hasPrefix(d, "ok ", "PASS ", "INFO "):
		case fixNamesLine(r.Fix, d):
			named = append(named, d)
		default:
			rest = append(rest, d)
		}
	}
	for _, d := range append(named, rest...) {
		if len(lines) >= maxTextDetails {
			break
		}
		lines = append(lines, d)
	}
	n := len(details) - len(lines)
	if n == 0 {
		return lines, ""
	}
	note = fmt.Sprintf("%d more lines", n)
	if n == 1 {
		note = "1 more line"
	}
	asks := func(ds []string) (n int) {
		for _, d := range ds {
			if hasPrefix(d, askPrefix) {
				n++
			}
		}
		return n
	}
	if m := asks(details) - asks(lines); m > 0 {
		note += fmt.Sprintf(`, %d of them "ask for" lines with their commands`, m)
	}
	return lines, note
}

// askPrefix is the start of a detail line with the command of a quota
// request.
const askPrefix = "ask for "

func hasPrefix(s string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}

// fixNamesLine tells if the fix sends the user to the detail line d: the
// "ask for" lines, the QUOTA_EXCEEDED lines, or a "request ID:" line.
func fixNamesLine(fix, d string) bool {
	switch {
	case strings.HasPrefix(d, askPrefix):
		return strings.Contains(fix, `"ask for" line`)
	case strings.Contains(d, "x QUOTA_EXCEEDED "):
		return strings.Contains(fix, "QUOTA_EXCEEDED lines")
	}
	id, _, ok := strings.Cut(strings.TrimPrefix(d, "request "), ":")
	return ok && strings.HasPrefix(d, "request ") && slices.Contains(strings.FieldsFunc(fix, func(r rune) bool { return strings.ContainsRune(" ,;()", r) }), id)
}

// WriteJSON prints the reports as one JSON document.
func WriteJSON(w io.Writer, install *provider.Install, rs []Report) error {
	doc := struct {
		Provider string   `json:"provider"`
		Name     string   `json:"name"`
		URL      string   `json:"controller_url,omitempty"`
		Checks   []Report `json:"checks"`
	}{Checks: rs}
	if install != nil {
		doc.Provider, doc.Name, doc.URL = install.Provider, install.Name, install.ControllerURL
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

// Percentile returns the p-th percentile (0..100) of the values with the
// nearest-rank method (quantile.Of). It returns 0 for no values.
func Percentile(vals []time.Duration, p float64) time.Duration {
	return quantile.Of(vals, p/100)
}

// Short formats a duration for a phone: 45s, 290s, 12m, 3h, 2d.
func Short(d time.Duration) string {
	switch {
	case d < 5*time.Minute:
		return fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// Trunc puts the white space of s in one space each and cuts s to n
// runes. It adds "..." when it cuts (textcut.Runes).
func Trunc(s string, n int) string {
	return textcut.Runes(strings.Join(strings.Fields(s), " "), n, "...")
}
