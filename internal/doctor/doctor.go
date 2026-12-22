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
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/quantile"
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
	sem := make(chan struct{}, par)
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = runOne(ctx, c, timeout)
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
		defer func() {
			if p := recover(); p != nil {
				done <- provider.Result{Status: provider.Fail, Reason: fmt.Sprintf("check crashed: %v", p)}
			}
		}()
		done <- c.Run(cctx)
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

// WriteText prints the reports. Each line is short. Fix lines follow
// WARN, FAIL and SKIP results: a SKIP fix tells how to run the check.
// verbose prints the details of PASS results too.
func WriteText(w io.Writer, header string, rs []Report, verbose bool) {
	if header != "" {
		fmt.Fprintln(w, header)
	}
	for _, r := range rs {
		fmt.Fprintf(w, "%s %s: %s\n", r.Status, r.ID, r.Reason)
		bad := r.Status == provider.Warn || r.Status == provider.Fail
		if bad || verbose {
			for _, d := range r.Details {
				fmt.Fprintf(w, "  - %s\n", d)
			}
		}
		if (bad || r.Status == provider.Skip) && r.Fix != "" {
			fmt.Fprintf(w, "  fix: %s\n", r.Fix)
		}
	}
	c := Counts(rs)
	fmt.Fprintf(w, "%d pass, %d warn, %d fail, %d skip\n", c[provider.Pass], c[provider.Warn], c[provider.Fail], c[provider.Skip])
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
