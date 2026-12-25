// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"fmt"
	"time"
)

// LicenseSpec is the license part of the page Version and license.
var LicenseSpec = Spec{Name: "license", Scope: ScopeRead, Out: License{},
	Description: "The license state, the days left, the effect on the jobs, the step to renew, and the jobs of this month against the soft limit."}

// License is the license and the jobs of the month.
type License struct {
	Read
	// Level is pass, warn, or unknown.
	Level string `json:"level"`
	State string `json:"state"` // valid, expired, none or unknown
	Short string `json:"short"` // the state in some words
	// Detail is the long text of the state, as in the logs.
	Detail string `json:"detail"`
	Tier   string `json:"tier,omitempty"`
	// LicenseID is masked: the full value is a credential.
	LicenseID string    `json:"license_id,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	DaysLeft  *int      `json:"days_left,omitempty"`
	// Refresh tells that the controller gets a new lease each day.
	Refresh bool `json:"refresh"`
	// Effect tells what a license that is not valid does to the jobs.
	Effect string `json:"effect"`
	// Steps are the actions, in this order. Empty: nothing to do.
	Steps []Todo `json:"steps"`
	Usage *Usage `json:"usage,omitempty"`
	// UsageError tells why there is no Usage.
	UsageError string `json:"usage_error,omitempty"`
}

// Todo is one action of a person.
type Todo struct {
	Text    string `json:"text"`
	Command string `json:"command,omitempty"`
	URL     string `json:"url,omitempty"`
}

// Usage is the count of the jobs of the current month (UTC).
type Usage struct {
	Month   string  `json:"month"`
	Jobs    int64   `json:"jobs"`
	Limit   int64   `json:"limit"` // 0: no limit
	Percent float64 `json:"percent"`
	Level   string  `json:"level"` // ok, warning or over
	// LimitFrom names the source of the limit: setting or license.
	LimitFrom string `json:"limit_from,omitempty"`
	// Incomplete: the read did not find all counts.
	Incomplete bool `json:"incomplete,omitempty"`
}

// Text is the count in words.
func (u Usage) Text() string {
	s := fmt.Sprintf("%d jobs in %s (UTC). There is no job limit", u.Jobs, u.Month)
	if u.Limit > 0 {
		s = fmt.Sprintf("%d of %d jobs in %s (UTC): %.1f%% of the limit", u.Jobs, u.Limit, u.Month, u.Percent)
	}
	if u.Incomplete {
		s += "; the count is incomplete"
	}
	return s
}
