// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"fmt"
	"strconv"
	"time"

	"github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/internal/vendortel"
	"github.com/jobvm/cli/provider"
)

// OverviewSpec is the page Overview.
var OverviewSpec = Spec{Name: "overview", Scope: ScopeRead, Out: Overview{},
	Description: "The state of the install: the operator mode, the checks that need work, and the jobs, the start time and the cost (an estimate) of each of the last 14 days."}

// Overview is the result of the feature overview.
type Overview struct {
	Read
	Install  `json:"install"`
	Mode     string         `json:"mode"` // active, draining, paused, "not known" or "" (no shared state)
	ModeText string         `json:"mode_text,omitempty"`
	ModeSet  string         `json:"mode_set,omitempty"` // who set it, when and why
	Checks   map[string]int `json:"checks"`             // PASS, WARN, FAIL, SKIP
	ChecksAt time.Time      `json:"checks_at,omitzero"`
	// Problems are the checks with FAIL and WARN in the order of Todo, at most 5.
	Problems []doctor.Report `json:"problems"`
	More     int             `json:"more_problems,omitempty"`
	// Todo is the list "What to do now": what stops jobs, then what costs time or
	// money, then advice. The checks of one subject are one line. Problems
	// has the steps of each check.
	Todo []TodoLine `json:"todo"`
	// Saving is the open finding with the largest saving. Nil: none, or not known.
	Saving     *WeekSaving `json:"largest_saving,omitempty"`
	Components []Component `json:"components"`
	JobsNow    *JobsNow    `json:"jobs_now,omitempty"`  // nil: the provider has no events
	JobsNote   string      `json:"jobs_note,omitempty"` // why the days have no job data
	Days       []Day       `json:"days"`                // the oldest first
}

// TodoLine is one line of the list "What to do now".
type TodoLine struct {
	Kind string `json:"kind"` // stops_jobs, costs or advice
	TodoCheck
	Impact string      `json:"impact,omitempty"`
	Same   []TodoCheck `json:"same_subject,omitempty"`
}

// TodoCheck names a check with a problem.
type TodoCheck struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Text   string `json:"text"`
}

// JobsNow are the jobs that wait and run now, and that failed in 24 hours.
type JobsNow struct {
	Waiting JobCount  `json:"waiting"`
	Running JobCount  `json:"running"`
	Failed  JobCount  `json:"failed_24h"`
	ReadAt  time.Time `json:"read_at,omitzero"`
	Error   string    `json:"error,omitempty"`
	Reading bool      `json:"reading,omitempty"` // the first read did not end yet: the counts are not known
	Age     string    `json:"age,omitempty"`     // of older data; "": new data
	Reload  bool      `json:"-"`                 // the page must load itself again
}

// JobCount is a count. AtLeast: the read did not have all events. Unknown:
// the read failed and N is 0, which is not "none".
type JobCount struct {
	N       int  `json:"n"`
	AtLeast bool `json:"at_least,omitempty"`
	Unknown bool `json:"unknown,omitempty"`
}

func (n JobCount) String() string {
	switch {
	case n.Unknown:
		return "not known"
	case n.AtLeast:
		return strconv.Itoa(n.N) + "+"
	}
	return strconv.Itoa(n.N)
}

// Component is one part of the install.
type Component struct {
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
	Status string `json:"status"` // PASS, WARN, FAIL, SKIP or n/a
}

// Install names an install.
type Install struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Version  string `json:"version"`
	License  string `json:"license"`
	// Released is the release date of Version (YYYY-MM-DD), and ReleaseDays its
	// age in days. The data is from the build: JobVM asks nobody for a newer
	// version. Empty: this build has no date for the version.
	Released    string `json:"released,omitempty"`
	ReleaseDays *int   `json:"release_days,omitempty"`
}

// ReleaseText is the release date and the age for a person, or "".
func (i Install) ReleaseText() string {
	if i.Released == "" || i.ReleaseDays == nil {
		return ""
	}
	switch n := *i.ReleaseDays; n {
	case 0:
		return i.Released + " (today)"
	case 1:
		return i.Released + " (1 day ago)"
	default:
		return fmt.Sprintf("%s (%d days ago)", i.Released, n)
	}
}

