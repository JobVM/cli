// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The operator mode: the doctor check gcp.control
// (docs/runner-lifecycle.md, "Operator modes"). It reads the mode object
// of the controller from the state bucket with internal/control.

import (
	"context"
	"fmt"
	"time"

	"github.com/jobvm/cli/internal/control"
	"github.com/jobvm/cli/provider"
)

// controlFix is the next step of a mode that is not active.
const controlFix = "when the work is done, run: jobvm control set-mode active --reason TEXT"

// controlCheck is gcp.control: PASS in the mode active, WARN in the modes
// draining and paused (new jobs stay queued), with the next step. A read
// error is a warning: the mode never fails the doctor.
func (c *Checker) controlCheck(ctx context.Context) provider.Result {
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if c.F.Service == nil || bucket == "" {
		return skip("no JOBVM_STATE_BUCKET: the controller keeps no shared operator mode")
	}
	s := &control.Store{State: apiState{API: c.API, Bucket: bucket, Prefix: "state/"}, Env: envName(c.F.Env["JOBVM_ENV"]), TTL: -1}
	st, err := s.Get(ctx, c.now())
	if err != nil {
		r := apiErr("operator mode state", err)
		if r.Status == provider.Fail {
			r.Status = provider.Warn
		}
		return r
	}
	var details []string
	if st.Seq > 0 {
		// The reason and the name are operator text: quoted as data
		// (%q escapes each control character). The name is a claim of
		// the caller of set-mode; nothing checks it.
		by := "-"
		if st.By != "" {
			by = fmt.Sprintf("%q", st.By)
		}
		details = append(details, fmt.Sprintf("set %s by %s (claimed): %q", st.At.UTC().Format(time.RFC3339), by, st.Reason))
	}
	var r provider.Result
	switch st.Effective() {
	case control.Draining:
		r = warn(controlFix, "the install is draining: running jobs finish, new jobs stay queued")
	case control.Paused:
		r = warn(controlFix, "the install is paused: running jobs finish, new jobs stay queued, the warm pools are empty")
	default:
		r = pass("the install is active: new jobs get runners")
	}
	r.Details = details
	return r
}
