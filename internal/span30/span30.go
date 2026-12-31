// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package span30 has the one rule that turns a measured sum into a value
// for 30 days (docs/optimize.md, "The scale to 30 days"). The optimizer,
// the right-sizing report, the cache report and "jobvm insights" use it,
// so the same change shows the same saving on each page and in each
// command.
//
// A caller makes a Window for a read. Window.Of gives the Span of all
// records of the read, and Window.Group the Span of one group, for example
// the jobs of one job key. A Span has the scale and the days of data. The
// caller
// adds only the records that Span.Has accepts: the sum and the scale then
// have the same time. The package does no I/O.
package span30

import (
	"fmt"
	"math"
	"slices"
	"time"
)

const (
	day = 24 * time.Hour
	// Month is the period of the scaled values.
	Month = 30 * day
	// Min is the shortest span of a group that started in the window: less
	// data counts as 3 days, so a value is at most 10 times the measured
	// value. A group that covers the full window has no minimum.
	Min = 3 * day
	// MinCut is the shortest span of a read that stopped at its limit in a
	// longer window. A part of a day is not a good daily value: a day has
	// busy and quiet hours.
	MinCut = day
	// MinGroup is the least number of records that tells that a group is
	// new. With fewer records, a group uses the span of the read: five
	// runs of a benchmark in one hour are not a rate for each day.
	MinGroup = 10
	// Week: with less data, a value has a note. The data has no full week.
	Week = 7 * day
)

// Window is the period of a read.
type Window struct {
	Since, Until time.Time
	// Cut is the time of the oldest record of a read that stopped at its
	// limit: the time before it is not in the data. Zero: the read has all
	// records.
	Cut time.Time
	// From is a start in the window: the data of a job counts only from a
	// change marker on (internal/markers). Zero: the full window counts.
	From time.Time
}

// Start is the window with the data from a time on. A time before the
// window changes nothing. The scale counts a short time after From as 3 days
// (Min): one busy hour after a change is not a rate.
func (w Window) Start(from time.Time) Window {
	if from.After(w.Since) {
		w.From = from
		if !w.Cut.After(from) {
			w.Cut = time.Time{} // all data that counts is there
		}
	}
	return w
}

// first is the time of the oldest record that counts; zero: each one.
func (w Window) first() time.Time {
	if w.From.After(w.Cut) {
		return w.From
	}
	return w.Cut
}

// Last is the window of the period before until.
func Last(until time.Time, period time.Duration) Window {
	return Window{Since: until.Add(-period), Until: until}
}

// Limit is the window after a read of n records with a limit of max. at
// gives the time of record i. A read of max records stopped at its limit.
func (w Window) Limit(n, max int, at func(i int) time.Time) Window {
	if n < max {
		return w
	}
	for i := range n {
		if t := at(i); !t.IsZero() && (w.Cut.IsZero() || t.Before(w.Cut)) {
			w.Cut = t
		}
	}
	return w
}

// Count is a number of records at one time.
type Count struct {
	At time.Time
	N  int64
}

// Span is the time of the data of one group of records.
type Span struct {
	from time.Time     // an older record does not count
	data time.Duration // the time with data; 0: no record
	div  time.Duration // the time that the scale uses
	cut  bool
	few  bool // less than MinGroup records: the days are of the read
}

// Times are the counts of records with these times.
func Times(ts []time.Time) []Count {
	cs := make([]Count, len(ts))
	for i, t := range ts {
		cs[i] = Count{t, 1}
	}
	return cs
}

// Group is the span of a group of the records of a read. all is the span
// of the read (Of). A group with less than MinGroup records uses all.
func (w Window) Group(all Span, cs []Count) Span {
	start := w.Since
	if !w.Cut.IsZero() && w.Cut.After(start) {
		start = w.Cut
	}
	if w.From.After(start) {
		start = w.From
	}
	var n int64
	for _, c := range cs {
		if c.At.IsZero() || c.N <= 0 || (!start.IsZero() && c.At.Before(start)) {
			continue
		}
		n += c.N
	}
	if n >= MinGroup {
		return w.Of(cs)
	}
	all.from, all.few = w.first(), true // each record of the group counts
	return all
}