// InstallSpec is the page Version and license.
var InstallSpec = Spec{Name: "install", Scope: ScopeRead, Out: InstallInfo{},
	Description: "The version of the controller, its release date and the license."}

// InstallInfo is the result of the feature install.
type InstallInfo struct {
	Read
	Install
	Docs string `json:"docs"`
}

// ChecksSpec is the page Checks.
var ChecksSpec = Spec{Name: "checks", Scope: ScopeRead, Out: Checks{},
	Description: "The health checks of the install from inside the controller, with the impact on the jobs, the rows and the steps of each problem. \"jobvm doctor\" has more checks.",
	Params: []Param{
		{Name: "status", Type: String, Enum: []string{"problems", "all"}, Default: "problems", Description: "problems: only the checks with FAIL and WARN"},
		{Name: "refresh", Type: Boolean, Description: "run the checks again; it takes 2 to 15 seconds"},
	}}

// Checks is the result of the feature checks. "jobvm doctor --json" has the
// same document.
type Checks struct {
	Read
	doctor.Doc
}

// GitHubSpec is the page Connection.
var GitHubSpec = Spec{Name: "github", Scope: ScopeRead, Out: GitHub{},
	Description: "The connection to GitHub: the state of each App or token, the booster Apps (extra Apps with their own API budget) and if one more helps, the rate limits, the failed calls and the last webhooks."}

// GitHub is the result of the feature github.
type GitHub struct {
	Read
	GitLabOnly bool          `json:"gitlab_only,omitempty"` // the install uses only GitLab
	Identities []GitHubLogin `json:"identities"`
	// Pool has the primary App and the booster Apps, from the memory of one
	// instance. Nil: no App, or an install that uses only GitLab.
	Pool *github.AppPool `json:"app_pool,omitempty"`
	// The rest is in the memory of one instance of the controller: an empty
	// list can also be a new instance.
	Webhooks []GitHubCall   `json:"webhooks"` // the newest first
	Failed   []GitHubCall   `json:"failed_calls"`
	Codes    map[string]int `json:"answers_last_hour"` // for each status code
}

// GitHubLogin is one App or token.
type GitHubLogin struct {
	Name   string        `json:"name"`
	Kind   string        `json:"kind"`
	Source string        `json:"source"`
	Status string        `json:"status"`
	Reason string        `json:"reason"`
	Slug   string        `json:"app_slug,omitempty"`
	Limits []GitHubLimit `json:"rate_limits"`
	Notes  []string      `json:"notes,omitempty"`
}

// GitHubLimit is one rate limit.
type GitHubLimit struct {
	Identity  string `json:"identity"`
	Resource  string `json:"resource"`
	Limit     int    `json:"limit"`
	Remaining int    `json:"remaining"`
	Reset     string `json:"reset_in"`
	Low       bool   `json:"low,omitempty"` // under 10 % left
}

// GitHubCall is one webhook or one call of the API.
type GitHubCall struct {
	Time   time.Time `json:"time"`
	Method string    `json:"method,omitempty"`
	Path   string    `json:"path"`
	Status int       `json:"status,omitempty"` // 0: no answer
	Error  string    `json:"error,omitempty"`
}

// TelemetrySpec is the page Telemetry.
var TelemetrySpec = Spec{Name: "telemetry", Scope: ScopeRead, Out: Telemetry{},
	Description: "The data that JobVM sends to its vendor: on or off, the last and the next send, the values of the last summary with plain names, and the last sent payloads.",
	Params:      []Param{{Name: "limit", Type: Integer, Min: 1, Max: vendortel.HistorySize, Default: "3", Description: "at most this number of payloads"}}}

// Telemetry is the result of the feature telemetry.
type Telemetry struct {
	Read
	Status  string             `json:"status"`
	View    *vendortel.View    `json:"view,omitempty"` // nil: no telemetry client
	Total   int                `json:"total"`
	Records []vendortel.Record `json:"records"` // the newest first
}

// QuotasSpec is the page Quotas.
var QuotasSpec = Spec{Name: "quotas", Scope: ScopeRead, Out: Quotas{},
	Description: "The cloud quotas against the need of the install, the quota errors of 24 hours, the requests and the commands for new requests."}

