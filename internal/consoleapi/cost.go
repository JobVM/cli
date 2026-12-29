// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"fmt"
	"time"

	"github.com/jobvm/cli/internal/spend"
)

// The groups of a cost report.
const (
	CostByRepo     = "repo"
	CostByWorkflow = "workflow"
	CostByMachine  = "machine"
	CostBySpot     = "spot"
	CostByDay      = "day"
)

// CostGroups are the groups, in the order of the page.
var CostGroups = []string{CostByRepo, CostByWorkflow, CostByMachine, CostBySpot, CostByDay}

// CostSum is the sum of some VMs in one period.
type CostSum struct {
	USD float64 `json:"usd"` // list price estimate of the VMs and their boot disks
	// Jobs is the count of the VMs that ran a job. IdleVMs ran none: a
	// pre-start VM, or the other VM of a hedge pair.
	Jobs    int     `json:"jobs"`
	IdleVMs int     `json:"idle_vms"`
	VMHours float64 `json:"vm_hours"`
}

// CostGroup is one row of a cost report.
type CostGroup struct {
	// Key is the text of the group. The other fields name it for a filter.
	Key      string `json:"key"`
	Repo     string `json:"repo,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	Machine  string `json:"machine,omitempty"`
	CostSum
	// Before is the period before. It is absent when its data is not complete:
	// that is not 0.
	Before    *CostSum `json:"before,omitempty"`
	ChangeUSD *float64 `json:"change_usd,omitempty"`
	// Why names the largest factor of the change: the count of the VMs, their
	// time, or their price per hour.
	Why string `json:"why,omitempty"`
}

// CostDay is one UTC day.
type CostDay struct {
	Day string `json:"day"` // YYYY-MM-DD
	CostSum
	// Open: the day is not complete. NoData: the data does not cover the day,
	// so its 0 is not "no cost".
	Open   bool `json:"open,omitempty"`
	NoData bool `json:"no_data,omitempty"`
}

// PeriodRead tells which data a report has.
type PeriodRead struct {
	// Read has Part when the data does not cover the period; the sums are then
	// too low.
	Read
	// From and To are the first and the last full UTC day of the period
	// (YYYY-MM-DD). The day of the read is not in the sums.
	From string `json:"from"`
	To   string `json:"to"`
	Days int    `json:"days"`
	// Since is the period that the caller asked for: 7d. Covers is there when
	// JobVM does not have all of it: all numbers are then for the last Days
	// full days, for example "9 days", and CoversWhy is the reason.
	Since     string `json:"since"`
	Covers    string `json:"covers,omitempty"`
	CoversWhy string `json:"covers_why,omitempty"`
	// Periods are the values of since with complete numbers.
	Periods []string `json:"periods"`
	// DataFrom is the start of the data.
	DataFrom time.Time `json:"data_from,omitzero"`
	// More: the controller still reads older days.
	More bool `json:"more,omitempty"`
}

// DatabaseUse is the use of the console database in the UTC day of the read.
type DatabaseUse struct {
	Backend   string `json:"backend"`
	Day       string `json:"day"`
	Writes    int64  `json:"writes"`
	Reads     int64  `json:"reads"`
	MaxWrites int64  `json:"max_writes"` // the daily limits
	MaxReads  int64  `json:"max_reads"`
	// Refused is the number of jobs of this day that the guard of public
	// repositories refused, with no VM. They are not in the lists.
	Refused int64 `json:"refused_jobs,omitempty"`
	// USD is the list price of the writes and reads. MaxUSD30 is their largest
	// cost in 30 days with these limits. Absent: the price is not known.
	USD      *float64 `json:"usd,omitempty"`
	MaxUSD30 *float64 `json:"max_usd_30_days,omitempty"`
	// DataFrom is the time from which the data has all jobs. Absent: no such
	// time yet.
	DataFrom time.Time `json:"data_from,omitzero"`
	// Note tells why the pages do not use the database now. "": they use it.
	Note string `json:"note,omitempty"`
}

// CostReport is the answer to "what do my jobs cost, and why did it change".
type CostReport struct {
	PeriodRead
	By   string `json:"by"`
	Repo string `json:"repo,omitempty"`
	// Total has the change to the period before.
	Total CostGroup `json:"total"`
	// BeforeFrom is the source of Total.Before: "lines" (the cost lines, as
	// the rows) or "ledger" (the day sums of the spend ledger, when the lines
	// of the period before are gone; Total.ChangeUSD then compares two sums of
	// the ledger). "": there is no such sum.
	BeforeFrom string `json:"before_from,omitempty"`
	// NoComparison tells why Total has no change. Nil: it has one, or there is
	// no cost line.
	NoComparison *NoComparison `json:"no_comparison,omitempty"`
	Today        CostSum       `json:"today"`  // not complete
	Causes       []CostGroup   `json:"causes"` // the workflows with the largest change
	Groups       []CostGroup   `json:"groups"` // empty with by=day: see Daily
	// GroupsTotal is the count of the groups. The API gives the first 500.
	GroupsTotal int       `json:"groups_total"`
	Daily       []CostDay `json:"daily"` // the oldest first, with today
	// Spend is the state of the limits, the caps and the budget stop (jobvm
	// spend status). Nil: not known, see Errors.
	Spend *spend.Status `json:"spend,omitempty"`
	// Database is the own cost of the console database. It is not in the sums.
	// Nil: there is no such database.
	Database      *DatabaseUse `json:"console_database,omitempty"`
	InEstimate    []string     `json:"in_estimate"`
	NotInEstimate []string     `json:"not_in_estimate"`
}

// NoComparison tells which data a comparison needs: the days of the period and
// the same number of days before them.
type NoComparison struct {
	NeedDays int `json:"need_days"`
	HaveDays int `json:"have_days"` // full UTC days with complete data
	// Since is the longest shorter period that has a comparison, for example
	// 7d. "": there is none.
	Since string `json:"compare_with_since,omitempty"`
}

// Text is the reason in words.
func (n NoComparison) Text() string {
	return fmt.Sprintf("There is no comparison with the days before. It needs %d days of data, and JobVM has %d.", n.NeedDays, n.HaveDays)
}

// TrendStat has the numbers of one day or one period.
type TrendStat struct {
	// Jobs are the jobs that ended, as in the list of the jobs of the day. It has
	// the jobs that were canceled before their start, but no skipped job.
	Jobs int `json:"jobs"`
	// VMJobs: JobVM has no complete summary of the jobs of the day, or of a day of the
	// period. Jobs then counts the jobs with a VM, on the day when the VM ended,
	// and Failed counts the failures on the day of their event.
	VMJobs bool `json:"vm_jobs,omitempty"`
	// TimeJobs are the jobs that Started and Ran are a part of: also those with no
	// VM, and without the canary jobs and the jobs that were canceled in the queue. For a
	// day with only cost lines, it is Jobs.
	TimeJobs int `json:"time_jobs,omitempty"`
	// Started and Ran count the jobs with a known start time and run time. The
	// quantiles are rounded to about 3 %. With a count of 0 they are not known.
	Started         int     `json:"started"`
	StartP50Seconds float64 `json:"start_p50_seconds"`
	StartP95Seconds float64 `json:"start_p95_seconds"`
	Ran             int     `json:"ran"`
	RunP50Seconds   float64 `json:"run_p50_seconds"`
	RunP95Seconds   float64 `json:"run_p95_seconds"`
	// Failed are the jobs of Jobs that failed, without the cancelled ones. Infra
	// is the part of them that failed because of the infrastructure or the size of
	// the VM.
	Failed      int     `json:"failed"`
	Infra       int     `json:"infra_failed"`
	FailedPct   float64 `json:"failed_percent"`
	SpotVMs     int     `json:"spot_vms"`
	Preempted   int     `json:"preempted"`
	PreemptPct  float64 `json:"preempted_percent"`      // of the spot VMs
	NoJobs      bool    `json:"no_jobs,omitempty"`      // the data does not cover the count of the jobs
	NoFailures  bool    `json:"no_failures,omitempty"`  // the data does not cover the failures
	NoPreempted bool    `json:"no_preempted,omitempty"` // the data does not cover the preemptions
}

// TrendDay is one UTC day.
type TrendDay struct {
	Day  string `json:"day"`
	Open bool   `json:"open,omitempty"`
	TrendStat
}

// TrendReport is the answer to "did my jobs get slower or less stable".
type TrendReport struct {
	PeriodRead
	Now    TrendStat  `json:"now"`
	Before TrendStat  `json:"before"` // the period before; its No fields tell what is not known
	Daily  []TrendDay `json:"daily"`  // the oldest first, with today
	// TwoCounts: some days of the two periods have VMJobs and some do not, so a
	// comparison of their failed jobs can be wrong.
	TwoCounts bool `json:"two_counts,omitempty"`
	// Changes are the workflows that became slower or faster.
	Changes *RunChanges `json:"run_time_changes,omitempty"`
}
