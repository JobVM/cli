// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The short form of a result, for a person with a phone: the headline, what
// it means for the jobs, and one row for each problem (provider.Result).
// The console, the text output and the JSON output all get it from here.

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jobvm/cli/internal/quotaname"
	"github.com/jobvm/cli/provider"
)

// Complete fills in the short fields that a check did not set. A second call
// changes nothing.
func Complete(r *Report) {
	if r.Headline == "" && (r.Status != provider.Pass || utf8.RuneCountInString(r.Reason) > provider.MaxHeadline) {
		r.Headline = r.Reason
	}
	r.Headline = headline(quotaname.Text(r.Headline))
	if r.Status != provider.Warn && r.Status != provider.Fail {
		return
	}
	if r.Impact == "" {
		r.Impact = impactOf(r.ID, r.Status)
	}
	if len(r.Items) == 0 {
		r.Items = markedItems(r.Details)
	}
}

// headline shortens a text to one line of at most provider.MaxHeadline
// characters. It cuts after a complete part when it can.
func headline(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= provider.MaxHeadline {
		return s
	}
	const least = 24 // a shorter part tells too little
	for _, sep := range []string{"; ", " (", ": ", ", "} {
		if h, _, ok := strings.Cut(s, sep); ok && strings.Count(h, `"`)%2 == 0 { // not inside of quotes
			if n := utf8.RuneCountInString(h); n >= least && n <= provider.MaxHeadline {
				return h
			}
		}
	}
	h := string([]rune(s)[:provider.MaxHeadline-3])
	if i := strings.LastIndexByte(h, ' '); i >= least {
		h = h[:i]
	}
	return strings.TrimRight(h, " ,;:(") + "..."
}

// markedItems makes a row of each detail line that starts with FAIL or
// WARN, the FAIL lines first.
func markedItems(details []string) []provider.Item {
	var fails, warns []string
	for _, d := range details {
		if t, ok := strings.CutPrefix(d, "FAIL "); ok {
			fails = append(fails, t)
		} else if t, ok := strings.CutPrefix(d, "WARN "); ok {
			warns = append(warns, t)
		}
	}
	return append(FactItems(provider.High, fails...), FactItems(provider.Medium, warns...)...)
}

// FactItems makes one row of each fact "NAME: PROBLEM".
func FactItems(sev provider.Severity, facts ...string) []provider.Item {
	var out []provider.Item
	for _, f := range facts {
		out = append(out, FactItem(sev, f))
	}
	return out
}

// FactItem makes a row of the fact "NAME: PROBLEM". A fact with no short
// name is the problem only.
func FactItem(sev provider.Severity, fact string) provider.Item {
	fact = quotaname.Text(strings.TrimSpace(fact))
	if n, p, ok := strings.Cut(fact, ": "); ok && utf8.RuneCountInString(n) <= 60 {
		return provider.Item{Name: n, Problem: p, Severity: sev}
	}
	return provider.Item{Name: headline(fact), Problem: restOf(fact), Severity: sev}
}

// restOf is the fact again when its headline does not have all of it.
func restOf(fact string) string {
	if headline(fact) == fact {
		return ""
	}
	return fact
}

// SeverityOf is the severity of a problem that made a check WARN or FAIL.
func SeverityOf(st provider.Status) provider.Severity {
	switch st {
	case provider.Fail:
		return provider.High
	case provider.Warn:
		return provider.Medium
	}
	return provider.Low
}

// AddStep adds a step that is not in the list yet.
func AddStep(steps []string, s string) []string {
	if s == "" || slices.Contains(steps, s) {
		return steps
	}
	return append(steps, s)
}

// StepsOf returns what to do, one action in each step: Steps, or the parts
// of Fix.
func StepsOf(r provider.Result) []string {
	if len(r.Steps) > 0 {
		out := make([]string, len(r.Steps))
		for i, s := range r.Steps {
			out[i] = upper(s)
		}
		return out
	}
	return splitFix(r.Fix)
}

// ProblemLines are the short lines of a check for a text output: what it
// means for the jobs, the rows, and the steps.
func ProblemLines(r provider.Result) (out []string) {
	if r.Impact != "" {
		out = append(out, "For your jobs: "+r.Impact)
	}
	for _, l := range itemLines(r) {
		out = append(out, "- "+l)
	}
	steps := StepsOf(r)
	for i, s := range steps {
		if len(steps) == 1 {
			out = append(out, "What to do: "+s)
		} else {
			out = append(out, fmt.Sprintf("%d. %s", i+1, s))
		}
	}
	return out
}

// splitFix cuts a fix text at "; " and after a sentence, but not in
// quotes, in parentheses or in a gcloud command with quotes.
func splitFix(s string) (out []string) {
	depth, start := 0, 0
	quote := byte(0)
	add := func(t string) {
		t = strings.TrimSpace(t)
		for _, w := range []string{"then ", "and "} {
			t = strings.TrimPrefix(t, w)
		}
		if t != "" {
			out = append(out, upper(t))
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '`':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth = max(0, depth-1)
		case depth == 0 && c == ';' && i+1 < len(s) && s[i+1] == ' ':
			add(s[start:i])
			start = i + 1
		case depth == 0 && c == '.' && i+2 < len(s) && s[i+1] == ' ' && s[i+2] >= 'A' && s[i+2] <= 'Z':
			add(s[start : i+1])
			start = i + 1
		}
	}
	add(s[start:])
	return out
}

// upper makes the first letter of a sentence large. A command keeps its
// form: `gcloud ...`, `runner_scope = ...`.
func upper(s string) string {
	word, _, _ := strings.Cut(s, " ")
	for _, r := range word {
		if !unicode.IsLower(r) {
			return s
		}
	}
	switch word {
	case "gcloud", "jobvm", "terraform", "tofu", "gh", "export", "systemctl", "incus", "aws":
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