// Of is the span of the records.
//
// The records cover the window when the time before the first one is less
// than 1/14 of the window (1 day of 14). Then the span is the window. Else
// the span starts at the first record. Some old records alone (at most 1
// of 10), with half of the time or more between them and the others, are
// not the start.
func (w Window) Of(cs []Count) Span {
	start := w.Since
	s := Span{cut: !w.Cut.IsZero()}
	if s.cut && w.Cut.After(start) {
		start = w.Cut
	}
	if w.From.After(start) {
		start = w.From
	}
	s.from = w.first()
	p := w.Until.Sub(start)
	asked := w.Until.Sub(w.Since)
	if asked <= 0 || p < 0 {
		return s
	}
	least := min(Min, p)
	if s.cut {
		least = max(least, min(MinCut, asked))
	}
	if !w.From.IsZero() {
		least = min(Min, asked)
	}
	s.div = max(p, least)
	in := make([]Count, 0, len(cs))
	var n int64
	for _, c := range cs {
		if c.At.IsZero() || c.N <= 0 || (!s.from.IsZero() && c.At.Before(start)) {
			continue
		}
		in = append(in, c)
		n += c.N
	}
	if n == 0 {
		return s
	}
	slices.SortFunc(in, func(a, b Count) int { return a.At.Compare(b.At) })
	first, head := 0, int64(0)
	for i := 1; i < len(in); i++ {
		head += in[i-1].N
		if 10*head > n {
			break
		}
		if gap := in[i].At.Sub(in[i-1].At); gap >= p/14 && 2*gap >= w.Until.Sub(in[0].At) {
			first, s.from = i, in[i].At
			break
		}
	}
	quiet := in[first].At.Sub(start)
	age := max(0, w.Until.Sub(in[first].At))
	if quiet < p/14 {
		s.data = max(p, 1)
		return s
	}
	s.data = max(age, 1)
	s.div = max(age, least)
	return s
}

// Has tells if a record of this time counts. A zero time counts.
func (s Span) Has(t time.Time) bool { return t.IsZero() || !t.Before(s.from) }

// Scale converts the sum of the records to 30 days. 0: an empty window.
func (s Span) Scale() float64 {
	if s.div <= 0 {
		return 0
	}
	return float64(Month) / float64(s.div)
}

// Days is the count of days with data, with one decimal; at least 0.1.
// 0: no record.
func (s Span) Days() float64 {
	if s.data <= 0 {
		return 0
	}
	return max(0.1, math.Round(s.data.Hours()/2.4)/10)
}

// Note is the sentence for a value from less than a week of data; "" for
// more data, or for no record.
func (s Span) Note() string { return s.note("This is an estimate") }

func (s Span) note(what string) string {
	if s.data <= 0 || s.data >= Week {
		return ""
	}
	text := " from less than 1 day of data"
	if d := s.Days(); d == 1 {
		text = " from only 1 day of data"
	} else if d > 1 {
		text = fmt.Sprintf(" from only %.1f days of data", d)
	}
	if s.div > s.data+time.Hour {
		text += " (it counts as " + daysOf(math.Round(s.div.Hours()/2.4)/10) + ")"
	}
	return what + text
}

// Few tells that the group has less than MinGroup records, so the scale
// uses the days of the install.
func (s Span) Few() bool { return s.few }

// Text is the source of the value (DaysText).
func (s Span) Text() string { return DaysText(s.Days(), s.few) }

// Range is the days of data of the values of a total.
type Range struct {
	min, max Span
	n, few   int
	read     Span // the span of the values with few records
}

// Add takes the span of one value.
func (r *Range) Add(s Span) {
	if s.data <= 0 {
		return
	}
	if r.min.data == 0 || s.data < r.min.data {
		r.min = s
	}
	r.max.data = max(r.max.data, s.data)
	r.n++
	if s.few {
		r.few++
		r.read = s
	}
}

// Days are the least and the most days of data. least is 0 when all
// values have the same days; most is 0 when there is no record.
func (r Range) Days() (least, most float64) {
	least, most = r.min.Days(), r.max.Days()
	if least == most {
		least = 0
	}
	return least, most
}

// Few is the count of values with few records (Span.Few).
func (r Range) Few() int { return r.few }

// Text is the source of the total: "from 2 to 14 days of data", with a
// part for the values that have few records.
func (r Range) Text() string {
	least, most := r.Days()
	text := daysRange(least, most)
	switch {
	case r.few == 0:
		return text
	case r.few == r.n:
		return DaysText(r.read.Days(), true)
	}
	return fmt.Sprintf("%s; %d of %d values come from only a few jobs", text, r.few, r.n)
}

// Note is the note of the value with the least data.
func (r Range) Note() string {
	if least, _ := r.Days(); least > 0 {
		return r.min.note("Part of this is an estimate")
	}
	return r.min.Note()
}

func daysOf(days float64) string {
	switch {
	case days < 1:
		return "less than 1 day"
	case days == 1:
		return "1 day"
	}
	return fmt.Sprintf("%g days", days)
}

// DaysText is the source of a value: "from 5.2 days of data". few: the
// value has few records, so the days are of the install and not of the
// job. "" for 0 days (no record, or a finding of an older version).
func DaysText(days float64, few bool) string {
	if few && days > 0 {
		return "only a few jobs in " + daysOf(days)
	}
	return daysRange(0, days)
}

// daysRange is the text of a total. least 0: all values have most days.
func daysRange(least, most float64) string {
	switch {
	case most <= 0:
		return ""
	case least <= 0:
		return "from " + daysOf(most) + " of data"
	case least < 1:
		return "from less than 1 day to " + daysOf(most) + " of data"
	}
	return fmt.Sprintf("from %g to %g days of data", least, most)
}
