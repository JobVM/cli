// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func TestProvisioningCheck(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	// No state: pass.
	want(t, runCheck(t, c, "gcp.provisioning"), provider.Pass, "Each job got a VM in the last 24 hours")

	// Old failures only: pass.
	old := now.Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	f.set("GET", stateURL("provision/production/recent"), []map[string]any{{"job_id": 1, "repo": "acme/web", "at": old, "reason": "quota"}})
	want(t, runCheck(t, c, "gcp.provisioning"), provider.Pass, "Each job got a VM")

	// A failure in the last 24 h: warn, with the job in the details.
	recent := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	f.set("GET", stateURL("provision/production/recent"), []map[string]any{
		{"job_id": 9, "repo": "acme/web", "at": recent, "reason": "no_capacity", "detail": "3 relaunches", "check_run": "no_permission"},
		{"job_id": 1, "repo": "acme/web", "at": old, "reason": "quota"},
	})
	r := runCheck(t, c, "gcp.provisioning")
	want(t, r, provider.Warn, "JobVM could not start a VM for 1 job in the last 24 hours (newest: job 9, no_capacity)")
	want(t, r, provider.Warn, "job 9 (acme/web): no_capacity, 3 relaunches, check run no_permission")
	if !strings.Contains(r.Fix, "checks: write") {
		t.Errorf("fix %q", r.Fix)
	}

	// The brake is on: warn first.
	f.set("GET", stateURL("brake/production/state"), map[string]any{"on": true, "since": recent, "launches": 31, "last_assign": old})
	r = runCheck(t, c, "gcp.provisioning")
	want(t, r, provider.Warn, "JobVM starts only one VM at a time since "+recent+": the last 31 new VMs got no job from GitHub")
	want(t, r, provider.Warn, "last job assignment: "+old)
	for _, call := range f.calls {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("the check wrote: %s", call)
		}
	}
}

func TestProvisioningCheckNoBucket(t *testing.T) {
	_, c := poolChecker(t)
	want(t, runCheck(t, c, "gcp.provisioning"), provider.Skip, "no JOBVM_STATE_BUCKET")
}
