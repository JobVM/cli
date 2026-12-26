// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"cmp"
	"fmt"
	"strings"
)

// KnownJobs tells for how many jobs of a day or a period a time is known.
type KnownJobs struct {
	Name string // "this period", or the day
	N    int    // the jobs with a known time
	Jobs int
}

// maxKnown limits the names in the text.
const maxKnown = 5

// NotAllJobs is the note below a table of times when a time does not come from
// (almost) all jobs. what is the name of the time: "start time". "": each time
// comes from at least 95 % of its jobs.
func NotAllJobs(what string, xs []KnownJobs) string {
	var few []string
	for _, x := range xs {
		if x.N > 0 && 100*x.N < 95*x.Jobs {
			few = append(few, fmt.Sprintf("%s: %d of %d jobs", x.Name, x.N, x.Jobs))
		}
	}
	if len(few) == 0 {
		return ""
	}
	if n := len(few); n > maxKnown {
		few = append(few[:maxKnown], fmt.Sprintf("and %d more", n-maxKnown))
	}
	return "The " + what + " is not known for all jobs. It comes from a part of them: " + strings.Join(few, ", ") + "."
}

// NotAllJobs is the note of the start times of the days.
func (o Overview) NotAllJobs() string {
	var xs []KnownJobs
	for _, d := range o.Days {
		if of := cmp.Or(d.TimeJobs, d.Jobs); d.Started != nil && of != nil { // an older controller has only Jobs
			xs = append(xs, KnownJobs{d.Day, *d.Started, *of})
		}
	}
	return NotAllJobs("start time", newestFirst(xs))
}

// timeJobs is TimeJobs. An older controller does not send it.
func (s TrendStat) timeJobs() int { return cmp.Or(s.TimeJobs, s.Jobs) }

// NotAllJobs are the notes of the start times and the run times.
func (r TrendReport) NotAllJobs() []string {
	var out []string
	for _, k := range []struct {
		what string
		n    func(TrendStat) int
	}{{"start time", func(s TrendStat) int { return s.Started }}, {"run time", func(s TrendStat) int { return s.Ran }}} {
		var xs []KnownJobs
		for _, d := range r.Daily {
			xs = append(xs, KnownJobs{d.Day, k.n(d.TrendStat), d.timeJobs()})
		}
		xs = append([]KnownJobs{{"this period", k.n(r.Now), r.Now.timeJobs()}, {"the period before", k.n(r.Before), r.Before.timeJobs()}}, newestFirst(xs)...)
		if t := NotAllJobs(k.what, xs); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func newestFirst(xs []KnownJobs) []KnownJobs {
	out := make([]KnownJobs, 0, len(xs))
	for i := len(xs) - 1; i >= 0; i-- {
		out = append(out, xs[i])
	}
	return out
}

// NextPart tells how to get the rest of the list. "": this is the last part.
func (r Jobs) NextPart() string { return nextPart(len(r.Jobs), r.Offset, r.Total, "jobs") }

// NextPart tells how to get the rest of the list. "": this is the last part.
func (a Audit) NextPart() string { return nextPart(len(a.Rows), a.Offset, a.Total, "rows") }

// NextPart tells how to get the rest of the list. "": this is the last part.
func (l Markers) NextPart() string { return nextPart(len(l.Markers), l.Offset, l.Total, "markers") }

// NextPart tells how to get the rest of the list. "": this is the last part.
func (r Fleet) NextPart() string { return nextPart(len(r.VMs), r.Offset, r.VMsTotal, "VMs") }

func nextPart(n, offset, total int, what string) string {
	if last := offset + n; n > 0 && last < total {
		return fmt.Sprintf("%d of %d %s. The next ones: --offset %d.", n, total, what, last)
	}
	return ""
}
