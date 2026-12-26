// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import "time"

// The features of the page Pause and resume, of the re-run of a job, and of
// the page Audit.
//
// ControlSetSpec and RerunSpec change something. They need the scope operate
// of the MCP session AND the setting console_actions of the install
// (Terraform). The controller checks the setting, so no client can go around
// it.

// Modes are the values of the parameter mode (internal/control).
var Modes = []string{"active", "draining", "paused"}

// ControlSpec is the operator mode.
var ControlSpec = Spec{Name: "control", Scope: ScopeRead, Out: Control{},
	Description: "The operator mode (active, draining or paused), who set it and why, the earlier changes, and the budget stop."}

// ControlSetSpec changes the operator mode.
var ControlSetSpec = Spec{Name: "control", Scope: ScopeOperate, Out: ControlChange{},
	Description: "Change the operator mode of the whole install.",
	Params: []Param{
		{Name: "mode", Type: String, Enum: Modes, Required: true, Description: "active: new jobs get runners; draining: new jobs wait; paused: new jobs wait and the warm pools go to zero. Running jobs finish in each mode"},
		{Name: "reason", Type: String, Required: true, Max: 300, Description: "why the mode changes; the page Audit shows it"},
		{Name: "seq", Type: Integer, Required: true, Max: 1 << 30, Description: "seq of the mode that you read before: the change stops when another person changed the mode after that"},
	}}

// ModeChange is one change of the operator mode.
type ModeChange struct {
	Mode   string    `json:"mode"`
	At     time.Time `json:"at"`
	Who    string    `json:"who"`
	Reason string    `json:"reason"`
}

// Control is the operator mode of the install.
type Control struct {
	Read
	// Mode is "" when a read failed: the mode is then not known.
	Mode string `json:"mode"`
	// Seq is the number of the last change. A change must have it.
	Seq      int64        `json:"seq"`
	Last     *ModeChange  `json:"last,omitempty"` // nil: nobody changed the mode
	Previous string       `json:"previous,omitempty"`
	History  []ModeChange `json:"history,omitempty"`
	// BudgetStop is the text of an active budget stop. It also holds new
	// jobs, and a change of the mode does not end it.
	BudgetStop      string `json:"budget_stop,omitempty"`
	BudgetStopError string `json:"budget_stop_error,omitempty"`
	// ActionsOn: the console can change the mode (Terraform console_actions).
	ActionsOn bool `json:"actions_on"`
}

// ControlChange is the result of a change of the mode. Result is "set", or
// "same": the install had this mode already, and nothing changed.
type ControlChange struct {
	Read
	Result   string `json:"result"`
	Mode     string `json:"mode"`
	Previous string `json:"previous,omitempty"`
	Seq      int64  `json:"seq"`
	Effect   string `json:"effect,omitempty"`
}

// The values of the parameter what of RerunSpec.
const (
	RerunOneJob = "job"
	RerunFailed = "failed"
)

var rerunID = Param{Name: "id", Type: String, Required: true, Max: 20, Pattern: jobIDRE, Description: "the job ID, only digits"}

// RerunPlanSpec tells what a re-run of a job does.
var RerunPlanSpec = Spec{Name: "rerun", Scope: ScopeRead, Out: RerunPlan{},
	Description: "What a re-run of a failed GitHub job does, or why it is not possible.",
	Params:      []Param{rerunID}}

// RerunSpec starts the re-run.
var RerunSpec = Spec{Name: "rerun", Scope: ScopeOperate, Out: RerunResult{},
	Description: "Start a failed GitHub job again, or all failed jobs of its run, with the same commit. It costs VM time, and a deploy step can run again.",
	Params: []Param{rerunID,
		{Name: "what", Type: String, Enum: []string{RerunOneJob, RerunFailed}, Required: true, Description: "job: this job and the jobs that need it; failed: all failed jobs of the run"},
		{Name: "attempt", Type: Integer, Min: 1, Max: 1000, Required: true, Description: "attempt of the plan that you read before: a second call for the same attempt starts nothing"},
	}}

// RerunPlan tells what a re-run of a job does.
type RerunPlan struct {
	Read
	JobID string `json:"job_id"`
	Repo  string `json:"repo"`
	RunID string `json:"run_id,omitempty"`
	// ActionsOn: the console can start the re-run (Terraform
	// console_actions). Off: Commands has the way with the GitHub CLI, and
	// the plan has no facts of GitHub.
	ActionsOn bool     `json:"actions_on"`
	Commands  []string `json:"commands,omitempty"`
	// Why tells why no re-run is possible. "": it is possible.
	Why        string `json:"why,omitempty"`
	JobName    string `json:"job_name,omitempty"`
	Workflow   string `json:"workflow,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	// Attempt is the attempt of the run. A re-run must have it.
	Attempt int `json:"attempt,omitempty"`
	// What the re-run repeats. Fork: the code is from a fork, or GitHub does
	// not know the source repository. CommitAt is the time of the commit.
	Event    string    `json:"event,omitempty"`
	Fork     bool      `json:"fork,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Commit   string    `json:"commit,omitempty"`
	CommitAt time.Time `json:"commit_at,omitzero"`
	// Failed are the names of the failed jobs of the attempt, the first
	// ones. FailedCount is their count.
	Failed      []string `json:"failed,omitempty"`
	FailedCount int      `json:"failed_count,omitempty"`
	// OtherRunners is the count of the failed jobs with a runner that is
	// not of this install.
	OtherRunners int    `json:"other_runners,omitempty"`
	Held         string `json:"held,omitempty"` // the operator mode when it holds new jobs
	// Asked is the re-run of this attempt that the console started before.
	Asked string `json:"asked,omitempty"`
	URL   string `json:"url,omitempty"` // the run on GitHub
}

