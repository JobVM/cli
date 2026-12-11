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
// (docs/design/cli-split-2026-11.md).
package optimizewire

import (
	"strings"
	"time"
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
	// Method says how the numbers were computed, in one sentence.
	Method string `json:"method"`
}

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
	Values []float64 `json:"values"`
}

// Outcome is the result of the outcome check.
type Outcome struct {
	Metric    string    `json:"metric"`
	CheckedAt time.Time `json:"checked_at"`
	BeforeP50 float64   `json:"before_p50"`
	AfterP50  float64   `json:"after_p50"`
	BeforeN   int       `json:"before_n"`
	AfterN    int       `json:"after_n"`
	// Low and High are the 90 % bootstrap interval of the change of the
	// median (after minus before). A negative change is better.
	Low     float64 `json:"low"`
	High    float64 `json:"high"`
	Verdict string  `json:"verdict"`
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
}
