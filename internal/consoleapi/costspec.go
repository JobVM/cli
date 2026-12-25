// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

// The features cost and trends: the parameters, and the rows of the parity
// table are in parity.go. cost.go has the results.

// CostMaxGroups is the largest number of groups in one answer.
const CostMaxGroups = 500

// daysParam is the older form of since.
var daysParam = Param{Name: "days", Type: String, Enum: []string{"7", "14", "30"}, Description: "the older form of since"}

// CostSpec is the cost of a period.
var CostSpec = Spec{Name: "cost", Scope: ScopeRead, Out: CostReport{},
	Description: "What the jobs cost in the last full UTC days (an estimate from list prices), why it changed against the period before, and how near a spend limit or the budget stop is.",
	Params: []Param{
		{Name: "since", Type: String, Enum: PeriodNames(CostPeriods), Description: "the period in full UTC days, default 7d; covers is the length of shorter data"},
		daysParam,
		{Name: "by", Type: String, Enum: CostGroups, Default: CostByRepo, Description: "the groups; the rows of by=day are in daily"},
		{Name: "repo", Type: String, Description: "only this repository, owner/name"},
		{Name: "limit", Type: Integer, Min: 1, Max: CostMaxGroups, Default: "50", Description: "at most this number of groups, the largest cost first"},
	}}

// TrendsSpec is the speed and the failures of a period.
var TrendsSpec = Spec{Name: "trends", Scope: ScopeRead, Out: TrendReport{},
	Description: "If the jobs got slower or less stable: the start time, the run time, the failed jobs and the preemptions of each day, and of the period before.",
	Params: []Param{
		{Name: "since", Type: String, Enum: PeriodNames(TrendPeriods), Description: "the period in full UTC days, default 7d; covers is the length of shorter data"},
		daysParam,
	}}
