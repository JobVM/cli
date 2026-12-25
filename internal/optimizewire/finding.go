// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package optimizewire holds the answer and request types of the
// optimizer tool API (docs/optimize.md, "Tool API"): the finding, the
// stored record with its status, the proposal, the result envelope, the
// tool error and the tool list.
//
// The controller serves the tool API at POST /console/api/optimize/v1/TOOL
// (internal/console). The jobvm CLI (jobvm optimize, jobvm mcp) is a
// client of that API. The rules engine and the findings store stay in
// internal/optimize, so that the jobvm CLI does not include them
// (the design notes).
package optimizewire

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/plural"
)

// The confidence levels.
const (
	High   = "high"
	Medium = "medium"
	Low    = "low"
)

// Scope is where a finding applies. An empty field is "all": an
// install-wide finding has no repository.
type Scope struct {
	Repo     string `json:"repo,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	Job      string `json:"job,omitempty"`
	// Key is the part inside the job: a cache key family or a step name.
	Key string `json:"key,omitempty"`
}

// String is "repo / workflow / job [key]".
func (s Scope) String() string {
	var parts []string
	for _, p := range []string{s.Repo, s.Workflow, s.Job} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	out := strings.Join(parts, " / ")
	if out == "" {
		out = "install"
	}
	if s.Key != "" {
		out += " [" + s.Key + "]"
	}
	return out
}

// Evidence is one measured number of a finding.
type Evidence struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit,omitempty"`
}

// Saving is the expected saving of the change for 30 days.
type Saving struct {
	Minutes30d float64 `json:"minutes_30d"` // job or wait minutes
	USD30d     float64 `json:"usd_30d"`     // list prices
	// CO2eG30d is the estimated location-based CO2e in g (rule
	// carbon_region only; internal/carbon).
	CO2eG30d float64 `json:"co2e_g_30d,omitempty"`
	Basis    string  `json:"basis"`
	// DataDays are the days of data that the numbers come from
	// (internal/span30). 0: not known (no number, or a finding of an
	// older version).
	DataDays float64 `json:"data_days,omitempty"`
	// FewRuns: the job has less than 10 runs in the data, so DataDays are
	// the days of the install and not of the job.
	FewRuns bool `json:"few_runs,omitempty"`
	// PartlyKnown: the basis is no_data, but the numbers have a part that
	// is known, so the saving is at least this value (AtLeast).
	PartlyKnown bool `json:"partly_known,omitempty"`
	// Method says how the numbers were computed, in one sentence.
	Method string `json:"method"`
}

// NotMeasured tells that the saving is not known: a text shows no number
// then, because 0.00 USD looks like a result.
func (s Saving) NotMeasured() bool {
	return s.Basis == "no_data" && s.CO2eG30d == 0 && !s.AtLeast()
}

// AtLeast tells that only a part of the saving is known. It reads the
// numbers, so it is also true for a finding of a version that did not
// have PartlyKnown.
func (s Saving) AtLeast() bool { return PartlyKnown(s.Basis, s.USD30d, s.Minutes30d) }

// PartlyKnown is the one rule for a saving with a known part: the basis
// is no_data, and a text shows the known USD (0.01 or more) or minutes
// (0.1 or more). The cache report (internal/cachehealth) uses it too.
func PartlyKnown(basis string, usd30d, minutes30d float64) bool {
	return basis == "no_data" && (usd30d >= minUSD || math.Round(100*minutes30d) >= 100*minMinutes)
}

// The least values that a text with "at least" shows.
const (
	minUSD     = 0.005
	minMinutes = 0.06
)

// Text is the saving in one line: "at least 12 minutes per 30 days",
// "0.14 USD and 214 minutes per 30 days" or "not measured".
func (s Saving) Text() string {
	if s.NotMeasured() {
		return "not measured"
	}
	return AmountText(s.USD30d, s.Minutes30d, s.CO2eG30d, s.AtLeast()) + " per 30 days"
}

// AmountText is a saving without the period. It names only the parts that
// have a value: a zero next to a value looks like a result. atLeast: a part
// of the saving is not known.
func AmountText(usd, minutes, co2eG float64, atLeast bool) string {
	var parts []string
	switch {
	case usd >= minUSD:
		parts = append(parts, fmt.Sprintf("%.2f USD", usd))
	case usd > 0 && !atLeast:
		parts = append(parts, "under 0.01 USD")
	}
	switch {
	case atLeast && minutes < 10:
		if minutes >= minMinutes {
			parts = append(parts, fmt.Sprintf("%.1f minutes", minutes))
		}
	case minutes >= 1:
		parts = append(parts, TimeText(minutes))
	case minutes > 0:
		parts = append(parts, "under 1 minute")
	}
	if co2eG > 0 {
		parts = append(parts, CO2Text(co2eG)+" CO2e")
	}
	switch {
	case len(parts) == 0:
		return "0.00 USD and 0 minutes"
	case atLeast:
		return "at least " + strings.Join(parts, " and ")
	}
	return strings.Join(parts, " and ")
}

