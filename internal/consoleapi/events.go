// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"github.com/jobvm/cli/internal/cachehealth"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/jobend"
	"github.com/jobvm/cli/internal/rightsize"
)

var repoParam = Param{Name: "repo", Type: String, Description: "owner/name, or a part of it"}

// TimelineSpec is the page Start times and failures.
var TimelineSpec = Spec{Name: "timeline", Scope: ScopeRead, Out: Timeline{},
	Description: "The time of each start phase (p50, p95) and the failure classes, for the full install.",
	Params:      []Param{{Name: "since", Type: String, Enum: PeriodNames(EventPeriods), Description: "default 24h; covers is the length of shorter data"}}}

// Timeline is the result of the feature timeline. "jobvm timeline --json"
// has the same report.
type Timeline struct {
	Read
	Hours int `json:"hours"` // of Since
	EventPeriod
	// NoTimelines and NoFailures: the read failed, so the numbers of the
	// phases or of the failures are not known.
	NoTimelines bool          `json:"no_timelines,omitempty"`
	NoFailures  bool          `json:"no_failures,omitempty"`
	Report      jobend.Report `json:"report"`
}

// EventPeriod is the period of numbers that come from the events.
type EventPeriod struct {
	Since string `json:"since"` // 6h, 7d
	// Covers is there when JobVM does not have all events of Since: all
	// numbers are for this shorter period, for example "10 h 12 min". The
	// field part has the reason.
	Covers string `json:"covers,omitempty"`
	// Periods are the values of since with complete numbers. A long period
	// that nobody read before is in the list too.
	Periods []string `json:"periods"`
}

// SizesSpec is the page VM sizes.
var SizesSpec = Spec{Name: "sizes", Scope: ScopeRead, Out: Sizes{},
	Description: "The measured CPU and memory use of the jobs in 14 days, and a smaller or larger VM for each, the largest saving first.",
	Params:      []Param{repoParam, {Name: "limit", Type: Integer, Min: 1, Max: 200, Default: "50", Description: "at most this number of rows"}, ignoreMarkers}}

// Sizes is the result of the feature sizes. The sums of the report are of
// the full install, also with a filter.
type Sizes struct {
	Read
	MarkerUse
	Days      int              `json:"days"`
	PriceDate string           `json:"price_date,omitempty"`
	Total     int              `json:"total"` // the rows that match, before limit
	Report    rightsize.Report `json:"report"`
}

// CacheSpec is the page Cache.
var CacheSpec = Spec{Name: "cache", Scope: ScopeRead, Out: Cache{},
	Description: "The hit rate, the restore time and the problems with fixes of the caches of 14 days.",
	Params:      []Param{repoParam, {Name: "limit", Type: Integer, Min: 1, Max: 200, Default: "50", Description: "at most this number of rows of each list"}, ignoreMarkers}}

// Cache is the result of the feature cache. The sums of the report are of
// the full install, also with a filter.
type Cache struct {
	Read
	MarkerUse
	Days          int                `json:"days"`
	NoTimes       bool               `json:"no_job_times,omitempty"` // the cost of a miss is not known
	TotalGroups   int                `json:"total_groups"`           // that match, before limit
	TotalFindings int                `json:"total_findings"`
	Report        cachehealth.Report `json:"report"`
}

// EventsSpec is the page Event log.
var EventsSpec = Spec{Name: "events", Scope: ScopeRead, Out: Events{},
	Description: "What JobVM decided: the number of events for each name and reason in a period, by default 24 hours, and with event the last events of one name, by default of 7 days.",
	Params: []Param{
		{Name: "event", Type: String, Max: 60, Description: "one event name, for example launch.fail or vm.preempted (a spot VM)"},
		repoParam,
		{Name: "since", Type: String, Enum: PeriodNames(EventPeriods), Description: "the period of the counts; with event, of the last events (the counts are then of 24 hours)"},
		{Name: "limit", Type: Integer, Min: 1, Max: 200, Default: "50", Description: "at most this number of the last events"},
	}}

// Events is the result of the feature events.
type Events struct {
	Read
	Event string `json:"event,omitempty"`
	// EventPeriod is the period of the counts. With event, Since is the period
	// of Last, and the counts are of 24 hours.
	EventPeriod
	Counts []events.Count `json:"counts"` // of the full install
	// NoCounts and NoLast: the read failed.
	NoCounts bool       `json:"no_counts,omitempty"`
	NoLast   bool       `json:"no_last,omitempty"`
	Last     []EventRow `json:"last,omitempty"` // the newest first; only with event
}

// EventRow is one event.
type EventRow struct {
	Time    string `json:"time"` // UTC
	Event   string `json:"event"`
	Reason  string `json:"reason,omitempty"`
	JobID   string `json:"job_id,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Where   string `json:"where,omitempty"` // the VM and the zone
	Trace   string `json:"trace_id,omitempty"`
	Details string `json:"details,omitempty"` // at most 300 bytes
}

// Day is one UTC day of the overview. A value that is not here is not known.
type Day struct {
	Day      string `json:"day"`
	Complete bool   `json:"complete"`
	Jobs     *int   `json:"jobs,omitempty"`
	Passed   *int   `json:"passed,omitempty"`
	Failed   *int   `json:"failed,omitempty"`
	// Started is the number of the jobs with a known start time. The quantiles
	// are of these jobs. TimeJobs are the jobs that it is a part of: Jobs without
	// those that were canceled in the queue.
	TimeJobs   *int     `json:"time_jobs,omitempty"`
	Started    *int     `json:"started,omitempty"`
	StartP50MS *int64   `json:"start_p50_ms,omitempty"`
	StartP95MS *int64   `json:"start_p95_ms,omitempty"`
	CostUSD    *float64 `json:"cost_usd,omitempty"` // an estimate
}
