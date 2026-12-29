// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"cmp"
	"fmt"
	"strings"
	"time"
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

// NotAllJobs are the notes of the numbers of the jobs, the start times and the
// run times.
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
	var days []string
	for _, d := range r.Daily {
		if d.VMJobs && !d.Open {
			days = append(days, d.Day)
		}
	}
	const only = " There, JobVM counts only the jobs with a VM, so the list of the jobs can have more."
	switch n := len(days); {
	case r.AllVMJobs():
		out = append(out, "JobVM has no complete summary of the jobs of these days. It counts only the jobs with a VM, so the list of the jobs can have more.")
	case n > 0:
		out = append(out, fmt.Sprintf("JobVM has no complete summary of the jobs of %s (%s).", map[bool]string{true: "one day", false: fmt.Sprint(n, " days")}[n == 1], dayRanges(days))+only)
		if r.Before.VMJobs && !r.Before.NoJobs {
			out = append(out, "The same is true for days of the period before.")
		}
	case r.Before.VMJobs && !r.Before.NoJobs:
		out = append(out, "JobVM has no complete summary of the jobs of some days of the period before."+only)
	}
	if r.TwoCounts && !r.Before.NoJobs {
		out = append(out, "JobVM did not count the jobs of all days in the same way, so do not compare the failed jobs of the two periods.")
	}
	return out
}

// AllVMJobs tells that each day with data counts only the jobs with a VM, for
// example with no console database. One note then tells it, and no day has a mark.
func (r TrendReport) AllVMJobs() bool {
	all := false
	for _, d := range r.Daily {
		if !d.VMJobs && !d.NoJobs {
			return false
		}
		all = all || d.VMJobs
	}
	return all && !r.TwoCounts
}

// dayRanges are the names of days in their order: "2026-12-18, 2026-12-20 to
// 2026-12-22". Days that follow each other are one part.
func dayRanges(days []string) string {
	var out []string
	left := 0
	for i := 0; i < len(days); {
		k := i + 1
		for ; k < len(days) && nextDay(days[k-1]) == days[k]; k++ {
		}
		switch {
		case len(out) == maxKnown:
			left += k - i
		case k-i == 1:
			out = append(out, days[i])
		default:
			out = append(out, days[i]+" to "+days[k-1])
		}
		i = k
	}
	if left > 0 {
		out = append(out, fmt.Sprintf("and %d more", left))
	}
	return strings.Join(out, ", ")
}

func nextDay(day string) string {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, 1).Format(time.DateOnly)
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