// TimeText is a time of 1 minute or more: hours from 120 minutes.
func TimeText(minutes float64) string {
	switch {
	case minutes >= 597:
		return fmt.Sprintf("%.0f hours", minutes/60)
	case minutes >= 119.5:
		return strings.Replace(fmt.Sprintf("%.1f hours", minutes/60), ".0 ", " ", 1)
	}
	return plural.N(int(math.Round(minutes)), "minute", "minutes")
}

// CO2Text is an amount in g, or in kg from 1000 g.
func CO2Text(g float64) string {
	if g >= 999.5 {
		return fmt.Sprintf("%.1f kg", g/1000)
	}
	return fmt.Sprintf("%.0f g", g)
}

// OwnLimit tells that the jobs wait for a limit that their own workflow sets.
// The team chose it, so its time is not in a total of savings.
func (f Finding) OwnLimit() bool { return f.Change.Where == "strategy.max-parallel" }

// Change is the suggested change.
type Change struct {
	Kind string `json:"kind"`
	// Where is the place of the change: "runs-on", a step, a variable.
	Where string `json:"where,omitempty"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	Text  string `json:"text"`
}

// CommitRange is the commit range of a duration regression: Base is the
// last fast commit, Head the first slow one.
type CommitRange struct {
	Branch string `json:"branch,omitempty"`
	Base   string `json:"base"`
	Head   string `json:"head"`
}

// Finding is one result of a rule.
type Finding struct {
	ID         string       `json:"id"`
	Rule       string       `json:"rule"`
	Kind       string       `json:"kind"`
	Scope      Scope        `json:"scope"`
	Title      string       `json:"title"`
	Detail     string       `json:"detail"`
	Evidence   []Evidence   `json:"evidence"`
	Saving     Saving       `json:"saving"`
	Change     Change       `json:"change"`
	Confidence string       `json:"confidence"`
	Commits    *CommitRange `json:"commits,omitempty"`
	// Suspects are the causes that changed at the change point of a
	// regression (image, runner, ...), in a fixed order.
	Suspects []string `json:"suspects,omitempty"`
	// Metric is the outcome metric of the finding (job_s, ...).
	Metric string `json:"metric"`
}

// HistoryItem is one status change.
type HistoryItem struct {
	At     time.Time `json:"at"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	By     string    `json:"by"` // console, api, cli or rules
	Reason string    `json:"reason,omitempty"`
}

// Baseline is the "before" values of the outcome metric, taken when a
// person accepts or fixes a finding.
type Baseline struct {
	Metric string    `json:"metric"`
	At     time.Time `json:"at"`
	// Since is the start of the values. Zero: a release before the field.
	Since  time.Time `json:"since,omitzero"`
	Values []float64 `json:"values"`
}

// Outcome is the result of the outcome check.
type Outcome struct {
	Metric    string    `json:"metric"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
	BeforeP50 float64   `json:"before_p50"`
	AfterP50  float64   `json:"after_p50"`
	BeforeN   int       `json:"before_n"`
	AfterN    int       `json:"after_n"`
	// Low and High are the 90 % bootstrap interval of the change of the
	// median (after minus before). A negative change is better.
	Low     float64 `json:"low"`
	High    float64 `json:"high"`
	Verdict string  `json:"verdict"`
	// Why is the reason of the verdict not_measured, and the change of the
	// job time or of the failed jobs for another verdict.
	Why string `json:"why,omitempty"`
}

// Text is the outcome in one line, for the CLI and the console.
func (o Outcome) Text() string {
	if o.Metric == "none" {
		return fmt.Sprintf("%s: %s", o.Verdict, o.Why)
	}
	stat, of := "p50", "jobs"
	if MeanMetric(o.Metric) {
		stat = "mean"
	}
	if RunMetric(o.Metric) {
		of = "runs"
	}
	s := fmt.Sprintf("%s. %s %s %g before (%d %s), %g after (%d %s); 90 %% interval of the change %g to %g",
		o.Verdict, o.Metric, stat, o.BeforeP50, o.BeforeN, of, o.AfterP50, o.AfterN, of, o.Low, o.High)
	if o.Why != "" {
		s += "; " + o.Why
	}
	return s
}

// Record is one finding in the store with its state.
type Record struct {
	Finding
	Status    string    `json:"status"`
	Active    bool      `json:"active"` // in the result of the last rules run
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	// ChangedAt is the time of the accept or the fix: the change point
	// of the outcome check.
	ChangedAt time.Time `json:"changed_at,omitzero"`
	// DismissRank is the rank at the dismiss. The finding comes back
	// when its rank doubles.
	DismissRank float64       `json:"dismiss_rank,omitempty"`
	History     []HistoryItem `json:"history,omitempty"`
	Baseline    *Baseline     `json:"baseline,omitempty"`
	Outcome     *Outcome      `json:"outcome,omitempty"`
	Proposals   []string      `json:"proposals,omitempty"`
	// Examples are the IDs of some of the newest jobs with this finding, the
	// newest first, from the rules run that wrote the record. Not here: there
	// are none, or an older version wrote the record.
	Examples []string `json:"example_jobs,omitempty"`
	// Advice is only in an answer of the tool API: the store never has it.
	Advice *Advice `json:"advice,omitempty"`
}

// Advise sets the advice when the answer of an older controller has none.
func (r *Record) Advise() {
	if r.Advice == nil {
		r.Advice = AdviceOf(r.Finding)
	}
}
