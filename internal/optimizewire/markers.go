// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import (
	"fmt"
	"math"
	"time"
)

// MarkerNote tells what a change of a finding did with its change marker
// (docs/optimize.md, "Change markers").
type MarkerNote struct {
	ID string `json:"id,omitempty"`
	// Measure: VM sizes, Cache and the rules use only the jobs after it.
	Measure bool `json:"measure"`
	// Waiting: the marker has no effect before the change is there.
	Waiting bool   `json:"waiting,omitempty"`
	Text    string `json:"text"` // for a person, with the way to remove it
}

// StatusResult is the answer of a status change: the finding, and its marker.
type StatusResult struct {
	Record
	Marker *MarkerNote `json:"marker,omitempty"`
}

// MarkerComparison compares the jobs of the scope of a change marker before
// and after it, for the same time on each side.
type MarkerComparison struct {
	At time.Time `json:"at"` // the time of the marker
	// Days are the full days (24 hours) on each side. 0: Hours has the time,
	// and it is not a full day.
	Days  int     `json:"days"`
	Hours float64 `json:"hours,omitempty"`
	// JobsBefore and JobsAfter are all jobs of the two sides. A job that ran
	// at the time of the marker is on no side.
	JobsBefore int `json:"jobs_before"`
	JobsAfter  int `json:"jobs_after"`
	// MinJobs is the number of values that a side needs for a result.
	MinJobs int                `json:"min_jobs"`
	Rows    []MarkerCompareRow `json:"rows"`
	Until   time.Time          `json:"until"` // the end of the data
}

// MarkerCompareRow is one value of the comparison. BeforeN and AfterN are the
// jobs (or cache lookups) that have the value; with 0, the value is not known.
type MarkerCompareRow struct {
	Name    string  `json:"name"`
	Unit    string  `json:"unit"` // s, pct or usd
	Before  float64 `json:"before"`
	After   float64 `json:"after"`
	BeforeN int     `json:"before_n"`
	AfterN  int     `json:"after_n"`
	// Verdict is the result of the outcome check: verified (better),
	// regressed (worse), no_effect or not_enough_data. "": no check.
	Verdict string `json:"verdict,omitempty"`
}

// VerdictText is the verdict in words for a person.
func (r MarkerCompareRow) VerdictText() string {
	switch r.Verdict {
	case "verified":
		return "better"
	case "regressed":
		return "worse"
	case "no_effect":
		return "no clear change"
	case "not_enough_data":
		return "not enough data yet"
	}
	return ""
}

// Period is the time of each side in words.
func (c *MarkerComparison) Period() string {
	switch {
	case c.Days == 1:
		return "1 full day (24 hours) before the marker with 1 full day after it"
	case c.Days > 1:
		return fmt.Sprintf("%d full days (24 hours each) before the marker with %d full days after it", c.Days, c.Days)
	}
	return fmt.Sprintf("%.1f hours before the marker with %.1f hours after it: not a full day yet", c.Hours, c.Hours)
}

// FewJobs tells which side has too few jobs. "": none.
func (c *MarkerComparison) FewJobs() string {
	switch b, a := c.JobsBefore < c.MinJobs, c.JobsAfter < c.MinJobs; {
	case b && a:
		return fmt.Sprintf("Not enough data yet: %d and %d jobs. Each side needs %d.", c.JobsBefore, c.JobsAfter, c.MinJobs)
	case b:
		return fmt.Sprintf("Not enough data: %d jobs before the marker. Each side needs %d.", c.JobsBefore, c.MinJobs)
	case a:
		return fmt.Sprintf("Not enough data yet: %d jobs after the marker. Each side needs %d.", c.JobsAfter, c.MinJobs)
	}
	return ""
}

// Texts are the two values for a person.
func (r MarkerCompareRow) Texts() (before, after string) {
	f := func(v float64, n int) string {
		switch {
		case n == 0:
			return "not known"
		case r.Unit == "pct":
			return fmt.Sprintf("%.1f %%", v)
		case r.Unit == "usd":
			return fmt.Sprintf("%.4f USD", v)
		}
		return secondsText(v)
	}
	return f(r.Before, r.BeforeN), f(r.After, r.AfterN)
}

// secondsText is a time for a person: "22.5 s", "4 min 40 s", "1 h 5 min".
func secondsText(v float64) string {
	if v < 59.95 {
		return fmt.Sprintf("%.1f s", v)
	}
	if s := int(math.Round(v)); s < 3600 {
		return fmt.Sprintf("%d min %d s", s/60, s%60)
	}
	m := int(math.Round(v / 60))
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// ResultText is the result for a person: the verdict, the difference, or both.
// "": a value is not known.
func (r MarkerCompareRow) ResultText() string {
	verdict := r.VerdictText()
	if r.BeforeN == 0 || r.AfterN == 0 || r.Verdict == "no_effect" || r.Verdict == "not_enough_data" {
		return verdict
	}
	b, a := r.Texts()
	diff, d := "no difference", math.Abs(r.After-r.Before)
	if b != a {
		up := r.After > r.Before
		word := func(more, less string) string {
			if up {
				return more
			}
			return less
		}
		switch r.Unit {
		case "pct":
			diff = fmt.Sprintf("%.1f points %s", d, word("higher", "lower"))
		case "usd":
			diff = fmt.Sprintf("%.4f USD %s", d, word("more", "less"))
		default:
			diff = secondsText(d) + " " + word("longer", "shorter")
		}
	}
	if verdict != "" {
		return verdict + ", " + diff
	}
	return diff
}
