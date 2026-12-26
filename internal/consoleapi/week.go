// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// WeekSpec is the page Weekly report.
var WeekSpec = Spec{Name: "week", Scope: ScopeRead, Out: Week{},
	Description: "The last 7 complete days (UTC) against the 7 days before: the jobs, the failed jobs, the cost (an estimate), the largest savings, and the state of the weekly message."}

// Week is the report of 7 complete UTC days, compared with the 7 days
// before.
type Week struct {
	Read
	Install string  `json:"install"`
	From    string  `json:"from"` // the first day (2006-01-02)
	To      string  `json:"to"`   // the last day
	Jobs    Measure `json:"jobs"`
	Failed  Measure `json:"failed"`
	// FailedPercent are the failed jobs of 100 jobs. Nil: no job.
	FailedPercent *float64 `json:"failed_percent,omitempty"`
	CostUSD       Measure  `json:"cost_usd"`
	// Savings are the open findings with the largest savings.
	Savings      []WeekSaving `json:"savings"`
	SavingsError string       `json:"savings_error,omitempty"`
	Days         []WeekDay    `json:"days"`
	Notes        []string     `json:"notes,omitempty"`
	// Delivery is the state of the message to the webhook. Nil: not read.
	Delivery *Delivery `json:"delivery,omitempty"`
}

// Measure is one number of the week and of the week before. Nil: not
// known. It is never 0 for "not known".
type Measure struct {
	Value  *float64 `json:"value"`
	Before *float64 `json:"before"`
	// Change is the change in percent. Nil: not known, or the value before
	// is too small for a percent.
	Change *float64 `json:"change_percent"`
	// Why tells why Value or Before is not known.
	Why string `json:"why,omitempty"`
	// Same compares only the days that both weeks have, when Before is nil
	// because older days are missing.
	Same *SameDays `json:"same_days,omitempty"`
}

// SameDays are the last Days days of the week against the same days of the
// week before.
type SameDays struct {
	Days   int      `json:"days"`
	Value  float64  `json:"value"`
	Before float64  `json:"before"`
	Change *float64 `json:"change_percent"` // as Measure.Change
}

// WeekDay is one day of the week.
type WeekDay struct {
	Day     string   `json:"day"`
	Jobs    *int     `json:"jobs"`
	Failed  *int     `json:"failed"`
	CostUSD *float64 `json:"cost_usd"`
}

// JobsText, FailedText and CostText are the cells of a table.
func (d WeekDay) JobsText() string { return countText(d.Jobs) }

// FailedText is the count of the failed jobs.
func (d WeekDay) FailedText() string { return countText(d.Failed) }

// CostText is the cost of the day.
func (d WeekDay) CostText() string { return Measure{Value: d.CostUSD}.USD() }

func countText(n *int) string {
	if n == nil {
		return "not known"
	}
	return strconv.Itoa(*n)
}

// WeekSaving is one change with its saving for 30 days.
type WeekSaving struct {
	Rule     string  `json:"rule"` // the rule of the optimizer
	Title    string  `json:"title"`
	Text     string  `json:"text"` // the saving in words
	USD      float64 `json:"usd_30d"`
	Minutes  float64 `json:"minutes_30d"`
	Findings int     `json:"findings"`
	ID       string  `json:"id"` // the finding with the largest saving
}

// Delivery is the state of the weekly message.
type Delivery struct {
	On bool `json:"on"`
	// Week is the first day after the reported week of the last try.
	Week   string    `json:"week,omitempty"`
	Result string    `json:"result,omitempty"` // sent, or an error code
	At     time.Time `json:"at,omitzero"`
	Error  string    `json:"error,omitempty"` // the state was not readable
}

// Text is the value, for example "412".
func (m Measure) Text() string {
	return m.text(func(v float64) string { return fmt.Sprintf("%.0f", v) })
}

// USD is the value as a cost.
func (m Measure) USD() string { return m.text(usd) }

func (m Measure) text(f func(float64) string) string {
	if m.Value == nil {
		return "not known"
	}
	return f(*m.Value)
}

// ChangeText compares the value with the week before.
func (m Measure) ChangeText() string { return m.changeText(Measure{Value: m.Before}.Text()) }

// ChangeUSD is ChangeText of a cost.
func (m Measure) ChangeUSD() string { return m.changeText(Measure{Value: m.Before}.USD()) }

func (m Measure) changeText(before string) string {
	switch {
	case m.Value == nil:
		return m.Why
	case m.Before == nil && m.Same != nil:
		s := m.Same
		x := Measure{Value: &s.Value, Before: &s.Before, Change: s.Change}
		if s.Days == 1 {
			return "the last day: " + x.Text() + ", " + x.ChangeText()
		}
		return fmt.Sprintf("the last %d days of both weeks: %s, %s", s.Days, x.Text(), x.ChangeText())
	case m.Before == nil:
		return "no comparison: " + m.Why
	case *m.Value == *m.Before:
		return "the same as in the week before"
	case m.Change == nil:
		return before + " in the week before"
	case percent(*m.Change) == "0%":
		return "almost the same as the week before: " + before
	case *m.Change > 0:
		return "up " + percent(*m.Change) + " from " + before + " the week before"
	}
	return "down " + percent(*m.Change) + " from " + before + " the week before"
}

// FailedText is the share of the failed jobs, or "".
func (w Week) FailedText() string {
	if w.FailedPercent == nil {
		return ""
	}
	return percent(*w.FailedPercent) + " of the jobs"
}

// Lines is the report as text: the CLI and the message to the webhook.
func (w Week) Lines() []string {
	one := func(name, v, extra string) string {
		s := name + ": " + v
		if extra != "" {
			s += " (" + extra + ")"
		}
		return s
	}
	failed := w.FailedText()
	if c := w.Failed.ChangeText(); w.Failed.Value != nil && failed != "" {
		failed += "; " + c
	} else {
		failed = c
	}
	out := []string{
		fmt.Sprintf("JobVM weekly report, %s to %s (UTC), install %s", w.From, w.To, w.Install),
		one("Jobs", w.Jobs.Text(), w.Jobs.ChangeText()),
		one("Failed jobs", w.Failed.Text(), failed),
		one("Cost (estimate)", w.CostUSD.USD(), w.CostUSD.ChangeUSD()),
	}
	switch {
	case w.SavingsError != "":
		out = append(out, "Largest savings: not known ("+w.SavingsError+")")
	case len(w.Savings) == 0:
		out = append(out, "Largest savings: no open finding with a saving")
	default:
		out = append(out, "Largest savings in 30 days:")
		for i, s := range w.Savings {
			l := fmt.Sprintf("  %d. %s: %s", i+1, s.Title, s.Text)
			if s.Findings > 1 {
				l += fmt.Sprintf(" (%d findings)", s.Findings)
			}
			out = append(out, l)
		}
	}
	for _, n := range w.Notes {
		out = append(out, "Note: "+n)
	}
	return out
}

// Text is Lines with line ends.
func (w Week) Text() string { return strings.Join(w.Lines(), "\n") + "\n" }

// percent is a value with at most one digit after the point.
func percent(v float64) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", math.Abs(v)), ".0") + "%"
}

func usd(v float64) string {
	if v > 0 && v < 0.01 {
		return "under 0.01 USD"
	}
	return fmt.Sprintf("%.2f USD", v)
}
