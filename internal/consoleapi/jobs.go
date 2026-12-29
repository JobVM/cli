// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"regexp"
	"time"
)

var jobIDRE = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

// JobViews are the values of the parameter view of the feature jobs.
var JobViews = []string{"waiting", "running", "failed", "slow", "all"}

// JobCauses are the values of the parameter cause (jobend.Cause), and
// "unknown" for a failed job with no known cause.
var JobCauses = []string{"infrastructure", "vm_size", "job", "unknown"}

// JobSorts are the values of the parameter sort.
var JobSorts = []string{"time", "cost", "run"}

var (
	jobClassRE = regexp.MustCompile(`^[a-z_]{1,40}$`)
	errorSigRE = regexp.MustCompile(`^[0-9a-f]{16}$`)
	dayRE      = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

// CanaryParam is the parameter canary of the lists of jobs and repositories.
var CanaryParam = Param{Name: "canary", Type: String, Enum: []string{"hide", "show"}, Default: "hide",
	Description: "show: also the canary jobs that JobVM starts to test the install; a failed one is always there"}

// JobsSpec is the list of the jobs.
var JobsSpec = Spec{Name: "jobs", Scope: ScopeRead, Out: Jobs{},
	Description: "The jobs that wait, run, failed or were slow, the newest first, with the reason.",
	Params: []Param{
		{Name: "view", Type: String, Enum: JobViews, Default: "all", Description: "only these jobs; slow: over 2 times the median of the 20 passed runs before it"},
		{Name: "repo", Type: String, Description: "owner/name, or a part of it"},
		{Name: "workflow", Type: String, Description: "the workflow name, or a part of it"},
		{Name: "branch", Type: String, Description: "the branch of the run, or a part of it"},
		{Name: "q", Type: String, Description: "the job name, or a part of it"},
		{Name: "cause", Type: String, Enum: JobCauses, Description: "only failed jobs with this cause; vm_size: the memory or the disk of the VM was full; job: a step failed, or a limit in the job"},
		{Name: "class", Type: String, Pattern: jobClassRE, Description: "only jobs with this failure class, for example oom_kill"},
		{Name: "error", Type: String, Pattern: errorSigRE, Description: "only failed jobs with this error signature (error_sig of another job)"},
		{Name: "sort", Type: String, Enum: JobSorts, Default: "time", Description: "the order: the newest, the highest cost or the longest run time first"},
		{Name: "since", Type: String, Enum: PeriodNames(JobPeriods), Description: "the period of the ended jobs; default 24h; all jobs that wait or run now are always there"},
		{Name: "days", Type: Integer, Min: 1, Max: 90, Description: "the older form of since: 1, 7, 14, 30 or 90"},
		{Name: "from", Type: String, Pattern: dayRE, Description: "with to, in place of since: the first full UTC day of the ended jobs, for example 2026-01-05; no skipped job"},
		{Name: "to", Type: String, Pattern: dayRE, Description: "the last day, included"},
		CanaryParam,
		{Name: "limit", Type: Integer, Min: 1, Max: 200, Default: "50", Description: "at most this number of jobs"},
		{Name: "offset", Type: Integer, Min: 0, Max: 5000, Default: "0", Description: "leave out this number of jobs first"},
	}}

// Hold tells that an operator paused or drains the install: no new job starts.
type Hold struct {
	Mode   string    `json:"mode"` // draining or paused
	Since  time.Time `json:"since,omitzero"`
	Who    string    `json:"who,omitempty"`
	Reason string    `json:"reason,omitempty"`
	Resume string    `json:"resume"` // the command that starts new jobs again
}

// Text is the first sentence for a person.
func (h Hold) Text() string { return "New jobs wait: this install is " + h.Mode + "." }

// SetText tells since when, and who did it. "": not known.
func (h Hold) SetText() string {
	if h.Since.IsZero() {
		return ""
	}
	return "Since " + h.Since.UTC().Format("2006-01-02 15:04") + " UTC, by " + h.Who + "."
}

// Jobs is the result of the feature jobs.
type Jobs struct {
	Read
	// Hold is only there while an operator holds the new jobs, and jobs wait or
	// the view is waiting.
	Hold *Hold  `json:"hold,omitempty"`
	View string `json:"view"`
	// Since is the period of the ended jobs: 6h, 7d. "": the days From to To.
	Since string `json:"since"`
	// From and To are the UTC days of the ended jobs, both included, in place
	// of Since.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Covers is the period of the numbers in words, for example "10 hours",
	// or "2026-01-07 to 2026-01-11", when JobVM does not have all jobs of Since
	// or of the days. All numbers are complete for
	// this shorter period. Not here: they cover Since.
	Covers string `json:"covers,omitempty"`
	// CoversWhy tells why, and with From what to do. Not here: Since has too
	// many jobs.
	CoversWhy string `json:"covers_why,omitempty"`
	// Counts are the jobs for each state that match the filters.
	Counts JobCounts `json:"counts"`
	// AtLeast are the states whose count can be too low: a read failed, or it
	// stopped at its limit. AtLeastWhy then tells the limit and what to do.
	AtLeast    []string `json:"at_least,omitempty"`
	AtLeastWhy string   `json:"at_least_why,omitempty"`
	// Unknown are the states with no data: the read failed. Their count 0 is
	// not "none".
	Unknown []string `json:"unknown,omitempty"`
	// SlowWhy tells why the slow jobs of the period are not known yet. "slow" is
	// then in Unknown, and a job with no mark can be slow.
	SlowWhy string `json:"slow_why,omitempty"`
	// Causes are the failed jobs of each cause, without the filters cause,
	// class and error_sig.
	Causes map[string]int `json:"causes,omitempty"`
	Total  int            `json:"total"` // the jobs that match, before limit and offset
	// CostUSD is the estimate for CostJobs of the Total jobs. The cost of the
	// other jobs is not known.
	CostUSD  float64  `json:"cost_usd"`
	CostJobs int      `json:"cost_jobs"`
	Offset   int      `json:"offset"`
	Jobs     []JobRow `json:"jobs"`
	// HiddenVMs and HiddenJobs are not in the list: no event tells their
	// repository, and the install has an exclude list.
	HiddenVMs  int `json:"hidden_vms,omitempty"`
	HiddenJobs int `json:"hidden_jobs,omitempty"`
	// HiddenCanary are the canary jobs of the view that no number has. The
	// parameter canary shows them.
	HiddenCanary int `json:"hidden_canary,omitempty"`
	// NoEnd are the jobs of the days From to To whose end is not known. They are
	// not in the list. The view all with since 24h has them.
	NoEnd int `json:"no_end,omitempty"`
}

// LoadingJobs is the text of CoversWhy while the console database gets the jobs
// of the time before it.
const LoadingJobs = "JobVM is still loading the older jobs"

// FindingSlow is the text of SlowWhy while the console database calculates the
// usual run times of the older jobs.
const FindingSlow = "JobVM is still finding the slow jobs of this period"

// JobCounts are numbers of jobs. A slow job is also in failed or all.
type JobCounts struct {
	Waiting   int `json:"waiting"`
	Running   int `json:"running"`
	Failed    int `json:"failed"`
	Slow      int `json:"slow"`
	All       int `json:"all"`
	Cancelled int `json:"cancelled"`
}

// JobRow is one job of a list.
type JobRow struct {
	JobID    string `json:"job_id,omitempty"` // "": a VM whose job is not known
	Repo     string `json:"repo"`
	Workflow string `json:"workflow"`
	Name     string `json:"name"`
	Branch   string `json:"branch,omitempty"`
	State    string `json:"state"`  // waiting, running, failed or done
	Result   string `json:"result"` // for example Passed, Failed, Cancelled, Not known
	Why      string `json:"why,omitempty"`
	Cause    string `json:"cause,omitempty"` // who can correct the failure: infrastructure, vm_size or job
	Class    string `json:"class,omitempty"` // the failure class
	Slow     bool   `json:"slow,omitempty"`
	// A time or a duration that is not here is not known.
	QueuedAt  time.Time `json:"queued_at,omitzero"`
	StartedAt time.Time `json:"started_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	StartMS   int64     `json:"start_ms,omitempty"`  // from the queue to the first step
	RunMS     int64     `json:"run_ms,omitempty"`    // the run time
	NormalMS  int64     `json:"normal_ms,omitempty"` // the usual run time: the median of the last 20 passed runs (5 or more) of the same job before this one
	CostUSD   *float64  `json:"cost_usd,omitempty"`  // an estimate; not here: not known
	ErrorSig  string    `json:"error_sig,omitempty"`
	Error     string    `json:"error_shape,omitempty"` // words of a fixed list and placeholders, never a log line
	SameError int       `json:"same_error,omitempty"`  // the failed jobs of the list with this error
	URL       string    `json:"url,omitempty"`         // the job on GitHub or GitLab
}

// JobSpec is one job.
var JobSpec = Spec{Name: "job", Scope: ScopeRead, Out: Job{},
	Description: "One job: the result, the cause and the next step, the start phases, the steps, the machine and the cost.",
	Params: []Param{
		{Name: "id", Type: String, Required: true, Max: 20, Pattern: jobIDRE, Description: "the job ID, only digits"},
		{Name: "attempt", Type: Integer, Min: 1, Max: 1000, Description: "one launch attempt; without it, the newest one"},
		ignoreMarkers,
	}}

// Job is the result of the feature job.
type Job struct {
	Read
	MarkerUse
	Hold *Hold `json:"hold,omitempty"` // only for a job that waits
	// For a job that waits, when it is known. CancelAt: about at this time,
	// GitHub cancels the job if no runner takes it. NextTryAt: about at this
	// time, JobVM tries again to start a VM. UsualWaitMS: the median wait of the
	// last jobs with the same reason.
	CancelAt    time.Time `json:"cancel_at,omitzero"`
	NextTryAt   time.Time `json:"next_try_at,omitzero"`
	UsualWaitMS *int64    `json:"usual_wait_ms,omitempty"`
	JobID       string    `json:"job_id"`
	Attempt     int       `json:"attempt,omitempty"`
	Attempts    []int     `json:"attempts,omitempty"`
	Repo        string    `json:"repo,omitempty"`
	Workflow    string    `json:"workflow,omitempty"`
	Name        string    `json:"name,omitempty"`
	// State is waiting, running, ended or failed. "" when the events do not
	// tell it.
	State  string `json:"state"`
	Result string `json:"result"` // one sentence
	Failed bool   `json:"failed"`
	// Cause, Code and Next are empty when no event proves the cause.
	Cause     string   `json:"cause,omitempty"`
	Code      string   `json:"code,omitempty"`
	Next      string   `json:"next_step,omitempty"`
	Unchecked bool     `json:"unchecked,omitempty"` // a VM of the project can write the event of the cause
	Branch    string   `json:"branch,omitempty"`
	Commit    string   `json:"commit,omitempty"`
	Ended     string   `json:"ended_at,omitempty"`
	RunMS     int64    `json:"run_ms,omitempty"`
	Links     []Link   `json:"links,omitempty"`
	Numbers   []Fact   `json:"numbers,omitempty"` // start time, run time, machine, cost
	Notes     []string `json:"notes,omitempty"`   // why the start or a step was slow; how long the job can wait
	Phases    []Phase  `json:"phases,omitempty"`
	Steps     []Step   `json:"steps,omitempty"`
	Machine   []Fact   `json:"machine,omitempty"`
	Usage     []Fact   `json:"usage,omitempty"`
	Error     string   `json:"error_shape,omitempty"` // words of a fixed list and placeholders, never a log line
	ErrorSig  string   `json:"error_sig,omitempty"`
	// Usual compares this run with the passed runs of the same job.
	// UsualMissing tells why it is empty.
	Usual        []JobUsual `json:"usual,omitempty"`
	UsualMissing string     `json:"usual_missing,omitempty"`
	// SameError are the other jobs of the repository with this error in the
	// last SameDays days. SameDays 0: not known.
	SameError int        `json:"same_error,omitempty"`
	SameDays  int        `json:"same_error_days,omitempty"`
	Events    []JobEvent `json:"events,omitempty"`  // of a job with no timeline yet
	Missing   []string   `json:"missing,omitempty"` // the parts with no data
	Page      string     `json:"page"`              // the path of the page in the console
}

// JobUsual compares one value of a job with the median of the passed runs of
// the same job (repository, workflow and name).
type JobUsual struct {
	Name   string `json:"name"` // run_ms, start_ms or memory_mib
	Value  int64  `json:"value"`
	Usual  int64  `json:"usual"`
	Runs   int    `json:"runs,omitempty"`   // the passed runs of the median
	Higher bool   `json:"higher,omitempty"` // much more than usual: the rule of a slow job
	// Marker is the change marker of the median, in words: the runs before it
	// do not count.
	Marker string `json:"marker,omitempty"`
}

// Link is an address.
type Link struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

// Fact is a value for a person.
type Fact struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Phase is one phase of a job.
type Phase struct {
	Phase string `json:"phase"`
	MS    int64  `json:"ms"`
}

// Step is one step of a job.
type Step struct {
	Name     string `json:"name"`
	Time     string `json:"time,omitempty"`
	Exit     string `json:"exit_code,omitempty"`
	PeakMB   int64  `json:"memory_peak_mib,omitempty"`
	CPU      string `json:"cpu,omitempty"`
	OOMKills uint64 `json:"oom_kills,omitempty"`
	Longest  bool   `json:"longest,omitempty"`
}

// JobEvent is one event of a job.
type JobEvent struct {
	At     string `json:"at"`
	Event  string `json:"event"`
	Reason string `json:"reason,omitempty"`
	Text   string `json:"text,omitempty"`
}
