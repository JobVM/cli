// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package span30

import (
	"math"
	"strings"
	"testing"
	"time"
)

var until = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

// ages are the times of n records that end now, the first one from days ago.
func ages(from, to float64, n int) []time.Time {
	var out []time.Time
	for i := range n {
		out = append(out, until.Add(-time.Duration((from-(from-to)*float64(i)/float64(n))*24*float64(time.Hour))))
	}
	return out
}

func TestSpan(t *testing.T) {
	for _, c := range []struct {
		name        string
		period, cut float64 // days; cut 0: the read has all records
		times       []time.Time
		scale, days float64
		note        string
	}{
		{"full window", 14, 0, ages(14, 0, 100), 30.0 / 14, 14, ""},
		{"no record", 14, 0, nil, 30.0 / 14, 0, ""},
		{"quiet first day", 14, 0, ages(13.1, 0, 100), 30.0 / 14, 14, ""},
		{"5 days", 14, 0, ages(5, 0, 100), 6, 5, "only 5.0 days of data, so"},
		{"2 days", 14, 0, ages(2, 0, 100), 10, 2, "only 2.0 days of data (the scale counts it as 3 days)"},
		{"1 hour", 14, 0, ages(1.0/24, 0, 100), 10, 0.1, "less than 1 day of data (the scale counts it as 3 days)"},
		{"full window of 1 day", 1, 0, ages(1, 0, 40), 30, 1, "only 1 day of data, so"},
		{"full window of 2 days", 2, 0, ages(2, 0, 40), 15, 2, "only 2.0 days of data, so"},
		{"new in a window of 1 day", 1, 0, ages(0.2, 0, 40), 30, 0.2, "(the scale counts it as 1 day)"},
		{"limit after 2 days", 14, 2, ages(2, 0, 100), 15, 2, "only a part of the period. This value comes from only 2.0 days of data, so"},
		{"limit after 1 hour", 14, 1.0 / 24, ages(1.0/24, 0, 100), 30, 0.1, "counts it as 1 day)"},
		{"limit in a window of 1 day", 1, 0.98, ages(0.98, 0, 40), 30, 1, "only 1 day of data, so"},
		{"records from before the cut", 14, 5, ages(14, 0, 100), 6, 5, "only 5.0 days"},
		{"new in a cut read", 14, 5, ages(1, 0, 40), 10, 1, "counts it as 3 days)"},
		{"one old record", 14, 0, append(ages(13.9, 13, 1), ages(2, 0, 80)...), 10, 2, "only 2.0 days"},
		{"stopped 10 days ago", 14, 0, ages(14, 10, 160), 30.0 / 14, 14, ""},
		{"a paused week", 14, 0, ages(14, 7, 280), 30.0 / 14, 14, ""},
		{"two old records of 4", 14, 0, append(ages(13.9, 13, 2), ages(2, 0, 2)...), 30.0 / 14, 14, ""},
		{"one record", 14, 0, ages(2, 0, 1), 10, 2, "only 2.0 days"},
		{"empty window", 0, 0, ages(1, 0, 3), 0, 0, ""},
	} {
		w := Last(until, time.Duration(c.period*24*float64(time.Hour)))
		if c.cut > 0 {
			w.Cut = until.Add(-time.Duration(c.cut * 24 * float64(time.Hour)))
		}
		s := w.Of(Times(append(c.times, time.Time{})))
		if math.Abs(s.Scale()-c.scale) > 1e-6 || s.Days() != c.days {
			t.Errorf("%s: scale %v days %v, want %v %v", c.name, s.Scale(), s.Days(), c.scale, c.days)
		}
		if n := s.Note(); (c.note == "") != (n == "") || !strings.Contains(n, c.note) {
			t.Errorf("%s: note %q, want %q", c.name, n, c.note)
		}
	}
}

// TestHas: the records that the span does not count are not in the sum.
func TestHas(t *testing.T) {
	old := until.Add(-13 * day)
	s := Last(until, 14*day).Of(Times(append(ages(2, 0, 80), old)))
	if s.Has(old) || !s.Has(until.Add(-2*day)) || !s.Has(until) || !s.Has(time.Time{}) {
		t.Error("only the old record does not count")
	}
}

