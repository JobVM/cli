// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"fmt"

	"github.com/jobvm/cli/provider"
)

func dwarn(fix, format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Warn, Reason: fmt.Sprintf(format, a...), Fix: fix}
}

func dpass(format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Pass, Reason: fmt.Sprintf(format, a...)}
}

// DoctorResult is the result of the doctor checks gcp.license and hl.license. It
// is never FAIL. refresh tells that the refresh is on; idKnob names the
// setting of the license ID.
func DoctorResult(s Status, refresh bool, idKnob string) provider.Result {
	var details []string
	if s.InstallID != "" {
		details = append(details, "install_id: "+s.InstallID)
	}
	if s.LastError != "" {
		details = append(details, "last refresh error: "+s.LastError)
	}
	var res provider.Result
	switch {
	case s.BadState:
		res = dwarn("the object license/<env>/lease in the state store is not valid JSON: restore it from a backup or the object history, then run jobvm license status",
			"%s", s.Summary())
	case s.State == StateNone && refresh:
		res = dwarn("set "+idKnob+" to your license ID and let the controller reach the license server; or run jobvm license install FILE",
			"%s", s.Summary())
	case s.State == StateNone:
		res = dwarn("the refresh is off: run jobvm license install FILE with the lease from JobVM", "%s", s.Summary())
	case s.Degraded:
		res = dwarn("check that the controller reaches the license server (jobvm license status); in an emergency, run jobvm license extend CODE",
			"%s", s.Summary())
	case s.Stale || s.ClockBehind:
		res = dwarn("check that the controller reaches the license server; the lease still runs until it expires", "%s", s.Summary())
	default:
		res = dpass("%s", s.Summary())
	}
	res.Details = details
	return res
}
