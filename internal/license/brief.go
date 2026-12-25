// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"fmt"
	"math"
	"time"
)

// Step is one action. Command or URL is "" when the action has none.
type Step struct {
	Text    string `json:"text"`
	Command string `json:"command,omitempty"`
	URL     string `json:"url,omitempty"`
}

// Brief is the license state in short texts: for the console, jobvm license
// status and the MCP tool. Summary has the long text for the logs and the
// doctor.
type Brief struct {
	Short  string // for example "No license"
	Effect string // what the state does to the jobs
	Steps  []Step // empty: nothing to do
}

// renewDays is the time before the end of a lease at which an install with
// no refresh gets the steps for a new one.
const renewDays = 30

// DaysLeft are the complete days until the lease ends. ok is false with no
// lease.
func (s Status) DaysLeft() (n int, ok bool) {
	if s.Lease == nil {
		return 0, false
	}
	return int(math.Floor(s.Left().Hours() / 24)), true
}

// Brief returns the short texts. refresh tells that the controller gets a
// new lease each day. homelab selects the setting: the env file of a home
// lab, or main.tf.
func (s Status) Brief(refresh, homelab bool) Brief {
	b := Brief{Effect: s.effect()}
	status := Step{Text: "Check the result.", Command: "jobvm license status"}
	reach := Step{Text: "Let the controller reach https://license.jobvm.dev on port 443."}
	file := []Step{
		{Text: "Send the install_id to support@jobvm.dev and ask for a lease file. This command shows the install_id.", Command: "jobvm license status"},
		{Text: "Store the lease from the file.", Command: "jobvm license install FILE"},
	}
	left, _ := s.DaysLeft()
	switch {
	case s.State == "":
		b.Short, b.Effect = "Not known", "JobVM is still loading the license."
		b.Steps = []Step{{Text: "Refresh in one minute, or run this command.", Command: "jobvm license status"}}
	case s.BadState:
		b.Short = "Not valid: the stored state is damaged"
		b.Steps = []Step{{Text: "Restore the object license/ENV/lease of the state store from a backup or from its history."}, status}
	case s.State == StateNone && !refresh:
		b.Short, b.Steps = "No license", file
	case s.State == StateNone:
		b.Short = "No license"
		b.Steps = []Step{{Text: "Get a license ID.", URL: "https://jobvm.dev/pricing/"}}
		if homelab {
			b.Steps = append(b.Steps, Step{Text: "Add the license ID to /etc/jobvm/jobvm.env.", Command: "JOBVM_LICENSE_ID=YOUR_LICENSE_ID"}, Step{Text: "Start the controller again."})
		} else {
			b.Steps = append(b.Steps, Step{Text: "Add the license ID to main.tf.", Command: `license_id = "YOUR_LICENSE_ID"`}, Step{Text: "Apply the change.", Command: "terraform apply"})
		}
		b.Steps = append(b.Steps, status)
	case s.State != StateValid:
		b.Short = "Not valid"
		if s.Lease != nil && !s.Lease.ExpiresAt.IsZero() && !s.Lease.ExpiresAt.After(s.Now) {
			b.Short = "Ended on " + s.Lease.ExpiresAt.UTC().Format(time.DateOnly)
		}
		if b.Steps = file; refresh {
			b.Steps = []Step{
				{Text: "Read the last error of the refresh.", Command: "jobvm license status"}, reach,
				{Text: "If this does not help, send the install_id and the lease_id to support@jobvm.dev. Then store the emergency code.", Command: "jobvm license extend CODE"},
			}
		}
	default:
		b.Short = fmt.Sprintf("Valid, %d days left", left)
		if left == 1 {
			b.Short = "Valid, 1 day left"
		}
		switch {
		case s.ClockBehind:
			b.Steps = []Step{{Text: "Correct the clock of the controller: it is behind."}, status}
		case s.Stale && refresh:
			b.Steps = []Step{reach, status}
		case !refresh && left < renewDays:
			b.Steps = file
		}
	}
	return b
}

// effect tells what the state does to the jobs.
func (s Status) effect() string {
	enforce := s.Enforce != nil && *s.Enforce
	switch {
	case s.State == StateValid:
		return "All jobs run."
	case s.Grace && enforce:
		return fmt.Sprintf("All jobs run until %s. Then at most %d jobs run at the same time.", s.GraceEnds.UTC().Format(time.DateOnly), DegradedRunners)
	case enforce:
		return fmt.Sprintf("At most %d jobs run at the same time. The other jobs wait.", DegradedRunners)
	case s.Enforce == nil:
		return fmt.Sprintf("With license_enforce = true, at most %d jobs run at the same time.", DegradedRunners)
	}
	return "All jobs run. Without a valid license, JobVM shows this warning."
}