// Quotas is the result of the feature quotas.
type Quotas struct {
	Read
	QuotaView
}

// QuotaView is the data of the Quotas page. The provider fills it. It is
// read-only: the page shows the gcloud commands and the CLI command, and
// has no request button (see docs/quotas.md, "Console").
type QuotaView struct {
	Peak     int               `json:"peak_jobs"`
	Status   provider.Status   `json:"status"`
	Reason   string            `json:"reason"`
	Rows     []QuotaRow        `json:"quotas"`
	Events   []string          `json:"quota_errors,omitempty"`
	Requests []QuotaRequestRow `json:"requests,omitempty"`   // quota preferences in the project
	Asks     []QuotaAsk        `json:"to_request,omitempty"` // planned requests
	CLI      string            `json:"command,omitempty"`    // the "jobvm quota request" command
	Link     string            `json:"url,omitempty"`        // the Quotas page of the cloud console
	Notes    []string          `json:"notes,omitempty"`
	// Bursts are the quotas that were full in the last 24 h, or nearly full in
	// the last 7 days: the rows of the check gcp.quota-headroom.
	Bursts []QuotaBurst `json:"bursts,omitempty"`
	// Fits is the number of jobs that the quotas hold. Nil: not known.
	Fits *QuotaFit `json:"fits,omitempty"`
	// Denied are the quotas that are too small and whose request Google denied.
	Denied []QuotaDenied `json:"denied,omitempty"`
}

// QuotaFit is the number of jobs of the default size that the quotas hold at the
// same time.
type QuotaFit struct {
	Jobs  int    `json:"default_jobs"`
	Limit string `json:"first_limit"` // the quota that is full first
}

// QuotaDenied is a denied request and what to do instead.
type QuotaDenied struct {
	ID      string   `json:"id"`
	Quota   string   `json:"quota"`
	Name    string   `json:"name,omitempty"`
	Text    string   `json:"text"`
	Instead []string `json:"instead"`
}

// QuotaBurst is one burst hint and the command of its quota request, or
// a note that tells why there is no command.
type QuotaBurst struct {
	Text    string `json:"text"`
	Command string `json:"command,omitempty"`
	Note    string `json:"note,omitempty"`
	// Item is the same hint in parts: the quota, the region, the limit now,
	// the value to request and the effect.
	Item provider.Item `json:"item,omitzero"`
}

// QuotaRow is one quota.
type QuotaRow struct {
	Status provider.Status `json:"status"`
	Quota  string          `json:"quota"`
	Name   string          `json:"name,omitempty"` // the readable name: "N2D vCPUs, us-central1"
	Need   string          `json:"need,omitempty"`
	PerJob string          `json:"per_job,omitempty"`
	Limit  string          `json:"limit,omitempty"`
	Used   string          `json:"used,omitempty"`
	Note   string          `json:"note,omitempty"`
}

// QuotaRequestRow is one quota request and its state.
type QuotaRequestRow struct {
	ID      string `json:"id"`
	Quota   string `json:"quota"`
	Name    string `json:"name,omitempty"`
	State   string `json:"state"`
	Asked   string `json:"asked,omitempty"`
	Granted string `json:"granted,omitempty"`
	Updated string `json:"updated,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// QuotaAsk is one planned request with its command.
type QuotaAsk struct {
	Quota   string `json:"quota"`
	Name    string `json:"name,omitempty"`
	Value   string `json:"value"`
	Command string `json:"command,omitempty"`
}

// CapacitySpec is the page Spot capacity.
var CapacitySpec = Spec{Name: "capacity", Scope: ScopeRead, Out: Capacity{},
	Description: "Where Google can give spot VMs now, with the price and our launch failures and preemptions of 24 hours, for each region and machine type.",
	Params: []Param{
		{Name: "only_region", Type: String, Max: 60, Description: "one region, or a part of its name"},
		{Name: "machine_type", Type: String, Max: 60, Description: "one machine type, or a part of its name"},
		{Name: "limit", Type: Integer, Min: 1, Max: 500, Default: "100", Description: "at most this number of rows"},
	}}

// Capacity is the result of the feature capacity.
type Capacity struct {
	Read
	CapacityDoc
	Total int `json:"total"` // the rows that match, before limit
}
