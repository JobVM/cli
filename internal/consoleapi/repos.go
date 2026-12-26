// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"regexp"
	"time"
)

// RepoDays is the period of the features repos and repo.
const RepoDays = 7

var repoNameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(/[A-Za-z0-9_.-]*[A-Za-z0-9_-][A-Za-z0-9_.-]*)+$`)

// ReposSpec is the list of the repositories.
var ReposSpec = Spec{Name: "repos", Scope: ScopeRead, Out: Repos{},
	Description: "Each repository with a job in the last 7 days: the jobs, the failed jobs, the run time and the cost.",
	Params:      []Param{CanaryParam}}

// RepoSpec is one repository.
var RepoSpec = Spec{Name: "repo", Scope: ScopeRead, Out: Repo{},
	Description: "One repository in the last 7 days: the failures for each cause, the frequent errors, the cost and the workflows.",
	Params:      []Param{{Name: "repo", Type: String, Required: true, Pattern: repoNameRE, Description: "the full name, owner/name"}, CanaryParam, ignoreMarkers}}

// JobTotals are the jobs of one repository or of one workflow.
type JobTotals struct {
	Repo     string `json:"repo,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	Jobs     int    `json:"jobs"` // ended, running and waiting
	Waiting  int    `json:"waiting,omitempty"`
	Running  int    `json:"running,omitempty"`
	Failed   int    `json:"failed"`
	Slow     int    `json:"slow,omitempty"`
	// Causes are the failed jobs of each cause (JobCauses).
	Causes map[string]int `json:"causes,omitempty"`
	RunMS  int64          `json:"run_ms,omitempty"` // the median run time of the passed jobs; not here: not known
	// CostUSD is the estimate for these jobs, without NoCost jobs whose cost
	// is not known. Not here: no cost is known.
	CostUSD *float64  `json:"cost_usd,omitempty"`
	NoCost  int       `json:"no_cost_jobs,omitempty"`
	LastAt  time.Time `json:"last_at,omitzero"`
}

// Repos is the result of the feature repos. All numbers are for one period:
// Days, or the shorter period Covers. With Errors, jobs can be missing.
type Repos struct {
	Read
	Days int `json:"days"`
	// Covers is the period of the numbers in words, for example "10 hours",
	// when JobVM does not have all jobs of Days.
	Covers    string      `json:"covers,omitempty"`
	CoversWhy string      `json:"covers_why,omitempty"` // as in Jobs
	SlowWhy   string      `json:"slow_why,omitempty"`   // as in Jobs: slow is then not here
	Repos     []JobTotals `json:"repos"`                // the most jobs first
	// NoRepo are the jobs whose full repository name is not known.
	NoRepo int `json:"no_repo,omitempty"`
	// HiddenCanary are the canary jobs that no number has (CanaryParam).
	HiddenCanary int `json:"hidden_canary,omitempty"`
}

// Repo is the result of the feature repo.
type Repo struct {
	Read
	Days int `json:"days"`
	// Covers is the period of the numbers in words, for example "10 hours",
	// when JobVM does not have all jobs of Days.
	Covers    string `json:"covers,omitempty"`
	CoversWhy string `json:"covers_why,omitempty"` // as in Jobs
	SlowWhy   string `json:"slow_why,omitempty"`   // as in Jobs: slow is then not here
	JobTotals
	Workflows     []JobTotals `json:"workflows"`
	WorkflowsLeft int         `json:"workflows_left,omitempty"` // they are not in the list
	Frequent      []RepoError `json:"frequent_errors"`
	URL           string      `json:"url,omitempty"` // the repository on GitHub or GitLab
	// HiddenCanary are the canary jobs that no number has (CanaryParam).
	HiddenCanary int `json:"hidden_canary,omitempty"`
	// Changes are the workflows that became slower or faster, in full days.
	Changes *RunChanges `json:"run_time_changes,omitempty"`
}

// RepoError is an error of a repository, from the error signature of its
// failed jobs.
type RepoError struct {
	Sig    string    `json:"error_sig"`
	Shape  string    `json:"error_shape,omitempty"` // words of a fixed list and placeholders, never a log line
	Jobs   int       `json:"jobs"`
	LastAt time.Time `json:"last_at"`
}
