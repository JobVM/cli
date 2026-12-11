// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/control"
	"github.com/jobvm/cli/provider"
)

func TestControlCheck(t *testing.T) {
	// No state bucket: no check.
	_, c := poolChecker(t)
	for _, ch := range c.Checks() {
		if ch.ID == "gcp.control" {
			t.Fatal("gcp.control without a state bucket")
		}
	}

	// No mode object: the default mode active.
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	want(t, runCheck(t, c, "gcp.control"), provider.Pass, "the install is active")

	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	st := control.State{Change: control.Change{Mode: control.Draining, Reason: "image upgrade", By: "ops", At: at}, Previous: control.Active, Seq: 1}
	f.set("GET", stateURL("control/production/mode"), st)
	r := runCheck(t, c, "gcp.control")
	want(t, r, provider.Warn, "the install is draining")
	want(t, r, provider.Warn, `set 2026-12-05T10:00:00Z by "ops" (claimed): "image upgrade"`)

	// Operator text with control characters shows quoted.
	bad := st
	bad.Reason, bad.By = "a\nb\x1b[2J", "x\ry"
	f.set("GET", stateURL("control/production/mode"), bad)
	r = runCheck(t, c, "gcp.control")
	want(t, r, provider.Warn, `by "x\ry" (claimed): "a\nb\x1b[2J"`)
	for _, d := range r.Details {
		if strings.ContainsAny(d, "\n\r\x1b") {
			t.Errorf("detail has a control character: %q", d)
		}
	}
	if !strings.Contains(r.Fix, "jobvm control set-mode active") {
		t.Errorf("fix %q", r.Fix)
	}

	st.Mode = control.Paused
	f.set("GET", stateURL("control/production/mode"), st)
	want(t, runCheck(t, c, "gcp.control"), provider.Warn, "the install is paused")

	st.Mode = control.Active
	f.set("GET", stateURL("control/production/mode"), st)
	want(t, runCheck(t, c, "gcp.control"), provider.Pass, "the install is active")

	// A read error is a warning, not a failure.
	f.set("GET", stateURL("control/production/mode"), &HTTPError{Code: 500, Msg: "boom"})
	want(t, runCheck(t, c, "gcp.control"), provider.Warn, "operator mode state")
	f.set("GET", stateURL("control/production/mode"), &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, c, "gcp.control"), provider.Skip, "no permission")
}