// TestShortGap: a gap of less than 1/14 of the window does not drop a
// record, also when all records are new.
func TestShortGap(t *testing.T) {
	first := until.Add(-2 * time.Hour)
	if s := Last(until, 14*day).Of(Times(append(ages(0.01, 0, 40), first))); !s.Has(first) {
		t.Error("the first record of a new job does not count")
	}
}

// TestGroup: a group with few records uses the span of the read.
func TestGroup(t *testing.T) {
	w := Last(until, 14*day)
	all := w.Of(Times(ages(14, 0, 500)))
	for n, want := range map[int]float64{MinGroup - 1: 30.0 / 14, MinGroup: 10} {
		ts := ages(1, 0, n)
		if s := w.Group(all, Times(ts)); math.Abs(s.Scale()-want) > 1e-9 || !s.Has(ts[0]) {
			t.Errorf("%d records: scale %v, want %v", n, s.Scale(), want)
		}
	}
}

func TestLimit(t *testing.T) {
	ts := ages(3, 0, 10)
	at := func(i int) time.Time { return ts[i] }
	if w := Last(until, 14*day).Limit(10, 11, at); !w.Cut.IsZero() {
		t.Error("a read below its limit has no cut")
	}
	if w := Last(until, 14*day).Limit(10, 10, at); !w.Cut.Equal(ts[0]) {
		t.Errorf("cut %v, want %v", w.Cut, ts[0])
	}
}

func TestDaysText(t *testing.T) {
	for _, c := range []struct {
		days float64
		few  bool
		want string
	}{
		{0, false, ""}, {0, true, ""}, {5.2, false, "from 5.2 days of data"}, {1, false, "from 1 day of data"}, {0.4, false, "from less than 1 day of data"},
		{14, true, "few runs: scaled with the 14 days of the install"},
		{1.1, true, "few runs: scaled with the 1.1 days of the install"}, {1, true, "few runs: scaled with 1 day of the install"},
		{0.4, true, "few runs: scaled with less than 1 day of the install"},
	} {
		if got := DaysText(c.days, c.few); got != c.want {
			t.Errorf("%v %v: %q, want %q", c.days, c.few, got, c.want)
		}
	}
}

func TestRange(t *testing.T) {
	w := Last(until, 14*day)
	all := w.Of(Times(ages(14, 0, 100)))
	two, few := w.Group(all, Times(ages(2, 0, 100))), w.Group(all, Times(ages(1, 0, 5)))
	hour := w.Group(all, Times(ages(0.04, 0, 100)))
	for _, c := range []struct {
		spans       []Span
		least, most float64
		text, note  string
	}{
		{nil, 0, 0, "", ""},
		{[]Span{w.Of(nil), all}, 0, 14, "from 14 days of data", ""},
		{[]Span{all, two}, 2, 14, "from 2 to 14 days of data", "A part of this value comes from only 2.0 days"},
		{[]Span{all, hour}, 0.1, 14, "from less than 1 day to 14 days of data", "A part of this value comes from less than 1 day of data"},
		{[]Span{w.Group(all, Times(ages(1, 0, 100)))}, 0, 1, "from 1 day of data", "This value comes from only 1 day of data"},
		{[]Span{few, few}, 0, 14, "few runs: scaled with the 14 days of the install", ""},
		{[]Span{few, all, two}, 2, 14, "from 2 to 14 days of data; for 1 of 3 values, few runs: scaled with the 14 days of the install", "A part of this value comes from only 2.0 days"},
	} {
		var r Range
		for _, s := range c.spans {
			r.Add(s)
		}
		if a, b := r.Days(); a != c.least || b != c.most || r.Text() != c.text || !strings.HasPrefix(r.Note(), c.note) || (c.note == "") != (r.Note() == "") {
			t.Errorf("%v to %v, %q, note %q; want %v to %v, %q, %q", a, b, r.Text(), r.Note(), c.least, c.most, c.text, c.note)
		}
	}
}
