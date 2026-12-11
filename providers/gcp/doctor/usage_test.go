// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// usageShard is a state object of the job counter with n jobs.
func usageShard(n int) map[string]any { return map[string]any{"jobs": n, "recent": []string{"j1"}} }

func TestJobUsageNoLimit(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	f.set("GET", stateURL("usage/production/2026-11/00"), usageShard(30))
	f.set("GET", stateURL("usage/production/2026-11/07"), usageShard(12))
	f.set("GET", stateURL("usage/production/2026-10/31"), usageShard(60_000))
	r := runCheck(t, c, "gcp.job-usage")
	want(t, r, provider.Pass, "42 jobs in 2026-11 (UTC); no limit set")
	want(t, r, provider.Pass, "2026-10: 60000 jobs")
	want(t, r, provider.Pass, "2026-09: 0 jobs")
	want(t, r, provider.Pass, "tier for the peak month 2026-10 (60000 jobs): up to 200,000 jobs per month")
	if len(r.Details) != 5 {
		t.Errorf("details %q", r.Details)
	}
	// The check only reads: 3 months of 32 shards and 32 lanes.
	n := 0
	for _, call := range f.calls {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("call %s", call)
		}
		if strings.Contains(call, "usage%2F") {
			n++
		}
	}
	if n != 3*64 {
		t.Errorf("%d state reads, want 192", n)
	}
}

func TestJobUsageLimit(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_JOB_LIMIT_MONTHLY", "100"), envKV("JOBVM_ENV", "byo"))
	f.set("GET", stateURL("usage/byo/2026-11/03"), usageShard(79))
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Pass, "79 of 100 jobs in 2026-11 (UTC): 79.0% of the limit")
	f.set("GET", stateURL("usage/byo/2026-11/03"), usageShard(80))
	r := runCheck(t, c, "gcp.job-usage")
	want(t, r, provider.Warn, "80 of 100 jobs in 2026-11 (UTC): 80.0% of the limit; 80% of the limit is reached")
	want(t, r, provider.Warn, "limit: 100 jobs per month (soft: it only warns)")
	f.set("GET", stateURL("usage/byo/2026-11/03"), usageShard(250))
	r = runCheck(t, c, "gcp.job-usage")
	want(t, r, provider.Warn, "250.0% of the limit; the limit is reached")
	if !strings.Contains(r.Fix, "jobs still run") {
		t.Errorf("fix %q", r.Fix)
	}
}

func TestJobUsageNeverFails(t *testing.T) {
	// No state bucket.
	_, c := poolChecker(t)
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Warn, "no JOBVM_STATE_BUCKET")
	// A read error is a warning, not a failure.
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	f.set("GET", stateURL("usage/production/2026-11/00"), &HTTPError{Code: 500, Msg: "boom"})
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Warn, "job usage state")
	f.set("GET", stateURL("usage/production/2026-11/00"), &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Skip, "no permission")
	// A bad limit value.
	_, c = poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_JOB_LIMIT_MONTHLY", "lots"))
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Warn, "JOBVM_JOB_LIMIT_MONTHLY")
}
