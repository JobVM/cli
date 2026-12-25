// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

// AlertsSpec is the page Alerts.
var AlertsSpec = Spec{Name: "alerts", Scope: ScopeRead, Out: Alerts{},
	Description: "The conditions of the alert policies that are true now (state open), clear or not known, with the cause and the next step; and if an alert policy and a notification address exist."}

// The states of an alert condition.
const (
	AlertOpen  = "open"
	AlertClear = "clear"
	Unknown    = "unknown"
)

// The other answers for a fact that Terraform tells the controller, or
// Unknown.
const (
	Yes = "yes"
	No  = "no"
)

// Alerts are the conditions of the alert policies, computed from the data
// that the controller has. Cloud Monitoring computes the same conditions
// from its metrics and waits some minutes more, so the two can differ for a
// short time.
type Alerts struct {
	Read
	// Policies tells if the install has alert policies in Cloud Monitoring.
	Policies string `json:"policies"`
	// Notify tells if a policy has a notification channel (an e-mail
	// address, Slack or a different channel).
	Notify   string  `json:"notify"`
	Channels int     `json:"channels"`
	Open     int     `json:"open"`
	Clear    int     `json:"clear"`
	Unknown  int     `json:"unknown"`
	Alerts   []Alert `json:"alerts"` // the open ones first
	// NewJobs tells if new jobs get a runner now: the operator mode and the
	// spend limits. Open: new jobs wait. They are not in the counts.
	NewJobs []Alert `json:"new_jobs"`
	// Waiting is the number of the jobs that wait now, as on the page Jobs.
	// Nil: not read.
	Waiting *JobCount `json:"waiting,omitempty"`
}

// Alert is one condition.
type Alert struct {
	ID       string `json:"id"` // the policy name in the Terraform module
	Name     string `json:"name"`
	State    string `json:"state"`
	Severity string `json:"severity"` // error or warning
	// Detail is the measured value, or the reason why it is not known.
	Detail string `json:"detail"`
	// Shown is Detail for the console page, when it has a name that the API
	// must not give ("": Detail).
	Shown string `json:"-"`
	Limit string `json:"limit"` // the condition in words
	// Policy tells if this policy exists.
	Policy  string `json:"policy"`
	Page    string `json:"page,omitempty"` // the console page that shows the cause
	Label   string `json:"label,omitempty"`
	Command string `json:"command"` // the jobvm command that shows the cause
}