// RerunResult is the result of a re-run. Result is "started", or "already":
// the console started a re-run of this attempt before.
type RerunResult struct {
	Read
	Result  string `json:"result"`
	What    string `json:"what"`
	Repo    string `json:"repo"`
	RunID   string `json:"run_id"`
	Attempt int    `json:"attempt"`
	URL     string `json:"url"`
}

// AuditKinds are the values of the parameter kind of AuditSpec.
var AuditKinds = []string{"mode", "rerun", "finding", "login", "tool", "config", "marker"}

// AuditSpec is the list of the changes.
var AuditSpec = Spec{Name: "audit", Scope: ScopeRead, Out: Audit{},
	Description: "Who changed something in the last 14 days: the mode, re-runs, findings, logins, tool calls and settings, the newest first.",
	Params: []Param{
		{Name: "kind", Type: String, Enum: AuditKinds, Description: "only these changes"},
		{Name: "since", Type: String, Enum: PeriodNames(AuditPeriods), Default: "14d", Description: "the period"},
		{Name: "q", Type: String, Description: "a part of the action, the person, the detail or the repository"},
		{Name: "limit", Type: Integer, Min: 1, Max: 200, Default: "50", Description: "at most this number of rows"},
		{Name: "offset", Type: Integer, Max: 5000, Default: "0", Description: "leave out this number of rows first"},
	}}

// Audit is the result of the feature audit. With an entry in Errors, "no
// row" is not "no change".
type Audit struct {
	Read
	Days   int        `json:"days"`
	Since  string     `json:"since,omitempty"` // the period: 24h, 7d or 14d
	Total  int        `json:"total"`           // the rows that match, before limit and offset
	Offset int        `json:"offset"`
	Rows   []AuditRow `json:"rows"`
	// Notes tell which part of the period the rows cover.
	Notes []string `json:"notes,omitempty"`
	// DeployCommand shows who made a deployment: the event of a changed setting
	// does not have the person. "": the provider has no such command.
	DeployCommand string `json:"deploy_command,omitempty"`
}

// Hours is the length of the period.
func (a Audit) Hours() int {
	return int(PeriodOf(AuditPeriods, a.Since, 0, AuditPeriods[len(AuditPeriods)-1]))
}

// AuditRow is one change.
type AuditRow struct {
	At     time.Time `json:"at"`   // of the last one, when Count is set
	Kind   string    `json:"kind"` // one of AuditKinds
	What   string    `json:"what"`
	Who    string    `json:"who"`
	Detail string    `json:"detail,omitempty"`
	Repo   string    `json:"repo,omitempty"`
	JobID  string    `json:"job_id,omitempty"`
	Link   string    `json:"link,omitempty"` // a path of the console
	// Marker is the change marker of the change (MarkerSpec).
	Marker string `json:"marker,omitempty"`
	// Count is the number of equal changes that follow each other; not set
	// for one. FirstAt is the time of the first of them.
	Count   int       `json:"count,omitempty"`
	FirstAt time.Time `json:"first_at,omitzero"`
	// Unchecked: a VM of the project can write this event.
	Unchecked bool `json:"unchecked,omitempty"`
	// Settings are the changed settings of a deployment. SettingsLeft more are
	// not in the list.
	Settings     []AuditSetting `json:"settings,omitempty"`
	SettingsLeft int            `json:"settings_left,omitempty"`
}

// AuditSetting is a changed setting. Old and New are empty for a secret, an
// address and a value that JobVM cannot show: then only the change is known.
type AuditSetting struct {
	Name string `json:"name"`           // of the Terraform variable; else of the variable of the controller
	Text string `json:"text,omitempty"` // for a person
	Old  string `json:"old,omitempty"`
	New  string `json:"new,omitempty"`
	// OneOf: JobVM knows only that one or more of the settings with this mark
	// changed.
	OneOf bool `json:"one_of,omitempty"`
}

// Change is the change for a person, without the name.
func (s AuditSetting) Change() string {
	switch {
	case s.Old != "" && s.New != "":
		return s.Old + " to " + s.New
	case s.OneOf:
		return "possibly changed (value not shown)"
	}
	return "changed (value not shown)"
}
