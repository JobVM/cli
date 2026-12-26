// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import "time"

// The limits of a change of the run time. A smaller change, or a change with
// fewer jobs, is noise.
const (
	RunChangeMinJobs    = 10 // passed jobs of one job name, in each period
	RunChangeMinPercent = 10
	RunChangeMinSeconds = 10
	// RunChangeMaxRows limits the rows of one answer.
	RunChangeMaxRows = 50
)

// RunChange is a workflow whose run time changed. The seconds are the medians
// of the passed jobs of one job name, Job: the job of the workflow whose
// change adds the most time. A new job or fewer jobs of another name are thus
// no change.
type RunChange struct {
	Repo          string  `json:"repo"`
	Workflow      string  `json:"workflow"`
	Job           string  `json:"job"`
	BeforeSeconds float64 `json:"before_seconds"`
	NowSeconds    float64 `json:"now_seconds"`
	ChangeSeconds float64 `json:"change_seconds"` // more than 0: slower
	ChangePercent float64 `json:"change_percent"`
	JobsBefore    int     `json:"jobs_before"` // the jobs of Job that count
	JobsNow       int     `json:"jobs_now"`
	// MoreJobs is the number of the other job names of the workflow that
	// changed.
	MoreJobs int `json:"more_jobs,omitempty"`
	// Changed are the values and the change markers that changed at the same
	// time, for Job. They are no proof of the cause. ChangedNote tells that
	// nothing changed, or that a part is not known.
	Changed     []RunChangeFact `json:"changed_at_same_time,omitempty"`
	ChangedNote string          `json:"changed_note,omitempty"`
}

// RunChangeFact is a value that changed, or a change marker (Marker has its ID).
type RunChangeFact struct {
	What   string    `json:"what"`
	Before string    `json:"before,omitempty"`
	Now    string    `json:"now,omitempty"`
	At     time.Time `json:"at,omitzero"` // of the marker
	Marker string    `json:"marker,omitempty"`
}

// Text is the fact in one line.
func (f RunChangeFact) Text() string {
	if f.Marker != "" {
		return "Change marker of " + f.At.UTC().Format("2006-01-02 15:04") + " UTC: " + f.What
	}
	return f.What + ": " + f.Before + ", now " + f.Now
}

// RunChanges is the answer to "which workflow became slower": the full UTC
// days From to To against the days before them.
type RunChanges struct {
	MarkerUse
	From       string `json:"from"`
	To         string `json:"to"`
	BeforeFrom string `json:"before_from"`
	BeforeTo   string `json:"before_to"`
	// Workflows are the changed ones, the largest slowdown first and the
	// largest speedup last.
	Workflows []RunChange `json:"workflows"`
	Left      int         `json:"workflows_left,omitempty"` // changed, but not in the list
	Same      int         `json:"workflows_same"`           // compared, with no change
	TooFew    int         `json:"workflows_too_few"`        // too few jobs in one of the periods
	// ByMarker are the workflows with enough jobs, but not after their change
	// marker.
	ByMarker int `json:"workflows_after_marker,omitempty"`
	// Missing tells why there is no comparison, and how much data is missing.
	Missing string `json:"missing,omitempty"`
	// NeedDays and HaveDays are the full days of data.
	NeedDays int `json:"need_days,omitempty"`
	HaveDays int `json:"have_days,omitempty"`
	// Rule is the rule of the comparison in words, for a reader of the JSON.
	Rule string `json:"rule"`
}

// RunChangeRule is RunChanges.Rule. An agent reads here how to use the
// parameter ignore_markers: the list of the tools does not have it.
const RunChangeRule = "The medians of the passed jobs with the same job name. A change shows with 10 jobs or more in each period, 10 % or more, 10 seconds or more, and when it is larger than the normal spread of these jobs. Jobs before a change marker with \"measure from here\" do not count; the parameter ignore_markers (all, or marker IDs) counts them for one call. changed_at_same_time has the values that changed between the two periods: this is no proof of the cause."
