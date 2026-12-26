// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"fmt"
	"slices"
	"time"
)

// Period is a time before now, in hours. All pages, features, commands and
// tools use the names of Periods.
type Period int

// Hours24 is the default period of the jobs.
const Hours24 Period = 24

// Yesterday is the last full UTC day. It is shorter than all other periods, and
// "jobvm jobs --since" has the same word.
const Yesterday Period = -Hours24

// Periods are the periods that a page can offer. A page offers only those
// that its data covers.
var Periods = []Period{1, 6, Hours24, 7 * Hours24, 14 * Hours24, 30 * Hours24, 90 * Hours24}

var (
	// JobPeriods are the periods of the feature jobs.
	JobPeriods = Periods
	// EventPeriods are those of the features timeline and events: by default,
	// the cloud keeps the log lines for 30 days.
	EventPeriods = Periods[:6]
	// CostPeriods are those of the feature cost. It has one number for each
	// full day, so it has no hours.
	CostPeriods = append([]Period{Yesterday}, Periods[3:]...)
	// AuditPeriods are those of the feature audit.
	AuditPeriods = Periods[2:5]
	// TrendPeriods are those of the feature trends: days, and the events of 30
	// days.
	TrendPeriods = Periods[3:6]
)

// Name is the value in an address and of --since: 6h, 7d.
func (p Period) Name() string {
	if p == Yesterday {
		return "yesterday"
	}
	if p > Hours24 && p%Hours24 == 0 {
		return fmt.Sprintf("%dd", int(p/Hours24))
	}
	return fmt.Sprintf("%dh", int(p))
}

// Text is the period in words: "24 hours", "7 days".
func (p Period) Text() string {
	switch {
	case p == Yesterday:
		return "day"
	case p == 1:
		return "1 hour"
	case p > Hours24 && p%Hours24 == 0:
		return fmt.Sprintf("%d days", int(p/Hours24))
	}
	return fmt.Sprintf("%d hours", int(p))
}

func (p Period) Duration() time.Duration { return time.Duration(max(p, -p)) * time.Hour }

// Days is the period in days, at least 1.
func (p Period) Days() int { return max(1, int((max(p, -p)+Hours24-1)/Hours24)) }

// PeriodOf reads since (a name), or else days (the older parameter). The
// value is one of list, or def.
func PeriodOf(list []Period, since string, days int, def Period) Period {
	for _, p := range list {
		if since == p.Name() || since == "" && days > 0 && p == Period(days)*Hours24 {
			return p
		}
	}
	return def
}

// Covered are the periods of list that the data covers. most is the longest
// time with complete numbers; 0: not known, so all.
func Covered(list []Period, most time.Duration) []Period {
	n := slices.IndexFunc(list, func(p Period) bool { return most > 0 && p.Duration() > most })
	if n < 0 {
		return list
	}
	return list[:n]
}

// MaxDays is the longest DayRange.
const MaxDays = 90

// DayRange reads the parameters from and to: full UTC days, both included. to
// is the start of the last day. false: a value is missing or not valid.
func DayRange(from, to string) (a, b time.Time, ok bool) {
	a, err := time.Parse(time.DateOnly, from)
	b, err2 := time.Parse(time.DateOnly, to)
	return a, b, err == nil && err2 == nil && !b.Before(a) && b.Sub(a) < MaxDays*24*time.Hour
}

// PeriodNames are the names of list, for a parameter.
func PeriodNames(list []Period) []string {
	out := []string{}
	for _, p := range list {
		out = append(out, p.Name())
	}
	return slices.Clip(out)
}
